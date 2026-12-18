package workspace

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"webforge/internal/core"
)

// fakeStore is an in-memory core.Store covering what the lifecycle uses.
// Unused methods panic through the nil embedded interface.
type fakeStore struct {
	core.Store
	mu       sync.Mutex
	nextID   int64
	ws       map[int64]core.Workspace
	configs  map[int64][3][]byte
	builds   map[int64]core.Build
	events   []core.Event
	ports    map[int64][]core.Port
	settings map[int64]core.UserSettings
	secrets  map[int64][]core.Secret
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		ws: map[int64]core.Workspace{}, configs: map[int64][3][]byte{}, builds: map[int64]core.Build{},
		ports: map[int64][]core.Port{}, settings: map[int64]core.UserSettings{}, secrets: map[int64][]core.Secret{},
	}
}

func (f *fakeStore) id() int64 { f.nextID++; return f.nextID }

func (f *fakeStore) Connection(_ context.Context, userID, providerID int64) (core.GitConnection, error) {
	return core.GitConnection{UserID: userID, ProviderID: providerID, AccessToken: "user-token"}, nil
}

func (f *fakeStore) ProviderByID(_ context.Context, id int64) (core.GitProvider, error) {
	return core.GitProvider{ID: id, Kind: core.ProviderGitHub, BaseURL: "https://github.com"}, nil
}

func (f *fakeStore) CreateWorkspace(_ context.Context, w core.Workspace) (core.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.ID = f.id()
	w.CreatedAt = time.Now()
	f.ws[w.ID] = w
	return w, nil
}

func (f *fakeStore) Workspace(_ context.Context, id int64) (core.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w, ok := f.ws[id]
	if !ok {
		return core.Workspace{}, core.ErrNotFound
	}
	return w, nil
}

func (f *fakeStore) Workspaces(_ context.Context, owner int64) ([]core.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Workspace
	for _, w := range f.ws {
		if owner == 0 || w.OwnerID == owner {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b core.Workspace) int { return int(a.ID - b.ID) })
	return out, nil
}

func (f *fakeStore) SetState(_ context.Context, id int64, from, to core.State) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	w, ok := f.ws[id]
	if !ok {
		return core.ErrNotFound
	}
	if w.State != from || !core.CanTransition(from, to) {
		return fmt.Errorf("%w: %s (at %s) -> %s", core.ErrIllegalTransition, from, w.State, to)
	}
	w.State = to
	f.ws[id] = w
	return nil
}

// UpdateWorkspace mirrors the Postgres store: it does not change state.
func (f *fakeStore) UpdateWorkspace(_ context.Context, w core.Workspace) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.ws[w.ID]
	if !ok {
		return core.ErrNotFound
	}
	w.State = cur.State
	f.ws[w.ID] = w
	return nil
}

func (f *fakeStore) DeleteWorkspace(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.ws, id)
	return nil
}

func (f *fakeStore) SaveConfig(_ context.Context, id int64, resolved, sources []byte, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs[id] = [3][]byte{resolved, sources, []byte(path)}
	return nil
}

func (f *fakeStore) Config(_ context.Context, id int64) ([]byte, []byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.configs[id]
	if !ok {
		return nil, nil, "", core.ErrNotFound
	}
	return c[0], c[1], string(c[2]), nil
}

func (f *fakeStore) CreateBuild(_ context.Context, b core.Build) (core.Build, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b.ID = f.id()
	f.builds[b.ID] = b
	return b, nil
}

func (f *fakeStore) UpdateBuild(_ context.Context, b core.Build) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.builds[b.ID] = b
	return nil
}

func (f *fakeStore) LatestBuild(_ context.Context, wsID int64) (core.Build, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var best core.Build
	for _, b := range f.builds {
		if b.WorkspaceID == wsID && b.ID > best.ID {
			best = b
		}
	}
	if best.ID == 0 {
		return best, core.ErrNotFound
	}
	return best, nil
}

func (f *fakeStore) AddEvent(_ context.Context, e core.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	e.ID = f.id()
	f.events = append(f.events, e)
	return nil
}

