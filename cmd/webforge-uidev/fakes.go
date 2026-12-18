package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"webforge/internal/core"
	"webforge/internal/store/memstore"
	"webforge/internal/web"
)

// --- lifecycle: state changes on the memstore plus a scripted build ---

type lifecycle struct{ app *app }

var machines = []core.MachineOption{
	{Key: "small", CPUs: 2, MemoryMB: 4096, DiskGB: 10},
	{Key: "medium", CPUs: 4, MemoryMB: 8192, DiskGB: 20},
	{Key: "large", CPUs: 6, MemoryMB: 12288, DiskGB: 40, Disabled: "Not enough free memory"},
}

func (l *lifecycle) Machines(context.Context) ([]core.MachineOption, error) { return machines, nil }

func (l *lifecycle) Resolve(_ context.Context, _ core.User, req core.CreateRequest) ([]core.ResolvedField, error) {
	dc := true
	for _, r := range sampleRepos {
		if r.FullName == req.RepoFullName {
			dc = r.Devcontainer
		}
	}
	return resolveFields(dc, req.MachineSize), nil
}

// resolveFields mirrors the canvas: repo overlay fields, locked platform fields, user dotfiles.
func resolveFields(devcontainer bool, size string) []core.ResolvedField {
	spec := size
	for _, m := range machines {
		if m.Key == size {
			spec = fmt.Sprintf("%g vCPU · %d GB", m.CPUs, m.MemoryMB/1024)
		}
	}
	var out []core.ResolvedField
	if devcontainer {
		out = append(out,
			core.ResolvedField{Path: "image", Value: "node:20-bookworm", Layer: core.LayerRepo},
			core.ResolvedField{Path: "features", Value: "go:1, github-cli:1", Layer: core.LayerRepo},
			core.ResolvedField{Path: "postCreateCommand", Value: "pnpm install", Layer: core.LayerRepo},
			core.ResolvedField{Path: "forwardPorts", Value: "3000, 5432", Layer: core.LayerRepo},
		)
	} else {
		out = append(out,
			core.ResolvedField{Path: "image", Value: "webforge/base:bookworm", Layer: core.LayerPlatform},
			core.ResolvedField{Path: "features", Value: "git, common-utils", Layer: core.LayerPlatform},
		)
	}
	res := core.ResolvedField{Path: "resources", Value: spec, Layer: core.LayerPlatform}
	if devcontainer && size == "small" {
		res.Note = "Capped from 4 to 2 CPUs by the small size"
	}
	return append(out, res,
		core.ResolvedField{Path: "idleTimeout", Value: "30m", Layer: core.LayerPlatform},
		core.ResolvedField{Path: "portVisibility", Value: "private (max: org)", Layer: core.LayerPlatform},
		core.ResolvedField{Path: "dotfiles", Value: "kuya-carlo/dotfiles", Layer: core.LayerUser},
	)
}

func (l *lifecycle) Create(ctx context.Context, u core.User, req core.CreateRequest) (core.Workspace, error) {
	name := req.RepoFullName[strings.LastIndex(req.RepoFullName, "/")+1:]
	for i := 2; ; i++ {
		if _, err := l.app.st.WorkspaceByName(ctx, name); err != nil {
			break
		}
		name = fmt.Sprintf("%s-%d", req.RepoFullName[strings.LastIndex(req.RepoFullName, "/")+1:], i)
	}
	w, err := l.app.st.CreateWorkspace(ctx, core.Workspace{Name: name, OwnerID: u.ID, ProviderID: req.ProviderID, RepoFullName: req.RepoFullName,
		Branch: req.Branch, MachineSize: req.MachineSize, State: core.StateBuilding, CommitSHA: "a41b9d0c2e"})
	if err != nil {
		return w, err
	}
	l.event(w.ID, "created", fmt.Sprintf("Created from %s@%s", req.RepoFullName, req.Branch))
	l.startBuild(w.ID, false)
	return w, nil
}

func (l *lifecycle) Start(ctx context.Context, _ core.User, id int64) error {
	w, err := l.app.st.Workspace(ctx, id)
	if err != nil {
		return err
	}
	if err := l.app.st.SetState(ctx, id, w.State, core.StateStarting); err != nil {
		return err
	}
	go l.after(id, core.StateStarting, core.StateRunning, "started", "Workspace started")
	return nil
}

func (l *lifecycle) Stop(ctx context.Context, _ core.User, id int64) error {
	if err := l.app.st.SetState(ctx, id, core.StateRunning, core.StateStopping); err != nil {
		return err
	}
	go l.after(id, core.StateStopping, core.StateStopped, "stopped", "Stopped; volume kept")
	return nil
}

