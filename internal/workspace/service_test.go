package workspace

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"webforge/internal/buildlog"
	"webforge/internal/core"
)

var (
	owner = core.User{ID: 10, DisplayName: "ana"}
	other = core.User{ID: 11, DisplayName: "bo"}
	admin = core.User{ID: 1, DisplayName: "root", IsAdmin: true}
	req   = core.CreateRequest{ProviderID: 1, RepoFullName: "octo/Hello-World", Branch: "main", MachineSize: "small"}
)

type harness struct {
	svc      *Service
	store    *fakeStore
	engine   *fakeEngine
	resolver *fakeResolver
	runner   *fakeRunner
	host     *fakeHost
	log      *buildlog.Log
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{store: newFakeStore(), engine: newFakeEngine(), resolver: &fakeResolver{maxPer: 2, onCreate: "echo on"}, host: &fakeHost{}, log: buildlog.New("", 1000)}
	h.runner = &fakeRunner{engine: h.engine}
	h.svc = New(Config{
		Store: h.store, Engine: h.engine, Log: h.log,
		Hosts:    func(context.Context, int64) (core.GitHost, error) { return h.host, nil },
		Resolver: h.resolver, Runner: h.runner, RuntimeDir: "/srv/webforge/runtime",
	})
	t.Cleanup(h.svc.Wait)
	return h
}

// events returns the replayed build events for a finished build.
func (h *harness) events(id int64) []core.BuildEvent {
	ch, cancel := h.log.Subscribe(id)
	defer cancel()
	var out []core.BuildEvent
	for ev := range ch {
		out = append(out, ev)
	}
	return out
}