func (f *fakeStore) Events(_ context.Context, wsID int64, limit int) ([]core.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Event
	for _, e := range f.events {
		if e.WorkspaceID == wsID {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeStore) eventKinds(wsID int64) []string {
	evs, _ := f.Events(context.Background(), wsID, 0)
	var kinds []string
	for _, e := range evs {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

func (f *fakeStore) Ports(_ context.Context, wsID int64) ([]core.Port, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ports[wsID]), nil
}

// UpsertPort keeps an existing row's visibility, like the Postgres store.
func (f *fakeStore) UpsertPort(_ context.Context, p core.Port) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, cur := range f.ports[p.WorkspaceID] {
		if cur.Port == p.Port {
			p.Visibility = cur.Visibility
			f.ports[p.WorkspaceID][i] = p
			return nil
		}
	}
	f.ports[p.WorkspaceID] = append(f.ports[p.WorkspaceID], p)
	return nil
}

func (f *fakeStore) Settings(_ context.Context, userID int64) (core.UserSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.settings[userID]
	if !ok {
		return core.UserSettings{}, core.ErrNotFound
	}
	return s, nil
}

func (f *fakeStore) Secrets(_ context.Context, userID int64) ([]core.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.secrets[userID], nil
}

// fakeEngine records objects and execs; execFn scripts exec results.
type fakeEngine struct {
	mu         sync.Mutex
	networks   map[string]bool
	volumes    map[string]bool
	containers map[string]core.ContainerSpec // id -> spec
	runs       []core.ContainerSpec
	execs      [][]string
	execFn     func(cmd []string, out io.Writer) int
	memFreeMB  int64
	n          int
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{networks: map[string]bool{}, volumes: map[string]bool{}, containers: map[string]core.ContainerSpec{}, memFreeMB: 16384}
}

func (e *fakeEngine) Ping(context.Context) error { return nil }
func (e *fakeEngine) EnsureNetwork(_ context.Context, n string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.networks[n] = true
	return nil
}
func (e *fakeEngine) RemoveNetwork(_ context.Context, n string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.networks, n)
	return nil
}
func (e *fakeEngine) EnsureVolume(_ context.Context, n string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.volumes[n] = true
	return nil
}
func (e *fakeEngine) RemoveVolume(_ context.Context, n string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.volumes, n)
	return nil
}
func (e *fakeEngine) Run(ctx context.Context, spec core.ContainerSpec) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.n++
	id := fmt.Sprintf("c%d", e.n)
	e.containers[id] = spec
	e.runs = append(e.runs, spec)
	return id, nil
}
func (e *fakeEngine) Stop(context.Context, string) error { return nil }
func (e *fakeEngine) Remove(_ context.Context, idOrName string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, spec := range e.containers {
		if id == idOrName || spec.Name == idOrName {
			delete(e.containers, id)
		}
	}
	return nil
}
func (e *fakeEngine) Exec(ctx context.Context, id string, cmd []string, out io.Writer) (int, error) {
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	e.mu.Lock()
	e.execs = append(e.execs, cmd)
	fn := e.execFn
	e.mu.Unlock()
	if fn != nil {
		return fn(cmd, out), nil
	}
	if slices.Contains(cmd, "rev-parse") {
		io.WriteString(out, "abc123\n")
	}
	return 0, nil
}
func (e *fakeEngine) Addr(context.Context, string, int) (string, error) { return "127.0.0.1:1", nil }
func (e *fakeEngine) HostStats(context.Context) (core.HostStats, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return core.HostStats{CPUs: 8, MemTotalMB: 32768, MemUsedMB: 32768 - e.memFreeMB, EngineName: "fake"}, nil
}

func (e *fakeEngine) containerCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.containers)
}

func (e *fakeEngine) execJoined() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var b strings.Builder
	for _, c := range e.execs {
		b.WriteString(strings.Join(c, " "))
		b.WriteString("\n")
	}
	return b.String()
}

// fakeHost is a GitHost with a fixed clone token and optional devcontainer.
type fakeHost struct {
	core.GitHost
	devcontainer []byte
}

func (h *fakeHost) Kind() core.ProviderKind { return core.ProviderGitHub }
func (h *fakeHost) CloneToken(context.Context, core.GitConnection, string) (string, error) {
	return "tok-SECRET", nil
}
func (h *fakeHost) FileAt(_ context.Context, _ core.GitConnection, _, _, path string) ([]byte, error) {
	if h.devcontainer != nil && path == ".devcontainer/devcontainer.json" {
		return h.devcontainer, nil
	}
	return nil, core.ErrNotFound
}