func (l *lifecycle) Rebuild(ctx context.Context, _ core.User, id int64) error {
	w, err := l.app.st.Workspace(ctx, id)
	if err != nil {
		return err
	}
	if err := l.app.st.SetState(ctx, id, w.State, core.StateBuilding); err != nil {
		return err
	}
	l.startBuild(id, false)
	return nil
}

func (l *lifecycle) CancelBuild(ctx context.Context, _ core.User, id int64) error {
	if err := l.app.st.SetState(ctx, id, core.StateBuilding, core.StateFailed); err != nil {
		return err
	}
	l.app.logs.cancel(id)
	if b, err := l.app.st.LatestBuild(ctx, id); err == nil {
		t := time.Now()
		b.Status, b.FinishedAt = "canceled", &t
		l.app.st.UpdateBuild(ctx, b)
	}
	l.app.logs.publish(id, core.BuildEvent{Kind: "done", Err: "build canceled"})
	l.event(id, "build_canceled", "Build cancelled")
	return nil
}

func (l *lifecycle) Delete(ctx context.Context, _ core.User, id int64) error {
	w, err := l.app.st.Workspace(ctx, id)
	if err != nil {
		return err
	}
	if err := l.app.st.SetState(ctx, id, w.State, core.StateDeleting); err != nil {
		return err
	}
	l.app.logs.cancel(id)
	go func() {
		time.Sleep(1500 * time.Millisecond)
		l.app.st.DeleteWorkspace(context.Background(), id)
	}()
	return nil
}

// after finishes a transitional state shortly after the request returns.
func (l *lifecycle) after(id int64, from, to core.State, kind, msg string) {
	time.Sleep(1500 * time.Millisecond)
	if l.app.st.SetState(context.Background(), id, from, to) == nil {
		l.event(id, kind, msg)
	}
}

func (l *lifecycle) event(id int64, kind, msg string) {
	l.app.st.AddEvent(context.Background(), core.Event{WorkspaceID: id, Kind: kind, Message: msg})
}

// buildScript is the log each step prints, matching the canvas Building screen.
var buildScript = map[string][]string{
	"clone":              {"[clone] git clone --depth 1 --branch main", "Cloning into '/workspaces/repo'...", "Receiving objects: 100% (1284/1284), done."},
	"resolve config":     {"[config] base webforge.yml + .devcontainer/devcontainer.json", "[capped] resources.cpu 8 -> 4 (locked size medium)"},
	"build image":        {"[build] FROM node:20-bookworm", "#5 CACHED [2/4] RUN apt-get update", "#7 exporting layers done"},
	"install features":   {"[features] ghcr.io/devcontainers/features/go:1", "[features] ghcr.io/devcontainers/features/github-cli:1"},
	"inject IDE + agent": {"[inject] /opt/webforge mounted read-only", "[inject] openvscode-server 1.96 ready on :3001"},
	"onCreateCommand":    {"[hook] onCreateCommand: pnpm install --frozen-lockfile", "Lockfile is up to date, resolution step is skipped", "Packages: +812"},
	"postCreateCommand":  {"[hook] postCreateCommand: pnpm db:migrate", "Applied 14 migrations"},
	"apply dotfiles":     {"[dotfiles] cloning kuya-carlo/dotfiles", "[dotfiles] ./install.sh done"},
	"ready":              {"[ready] editor listening, agent heartbeat ok"},
}

// startBuild plays the build script into the log. A stalled build stops at
// onCreateCommand and keeps printing install progress until it is cancelled.
func (l *lifecycle) startBuild(id int64, stall bool) {
	ctx := context.Background()
	b, _ := l.app.st.CreateBuild(ctx, core.Build{WorkspaceID: id, Status: "running", StartedAt: time.Now()})
	stop := l.app.logs.reset(id)
	go func() {
		pause := func(d time.Duration) bool {
			select {
			case <-stop:
				return false
			case <-time.After(d):
				return true
			}
		}
		for _, step := range core.BuildSteps {
			b.Step = step
			l.app.st.UpdateBuild(ctx, b)
			l.app.logs.publish(id, core.BuildEvent{Kind: "step", Step: step})
			for _, line := range buildScript[step] {
				if !pause(400 * time.Millisecond) {
					return
				}
				l.app.logs.publish(id, core.BuildEvent{Kind: "line", Line: line})
			}
			if stall && step == "onCreateCommand" {
				for n := 1; ; n++ {
					if !pause(2 * time.Second) {
						return
					}
					l.app.logs.publish(id, core.BuildEvent{Kind: "line", Line: fmt.Sprintf("Progress: resolved 812, reused %d, downloaded %d, added %d", 700+n, n, 700+n)})
				}
			}
			if !pause(600 * time.Millisecond) {
				return
			}
		}
		t := time.Now()
		b.Status, b.FinishedAt = "succeeded", &t
		l.app.st.UpdateBuild(ctx, b)
		l.app.st.SetState(ctx, id, core.StateBuilding, core.StateRunning)
		l.app.st.UpsertPort(ctx, core.Port{WorkspaceID: id, Port: 3000, Label: "Web app", Visibility: core.VisPrivate, Source: "forwardPorts"})
		l.event(id, "build_finished", "Build finished")
		l.app.logs.publish(id, core.BuildEvent{Kind: "done"})
	}()
}