func (h *harness) state(t *testing.T, id int64) core.State {
	t.Helper()
	w, err := h.store.Workspace(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return w.State
}

func (h *harness) createRunning(t *testing.T) core.Workspace {
	t.Helper()
	ws, err := h.svc.Create(context.Background(), owner, req)
	if err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()
	if st := h.state(t, ws.ID); st != core.StateRunning {
		t.Fatalf("state = %s, events %v", st, h.store.eventKinds(ws.ID))
	}
	w, _ := h.store.Workspace(context.Background(), ws.ID)
	return w
}

func TestCreateRunsAllStepsInOrder(t *testing.T) {
	h := newHarness(t)
	h.host.devcontainer = []byte(`{"image":"node:22"}`)
	h.store.settings[owner.ID] = core.UserSettings{UserID: owner.ID, DotfilesRepo: "https://example.com/dots"}
	scope := "octo/other"
	h.store.secrets[owner.ID] = []core.Secret{{Name: "NPM_TOKEN", Value: "npm-s3cret"}, {Name: "SCOPED", Value: "x", ScopeRepo: &scope}}
	// Clone output echoes the token; it must be scrubbed.
	h.engine.execFn = func(cmd []string, out io.Writer) int {
		if slices.Contains(cmd, "rev-parse") {
			io.WriteString(out, "abc123\n")
		} else if slices.Contains(cmd, "clone") {
			io.WriteString(out, "Cloning https://x:tok-SECRET@github.com/octo/Hello-World.git\n")
		}
		return 0
	}

	ws, err := h.svc.Create(context.Background(), owner, req)
	if err != nil {
		t.Fatal(err)
	}
	if ws.State != core.StateBuilding || ws.Name == "" || !strings.HasPrefix(ws.Name, "hello-world-") {
		t.Fatalf("created %+v", ws)
	}
	h.svc.Wait()

	evs := h.events(ws.ID)
	var steps []string
	var lines strings.Builder
	for _, ev := range evs {
		switch ev.Kind {
		case "step":
			steps = append(steps, ev.Step)
		case "line":
			lines.WriteString(ev.Line + "\n")
		}
	}
	if !slices.Equal(steps, core.BuildSteps) {
		t.Errorf("steps = %v", steps)
	}
	if last := evs[len(evs)-1]; last.Kind != "done" || last.Err != "" {
		t.Errorf("last event = %+v", last)
	}
	log := lines.String()
	for _, want := range []string{"note: resources.cpu capped", "using .devcontainer/devcontainer.json", "$ echo on", "checked out abc123", "dotfiles: https://example.com/dots", "***"} {
		if !strings.Contains(log, want) {
			t.Errorf("log missing %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "tok-SECRET") {
		t.Error("clone token leaked into the build log")
	}

	got, _ := h.store.Workspace(context.Background(), ws.ID)
	if got.State != core.StateRunning || got.CommitSHA != "abc123" || got.ContainerID == "" {
		t.Errorf("workspace = %+v", got)
	}
	b, _ := h.store.LatestBuild(context.Background(), ws.ID)
	if b.Status != "succeeded" || b.Step != "ready" || b.FinishedAt == nil {
		t.Errorf("build = %+v", b)
	}

	// Clone ran in a throwaway container with the token in env only.
	clone := h.engine.runs[0]
	if !strings.HasSuffix(clone.Name, "-clone") || clone.Env["WF_GIT_TOKEN"] != "tok-SECRET" || clone.Volume != ws.VolumeName {
		t.Errorf("clone spec = %+v", clone)
	}
	if strings.Contains(h.engine.execJoined(), "tok-SECRET") {
		t.Error("token passed on a command line")
	}
	// Workspace container: hardened spec from the resolved config.
	spec := h.engine.runs[1]
	if !strings.HasPrefix(spec.Image, "webforge-prebuild/") || spec.CPUs != 2 || spec.MemoryMB != 4096 || spec.User != "dev" ||
		spec.RuntimeDir != "/srv/webforge/runtime" || spec.Privileged || spec.Labels["webforge.workspace"] != itoa(ws.ID) ||
		spec.Network != "webforge-"+ws.Name || spec.Volume != "webforge-"+ws.Name {
		t.Errorf("spec = %+v", spec)
	}
	if spec.Env["FOO"] != "bar" || spec.Env["NPM_TOKEN"] != "npm-s3cret" || spec.Env["SCOPED"] != "" || spec.Env["WF_GIT_TOKEN"] != "" {
		t.Errorf("env = %v", spec.Env)
	}
	if h.engine.containerCount() != 1 {
		t.Errorf("containers left = %d (clone container not removed?)", h.engine.containerCount())
	}

	// forwardPorts become private port rows.
	ports, _ := h.store.Ports(context.Background(), ws.ID)
	if len(ports) != 2 || ports[0].Port != 3000 || ports[0].Visibility != core.VisPrivate || ports[0].Source != "forwardPorts" {
		t.Errorf("ports = %+v", ports)
	}

	// The resolver saw the devcontainer and secret names, never values.
	in := h.resolver.inputs[len(h.resolver.inputs)-1]
	if string(in.DevcontainerJSON) != `{"image":"node:22"}` || !slices.Equal(in.SecretNames, []string{"NPM_TOKEN"}) {
		t.Errorf("resolve input = %+v", in)
	}
	if _, src, path, _ := h.store.Config(context.Background(), ws.ID); path != ".devcontainer/devcontainer.json" || !strings.Contains(string(src), "resources.cpu") {
		t.Errorf("saved config path=%q sources=%s", path, src)
	}
}

func TestCreateValidation(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	bad := req
	bad.MachineSize = "huge"
	if _, err := h.svc.Create(ctx, owner, bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown size: %v", err)
	}
	bad = req
	bad.RepoFullName = "../etc"
	if _, err := h.svc.Create(ctx, owner, bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad repo: %v", err)
	}
	bad = req
	bad.Branch = "--upload-pack=x"
	if _, err := h.svc.Create(ctx, owner, bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad branch: %v", err)
	}

	// medium (8 GiB) does not fit in 6 GiB free memory.
	h.engine.memFreeMB = 6144
	ms, err := h.svc.Machines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ms[0].Disabled != "" || ms[1].Disabled != "Not enough free memory" {
		t.Errorf("machines = %+v", ms)
	}
	big := req
	big.MachineSize = "medium"
	if _, err := h.svc.Create(ctx, owner, big); !errors.Is(err, ErrUnavailable) {
		t.Errorf("too big: %v", err)
	}
}

func TestCreateQuota(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := h.svc.Create(ctx, owner, req); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.svc.Create(ctx, owner, req); !errors.Is(err, core.ErrQuota) {
		t.Fatalf("third create: %v", err)
	}
	if _, err := h.svc.Create(ctx, other, req); err != nil {
		t.Fatalf("other user blocked by owner's quota: %v", err)
	}
}

func TestOwnershipChecks(t *testing.T) {
	h := newHarness(t)
	ws := h.createRunning(t)
	ctx := context.Background()
	calls := map[string]func(core.User) error{
		"start":   func(u core.User) error { return h.svc.Start(ctx, u, ws.ID) },
		"stop":    func(u core.User) error { return h.svc.Stop(ctx, u, ws.ID) },
		"rebuild": func(u core.User) error { return h.svc.Rebuild(ctx, u, ws.ID) },
		"cancel":  func(u core.User) error { return h.svc.CancelBuild(ctx, u, ws.ID) },
		"delete":  func(u core.User) error { return h.svc.Delete(ctx, u, ws.ID) },
	}
	for name, call := range calls {
		if err := call(other); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("%s by other user: %v", name, err)
		}
	}
	if err := h.svc.Stop(ctx, admin, ws.ID); err != nil {
		t.Errorf("admin stop: %v", err)
	}
}

func TestStopKeepsVolumeAndStartSkipsBuild(t *testing.T) {
	h := newHarness(t)
	h.resolver.postStart = "echo started"
	ws := h.createRunning(t)
	ctx := context.Background()

	if err := h.svc.Start(ctx, owner, ws.ID); !errors.Is(err, core.ErrIllegalTransition) {
		t.Errorf("start while running: %v", err)
	}
	if err := h.svc.Stop(ctx, owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	if st := h.state(t, ws.ID); st != core.StateStopped {
		t.Fatalf("state = %s", st)
	}
	if h.engine.containerCount() != 0 || !h.engine.volumes[ws.VolumeName] {
		t.Errorf("after stop: containers=%d volume=%v", h.engine.containerCount(), h.engine.volumes[ws.VolumeName])
	}

	builds := h.runner.buildCount()
	if err := h.svc.Start(ctx, owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := h.store.Workspace(ctx, ws.ID)
	if got.State != core.StateRunning || got.ContainerID == "" || got.ContainerID == ws.ContainerID {
		t.Errorf("after start: %+v", got)
	}
	if h.runner.buildCount() != builds {
		t.Error("start ran the build")
	}
	last := h.engine.runs[len(h.engine.runs)-1]
	if !strings.HasPrefix(last.Image, "webforge-prebuild/") {
		t.Errorf("start used image %q", last.Image)
	}
	if !strings.Contains(h.engine.execJoined(), "echo started") {
		t.Error("postStartCommand not run")
	}
}

func TestStopIdleRecordsReason(t *testing.T) {
	h := newHarness(t)
	ws := h.createRunning(t)
	if err := h.svc.StopIdle(context.Background(), ws.ID, "idle for 30m"); err != nil {
		t.Fatal(err)
	}
	evs, _ := h.store.Events(context.Background(), ws.ID, 0)
	last := evs[len(evs)-1]
	if h.state(t, ws.ID) != core.StateStopped || last.Kind != "idle_stop" || last.Message != "idle for 30m" || last.ActorID != nil {
		t.Errorf("state %s, last event %+v", h.state(t, ws.ID), last)
	}
	if err := h.svc.StopIdle(context.Background(), ws.ID, "again"); !errors.Is(err, core.ErrIllegalTransition) {
		t.Errorf("idle stop of stopped workspace: %v", err)
	}
}

func TestBuildFailureMarksFailed(t *testing.T) {
	h := newHarness(t)
	h.resolver.onCreate = "exit 7"
	h.engine.execFn = func(cmd []string, out io.Writer) int {
		if slices.Contains(cmd, "exit 7") {
			io.WriteString(out, "boom\n")
			return 7
		}
		return 0
	}
	ws, err := h.svc.Create(context.Background(), owner, req)
	if err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()
	if st := h.state(t, ws.ID); st != core.StateFailed {
		t.Fatalf("state = %s", st)
	}
	evs := h.events(ws.ID)
	if last := evs[len(evs)-1]; last.Kind != "done" || !strings.Contains(last.Err, "onCreateCommand exited with code 7") {
		t.Errorf("done = %+v", last)
	}
	b, _ := h.store.LatestBuild(context.Background(), ws.ID)
	if b.Status != "failed" || b.Step != "onCreateCommand" {
		t.Errorf("build = %+v", b)
	}
	if !slices.Contains(h.store.eventKinds(ws.ID), "error") {
		t.Errorf("events = %v", h.store.eventKinds(ws.ID))
	}

	// failed -> rebuild is legal and succeeds once the hook passes.
	h.engine.execFn = nil
	if err := h.svc.Rebuild(context.Background(), owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()
	if st := h.state(t, ws.ID); st != core.StateRunning {
		t.Fatalf("after rebuild state = %s", st)
	}
}

func TestCancelBuild(t *testing.T) {
	h := newHarness(t)
	started := make(chan struct{})
	h.runner.blockFn = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ws, err := h.svc.Create(context.Background(), owner, req)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := h.svc.Rebuild(context.Background(), owner, ws.ID); !errors.Is(err, core.ErrIllegalTransition) {
		t.Errorf("rebuild during build: %v", err)
	}
	if err := h.svc.CancelBuild(context.Background(), owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()
	if st := h.state(t, ws.ID); st != core.StateFailed {
		t.Fatalf("state = %s", st)
	}
	b, _ := h.store.LatestBuild(context.Background(), ws.ID)
	if b.Status != "canceled" {
		t.Errorf("build status = %s", b.Status)
	}
	if err := h.svc.CancelBuild(context.Background(), owner, ws.ID); !errors.Is(err, core.ErrIllegalTransition) {
		t.Errorf("cancel with no build: %v", err)
	}
}

func TestDeleteRemovesEverything(t *testing.T) {
	h := newHarness(t)
	ws := h.createRunning(t)
	if err := h.svc.Delete(context.Background(), owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Workspace(context.Background(), ws.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("row still there: %v", err)
	}
	if h.engine.containerCount() != 0 || len(h.engine.volumes) != 0 || len(h.engine.networks) != 0 {
		t.Errorf("leftovers: containers=%d volumes=%v networks=%v", h.engine.containerCount(), h.engine.volumes, h.engine.networks)
	}
}

func TestDeleteDuringBuild(t *testing.T) {
	h := newHarness(t)
	started := make(chan struct{})
	h.runner.blockFn = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ws, err := h.svc.Create(context.Background(), owner, req)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := h.svc.Delete(context.Background(), owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()
	if _, err := h.store.Workspace(context.Background(), ws.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("row still there: %v", err)
	}
	if h.engine.containerCount() != 0 || len(h.engine.volumes) != 0 {
		t.Errorf("leftovers: containers=%d volumes=%v", h.engine.containerCount(), h.engine.volumes)
	}
}

func TestRebuildFromRunningKeepsVolume(t *testing.T) {
	h := newHarness(t)
	ws := h.createRunning(t)
	if err := h.svc.Rebuild(context.Background(), owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()
	if st := h.state(t, ws.ID); st != core.StateRunning || h.runner.buildCount() != 2 {
		t.Fatalf("state=%s builds=%d", st, h.runner.buildCount())
	}
	if h.engine.containerCount() != 1 || !h.engine.volumes[ws.VolumeName] {
		t.Errorf("containers=%d volume=%v", h.engine.containerCount(), h.engine.volumes[ws.VolumeName])
	}
	// A rebuild keeps a visibility the user already chose.
	if ports, _ := h.store.Ports(context.Background(), ws.ID); len(ports) != 2 {
		t.Errorf("ports after rebuild = %+v", ports)
	}
}

func TestResolvePreview(t *testing.T) {
	h := newHarness(t)
	fields, err := h.svc.Resolve(context.Background(), owner, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 3 || fields[2].Note == "" {
		t.Errorf("fields = %+v", fields)
	}
	if in := h.resolver.inputs[0]; in.DevcontainerJSON != nil || in.DevcontainerPath != "" || in.Size != "small" {
		t.Errorf("input = %+v", in)
	}
}

func TestPrebuildSharedAcrossWorkspaces(t *testing.T) {
	h := newHarness(t)
	h.createRunning(t)
	h.createRunning(t)
	h.svc.Wait()
	if h.runner.buildCount() != 1 {
		t.Fatalf("builds = %d, want 1 (second workspace should reuse the prebuild)", h.runner.buildCount())
	}
	imgs := map[string]bool{}
	for _, spec := range h.engine.runs {
		if spec.Labels["webforge.workspace"] != "" && !strings.HasSuffix(spec.Name, "-clone") {
			imgs[spec.Image] = true
		}
	}
	if len(imgs) != 1 {
		t.Errorf("workspace images = %v, want one shared prebuild", imgs)
	}
}

func TestPrebuildMissOnConfigChange(t *testing.T) {
	h := newHarness(t)
	h.createRunning(t)
	h.resolver.devcontainerJSON = []byte(`{"image":"webforge/base:bookworm","features":["git"]}`)
	h.createRunning(t)
	h.svc.Wait()
	if h.runner.buildCount() != 2 {
		t.Fatalf("builds = %d, want 2 (changed config must miss the prebuild)", h.runner.buildCount())
	}
	if len(h.runner.tags) != 2 || h.runner.tags[0] == h.runner.tags[1] {
		t.Errorf("prebuild tags = %v, want two distinct", h.runner.tags)
	}
}

func TestPrebuildConcurrentCreatesBuildOnce(t *testing.T) {
	h := newHarness(t)
	gate := make(chan struct{})
	h.runner.blockFn = func(ctx context.Context) error {
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ids []int64
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ws, err := h.svc.Create(context.Background(), owner, req)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			ids = append(ids, ws.ID)
			mu.Unlock()
		}()
	}
	// Let both builds reach the runner, then release.
	time.Sleep(100 * time.Millisecond)
	close(gate)
	wg.Wait()
	h.svc.Wait()
	if h.runner.buildCount() != 1 {
		t.Fatalf("builds = %d, want 1 (singleflight)", h.runner.buildCount())
	}
	// Both workspaces' logs explain the step: one ran the build, the waiter
	// reused the prebuild the other one built.
	built, reused := 0, 0
	for _, id := range ids {
		for _, ev := range h.events(id) {
			if strings.Contains(ev.Line, "building ") {
				built++
			}
			if strings.Contains(ev.Line, "using prebuild ") {
				reused++
			}
		}
	}
	if built != 1 || reused != 1 {
		t.Errorf("build logs: %d built and %d reused, want 1 and 1", built, reused)
	}
}

func TestNewName(t *testing.T) {
	for _, repo := range []string{"a/Hello_World.js", "group/sub/Ünïcode", "x/" + strings.Repeat("a", 80)} {
		n := newName(repo)
		if len(n) > 63 || strings.Trim(n, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || strings.HasPrefix(n, "-") {
			t.Errorf("newName(%q) = %q", repo, n)
		}
	}
}