// fakeResolver returns fixed policy and a resolved config per size.
type fakeResolver struct {
	mu        sync.Mutex
	maxPer    int
	inputs    []ResolveInput
	onCreate  string
	postStart string
	image     string
	// devcontainerJSON becomes Resolved.DevcontainerJSON; nil derives one
	// from the image so different configs produce different prebuild keys.
	devcontainerJSON []byte
}

func (r *fakeResolver) Policy(context.Context) (Policy, error) {
	return Policy{MaxPerUser: r.maxPer, Sizes: []core.MachineOption{
		{Key: "small", CPUs: 2, MemoryMB: 4096, DiskGB: 10},
		{Key: "medium", CPUs: 4, MemoryMB: 8192, DiskGB: 20},
	}}, nil
}

func (r *fakeResolver) Resolve(_ context.Context, in ResolveInput) (Resolved, error) {
	r.mu.Lock()
	r.inputs = append(r.inputs, in)
	r.mu.Unlock()
	cpus, mem := 2.0, int64(4096)
	if in.Size == "medium" {
		cpus, mem = 4, 8192
	}
	image := r.image
	if image == "" {
		image = "webforge/base:bookworm"
	}
	dcJSON := r.devcontainerJSON
	if dcJSON == nil {
		dcJSON = []byte(`{"image":"` + image + `"}`)
	}
	return Resolved{
		DevcontainerJSON: dcJSON,
		Fields: []core.ResolvedField{
			{Path: "image", Value: image, Layer: core.LayerPlatform},
			{Path: "features", Value: "ghcr.io/devcontainers/features/git:1", Layer: core.LayerPlatform},
			{Path: "resources.cpu", Value: fmt.Sprint(cpus), Layer: core.LayerPlatform, Note: "capped from 8 to 2 (locked size small)"},
		},
		Image: image, CPUs: cpus, MemoryMB: mem, DiskGB: 10,
		Env:               map[string]string{"FOO": "bar"},
		OnCreateCommand:   r.onCreate,
		PostCreateCommand: "echo post",
		PostStartCommand:  r.postStart,
		ForwardPorts:      []int{3000, 5432},
		Notes:             []string{"resources.cpu capped from 8 to 2 (locked size small)"},
	}, nil
}

// fakeRunner "builds" by naming an image and starts containers on the engine.
type fakeRunner struct {
	engine   core.Engine
	mu       sync.Mutex
	builds   int
	blockFn  func(ctx context.Context) error
	image    string          // when set, Build returns this instead of a derived name
	prebuilt map[string]bool // prebuild tags the "engine" already has
	tags     []string        // image tag each Build produced
}

func (r *fakeRunner) prebuildTag(key string) string {
	if len(key) > 12 {
		key = key[:12]
	}
	return "webforge-prebuild/" + key
}

// PrebuildTag implements DevcontainerRunner.
func (r *fakeRunner) PrebuildTag(_ context.Context, key string) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.prebuilt == nil {
		r.prebuilt = map[string]bool{}
	}
	tag := r.prebuildTag(key)
	return tag, r.prebuilt[tag], nil
}

func (r *fakeRunner) Build(ctx context.Context, req BuildRequest, log func(string)) (string, error) {
	r.mu.Lock()
	r.builds++
	fn := r.blockFn
	r.mu.Unlock()
	log("building " + req.BaseImage)
	if fn != nil {
		if err := fn(ctx); err != nil {
			return "", err
		}
	}
	if r.image != "" {
		return r.image, nil
	}
	if req.PrebuildKey != "" {
		tag := r.prebuildTag(req.PrebuildKey)
		r.mu.Lock()
		if r.prebuilt == nil {
			r.prebuilt = map[string]bool{}
		}
		r.prebuilt[tag] = true
		r.tags = append(r.tags, tag)
		r.mu.Unlock()
		return tag, nil
	}
	return "webforge-built/" + req.WorkspaceName, nil
}

func (r *fakeRunner) Up(ctx context.Context, spec core.ContainerSpec, log func(string)) (string, error) {
	return r.engine.Run(ctx, spec)
}

func (r *fakeRunner) buildCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.builds
}