// --- build log with replay, and the engine-shaped JSON SSE stream ---

type buildLogs struct {
	mu     sync.Mutex
	replay map[int64][]core.BuildEvent
	subs   map[int64]map[chan core.BuildEvent]bool
	stops  map[int64]chan struct{}
}

func newBuildLogs() *buildLogs {
	return &buildLogs{replay: map[int64][]core.BuildEvent{}, subs: map[int64]map[chan core.BuildEvent]bool{}, stops: map[int64]chan struct{}{}}
}

// reset clears the replay for a new build and returns its cancel channel.
func (b *buildLogs) reset(id int64) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c, ok := b.stops[id]; ok {
		close(c)
	}
	c := make(chan struct{})
	b.stops[id], b.replay[id] = c, nil
	return c
}

func (b *buildLogs) cancel(id int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c, ok := b.stops[id]; ok {
		close(c)
		delete(b.stops, id)
	}
}

func (b *buildLogs) publish(id int64, ev core.BuildEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.replay[id] = append(b.replay[id], ev)
	for ch := range b.subs[id] {
		select {
		case ch <- ev:
		default: // slow reader: drop rather than block the build
		}
	}
}

func (b *buildLogs) subscribe(id int64) (<-chan core.BuildEvent, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan core.BuildEvent, 512)
	for _, ev := range b.replay[id] {
		ch <- ev
	}
	if b.subs[id] == nil {
		b.subs[id] = map[chan core.BuildEvent]bool{}
	}
	b.subs[id][ch] = true
	return ch, func() {
		b.mu.Lock()
		delete(b.subs[id], ch)
		b.mu.Unlock()
	}
}

// stream emulates the engine lane's GET /api/workspaces/{id}/build/stream:
// event step|line|done with JSON data {"step"}, {"line"}, {"error"}.
func (a *app) stream(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	ws, err := a.st.Workspace(r.Context(), id)
	if err != nil || ws.OwnerID != a.me.ID {
		http.NotFound(w, r)
		return
	}
	flusher := w.(http.Flusher)
	events, cancel := a.logs.subscribe(id)
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	write := func(ev core.BuildEvent) {
		var data any
		switch ev.Kind {
		case "step":
			data = map[string]string{"step": ev.Step}
		case "line":
			data = map[string]string{"line": ev.Line}
		default:
			data = map[string]string{"error": ev.Err}
		}
		j, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Kind, j)
		flusher.Flush()
	}
	if ws.State != core.StateBuilding && ws.State != core.StatePending {
		write(core.BuildEvent{Kind: "done"})
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-events:
			write(ev)
			if ev.Kind == "done" {
				return
			}
		}
	}
}

// --- repos, admin, runtime, policies ---

var sampleRepos = []web.RepoInfo{
	{FullName: "kuya-carlo/para-po", Description: "Crowdsourced jeepney tracking", Language: "TypeScript", DefaultBranch: "main", Devcontainer: true},
	{FullName: "kuya-carlo/webforge", Description: "Self-hostable dev environments", Language: "Go", DefaultBranch: "main", Private: true, Devcontainer: true},
	{FullName: "kuya-carlo/mangalake", Description: "Manga metadata pipeline", Language: "Python", DefaultBranch: "dev", Private: true},
	{FullName: "freestackhq/freestack", Description: "Free dev tools directory", Language: "TypeScript", DefaultBranch: "redesign", Devcontainer: true},
	{FullName: "seekers-guild/sgsite", Description: "Seekers Guild website", Language: "TypeScript", DefaultBranch: "main"},
	{FullName: "kuya-carlo/tremor-pen", Description: "Tremor-steadying pen firmware", Language: "C++", DefaultBranch: "main"},
	{FullName: "kuya-carlo/dotfiles", Description: "Shell and editor setup", Language: "Shell", DefaultBranch: "main"},
}

var repoAge = []time.Duration{2 * 24 * time.Hour, time.Hour, 8 * 24 * time.Hour, 3 * 24 * time.Hour, 5 * 24 * time.Hour, 20 * 24 * time.Hour, 43 * 24 * time.Hour}

type repos struct{}

func (repos) List(_ context.Context, _ core.User, q string) ([]web.RepoInfo, error) {
	q = strings.ToLower(q)
	var out []web.RepoInfo
	for i, r := range sampleRepos {
		if q == "" || strings.Contains(strings.ToLower(r.FullName), q) {
			r.ProviderID, r.UpdatedAt = 1, time.Now().Add(-repoAge[i])
			out = append(out, r)
		}
	}
	return out, nil
}

func (repos) Branches(_ context.Context, _ core.User, _ int64, full string) ([]string, error) {
	for _, r := range sampleRepos {
		if r.FullName == full {
			return []string{r.DefaultBranch, "feat/proxy", "fix/ports"}, nil
		}
	}
	return []string{"main"}, nil
}

type admin struct{ st *memstore.Store }

func (a admin) Users(ctx context.Context) ([]web.AdminUser, error) {
	rows, err := a.st.Users(ctx)
	var out []web.AdminUser
	for _, r := range rows {
		out = append(out, web.AdminUser{User: r.User, Login: r.User.DisplayName, Disabled: r.Disabled})
	}
	return out, err
}

func (a admin) SetUserDisabled(ctx context.Context, id int64, d bool) error {
	return a.st.SetUserDisabled(ctx, id, d)
}

func (a admin) AddProvider(_ context.Context, p core.GitProvider) error {
	a.st.AddProvider(p)
	return nil
}

type runtime struct{ a *app }

func (r runtime) Hooks(ctx context.Context, id int64) ([]web.HookRun, error) {
	w, err := r.a.st.Workspace(ctx, id)
	if err != nil {
		return nil, err
	}
	return r.a.hooks[w.Name], nil
}

func (r runtime) Usage(ctx context.Context, id int64) (web.Usage, error) {
	w, err := r.a.st.Workspace(ctx, id)
	if err != nil {
		return web.Usage{}, err
	}
	u := r.a.usage[w.Name]
	if w.State != core.StateRunning {
		u.MemoryMB = 0
	}
	return u, nil
}

type policies struct {
	mu sync.Mutex
	p  web.Policy
}

func (p *policies) Get(context.Context) (web.Policy, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.p, nil
}

func (p *policies) Set(_ context.Context, key string, on bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch key {
	case web.PolicyDockerInDocker:
		p.p.DockerInDocker = on
	case web.PolicyPublicPorts:
		p.p.PublicPorts = on
	case web.PolicyOpenSignup:
		p.p.OpenSignup = on
	case web.PolicyGVisor:
		p.p.GVisor = on
	}
	return nil
}

// editor stands in for openvscode-server inside the IDE iframe.
func editor(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Editor</title>
<style>body{margin:0;height:100vh;display:flex;background:#0A0D12;color:#B3BDCA;font:1rem/1.7 "JetBrains Mono",monospace}
nav{flex:0 0 15rem;background:#0E131A;border-right:0.0625rem solid #242D3A;padding:0.75rem 1rem}nav div{padding:0.125rem 0}
main{flex:1;padding:0.75rem 1.25rem;white-space:pre;overflow:auto}.k{color:#8EC2FF}.s{color:#5EE0A0}.c{color:#95A1B0}
@media (max-width:40rem){nav{display:none}}</style></head><body>
<nav><div>src/</div><div>&nbsp;&nbsp;routes/</div><div style="color:#E7ECF2">&nbsp;&nbsp;app.ts</div><div>&nbsp;&nbsp;db.ts</div><div>package.json</div><div>.devcontainer/</div></nav>
<main><span class="k">import</span> express <span class="k">from</span> <span class="s">'express'</span>;
<span class="k">import</span> { routes } <span class="k">from</span> <span class="s">'./routes'</span>;

<span class="c">// Jeepney positions arrive every few seconds from riders.</span>
<span class="k">const</span> app = express();
app.use(express.json());
app.use(<span class="s">'/api'</span>, routes);

app.listen(3000, () =&gt; console.log(<span class="s">'para-po on :3000'</span>));
</main></body></html>`)
}
