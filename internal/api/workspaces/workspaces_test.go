package workspaces

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"webforge/internal/buildlog"
	"webforge/internal/core"
	"webforge/internal/workspace"
)

var (
	ana   = core.User{ID: 10}
	bo    = core.User{ID: 11}
	admin = core.User{ID: 1, IsAdmin: true}
)

// fakeStore serves the reads the handlers make; other methods panic.
type fakeStore struct {
	core.Store
	mu     sync.Mutex
	ws     map[int64]core.Workspace
	ports  map[int64][]core.Port
	events map[int64][]core.Event
	builds map[int64]core.Build
}

func (f *fakeStore) Workspace(_ context.Context, id int64) (core.Workspace, error) {
	w, ok := f.ws[id]
	if !ok {
		return core.Workspace{}, core.ErrNotFound
	}
	return w, nil
}

func (f *fakeStore) Workspaces(_ context.Context, owner int64) ([]core.Workspace, error) {
	var out []core.Workspace
	for id := int64(1); id <= 10; id++ {
		if w, ok := f.ws[id]; ok && (owner == 0 || w.OwnerID == owner) {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeStore) Ports(_ context.Context, id int64) ([]core.Port, error) { return f.ports[id], nil }

func (f *fakeStore) SetPortVisibility(_ context.Context, id int64, port int, v core.Visibility) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, p := range f.ports[id] {
		if p.Port == port {
			f.ports[id][i].Visibility = v
			return nil
		}
	}
	return core.ErrNotFound
}

func (f *fakeStore) Events(_ context.Context, id int64, _ int) ([]core.Event, error) {
	return f.events[id], nil
}

func (f *fakeStore) LatestBuild(_ context.Context, id int64) (core.Build, error) {
	b, ok := f.builds[id]
	if !ok {
		return core.Build{}, core.ErrNotFound
	}
	return b, nil
}

// fakeLifecycle records calls and returns err.
type fakeLifecycle struct {
	calls []string
	err   error
	req   core.CreateRequest
}

func (l *fakeLifecycle) rec(name string, u core.User, id int64) error {
	l.calls = append(l.calls, fmt.Sprintf("%s:%d:%d", name, u.ID, id))
	return l.err
}

func (l *fakeLifecycle) Resolve(_ context.Context, u core.User, r core.CreateRequest) ([]core.ResolvedField, error) {
	l.req = r
	return []core.ResolvedField{{Path: "image", Value: "base", Layer: core.LayerPlatform}}, l.err
}
func (l *fakeLifecycle) Machines(context.Context) ([]core.MachineOption, error) {
	return []core.MachineOption{{Key: "small", CPUs: 2, MemoryMB: 4096, DiskGB: 10}, {Key: "medium", Disabled: "Not enough free memory"}}, nil
}
func (l *fakeLifecycle) Create(_ context.Context, u core.User, r core.CreateRequest) (core.Workspace, error) {
	l.req = r
	if l.err != nil {
		return core.Workspace{}, l.err
	}
	return core.Workspace{ID: 9, Name: "hello-abc", OwnerID: u.ID, RepoFullName: r.RepoFullName, State: core.StateBuilding}, nil
}
func (l *fakeLifecycle) Start(_ context.Context, u core.User, id int64) error {
	return l.rec("start", u, id)
}
func (l *fakeLifecycle) Stop(_ context.Context, u core.User, id int64) error {
	return l.rec("stop", u, id)
}
func (l *fakeLifecycle) Rebuild(_ context.Context, u core.User, id int64) error {
	return l.rec("rebuild", u, id)
}
func (l *fakeLifecycle) CancelBuild(_ context.Context, u core.User, id int64) error {
	return l.rec("cancel", u, id)
}
func (l *fakeLifecycle) Delete(_ context.Context, u core.User, id int64) error {
	return l.rec("delete", u, id)
}

type env struct {
	h     *Handler
	mux   *http.ServeMux
	store *fakeStore
	lc    *fakeLifecycle
	log   *buildlog.Log
}

func newEnv() *env {
	st := &fakeStore{
		ws: map[int64]core.Workspace{
			1: {ID: 1, Name: "one", OwnerID: ana.ID, RepoFullName: "a/one", State: core.StateRunning},
			2: {ID: 2, Name: "two", OwnerID: bo.ID, RepoFullName: "b/two", State: core.StateStopped},
			3: {ID: 3, Name: "three", OwnerID: ana.ID, RepoFullName: "a/three", State: core.StateBuilding},
		},
		ports:  map[int64][]core.Port{1: {{WorkspaceID: 1, Port: 3000, Visibility: core.VisPrivate, Source: "forwardPorts"}}},
		events: map[int64][]core.Event{1: {{ID: 5, WorkspaceID: 1, Kind: "running"}}},
		builds: map[int64]core.Build{},
	}
	e := &env{store: st, lc: &fakeLifecycle{}, log: buildlog.New("", 100)}
	e.h = &Handler{Lifecycle: e.lc, Store: st, Log: e.log}
	e.mux = http.NewServeMux()
	e.h.Routes(e.mux)
	return e
}

// do runs one request as user (nil = anonymous) and decodes JSON into out.
func (e *env) do(t *testing.T, u *core.User, method, path, body string, out any) int {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if u != nil {
		r = r.WithContext(core.WithUser(r.Context(), *u))
	}
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	if out != nil && w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: decode %q: %v", method, path, w.Body.String(), err)
		}
	}
	return w.Code
}

func TestAuthRequired(t *testing.T) {
	e := newEnv()
	for _, p := range []string{"/api/workspaces", "/api/workspaces/1", "/api/workspaces/1/ports", "/api/machines"} {
		if code := e.do(t, nil, "GET", p, "", nil); code != http.StatusUnauthorized {
			t.Errorf("GET %s = %d", p, code)
		}
	}
}

func TestListAndGet(t *testing.T) {
	e := newEnv()
	var list []workspaceJSON
	if code := e.do(t, &ana, "GET", "/api/workspaces", "", &list); code != 200 || len(list) != 2 || list[0].Repo != "a/one" {
		t.Fatalf("list = %d %+v", code, list)
	}
	if e.do(t, &admin, "GET", "/api/workspaces?all=1", "", &list); len(list) != 3 {
		t.Errorf("admin all = %d", len(list))
	}
	if e.do(t, &bo, "GET", "/api/workspaces?all=1", "", &list); len(list) != 1 {
		t.Errorf("non-admin all ignored? got %d", len(list))
	}

	var one workspaceJSON
	if code := e.do(t, &ana, "GET", "/api/workspaces/1", "", &one); code != 200 || one.Name != "one" || one.State != core.StateRunning {
		t.Errorf("get = %d %+v", code, one)
	}
	if code := e.do(t, &ana, "GET", "/api/workspaces/2", "", nil); code != http.StatusForbidden {
		t.Errorf("other's workspace = %d", code)
	}
	if code := e.do(t, &admin, "GET", "/api/workspaces/2", "", nil); code != 200 {
		t.Errorf("admin get = %d", code)
	}
	if code := e.do(t, &ana, "GET", "/api/workspaces/99", "", nil); code != http.StatusNotFound {
		t.Errorf("missing = %d", code)
	}
}

func TestCreateAndErrorMapping(t *testing.T) {
	e := newEnv()
	body := `{"provider_id":1,"repo":"a/new","branch":"main","size":"small"}`
	var ws workspaceJSON
	if code := e.do(t, &ana, "POST", "/api/workspaces", body, &ws); code != http.StatusCreated || ws.State != core.StateBuilding {
		t.Fatalf("create = %d %+v", code, ws)
	}
	if e.lc.req != (core.CreateRequest{ProviderID: 1, RepoFullName: "a/new", Branch: "main", MachineSize: "small"}) {
		t.Errorf("req = %+v", e.lc.req)
	}
	if code := e.do(t, &ana, "POST", "/api/workspaces", `{"nope":1}`, nil); code != http.StatusBadRequest {
		t.Errorf("unknown field = %d", code)
	}
	cases := map[error]int{
		core.ErrQuota: http.StatusConflict,
		fmt.Errorf("%w: x", workspace.ErrInvalid):       http.StatusBadRequest,
		fmt.Errorf("%w: x", workspace.ErrUnavailable):   http.StatusConflict,
		fmt.Errorf("wrapped: %w", core.ErrForbidden):    http.StatusForbidden,
		fmt.Errorf("db exploded with password=hunter2"): http.StatusInternalServerError,
	}
	for err, want := range cases {
		e.lc.err = err
		var out map[string]string
		if code := e.do(t, &ana, "POST", "/api/workspaces", body, &out); code != want {
			t.Errorf("%v -> %d, want %d", err, code, want)
		}
		if strings.Contains(out["error"], "hunter2") {
			t.Error("internal error leaked")
		}
	}
}

func TestActions(t *testing.T) {
	e := newEnv()
	for _, a := range []string{"start", "stop", "rebuild", "build/cancel"} {
		var ws workspaceJSON
		if code := e.do(t, &ana, "POST", "/api/workspaces/1/"+a, "", &ws); code != http.StatusAccepted || ws.ID != 1 {
			t.Errorf("%s = %d %+v", a, code, ws)
		}
	}
	if code := e.do(t, &ana, "DELETE", "/api/workspaces/1", "", nil); code != http.StatusNoContent {
		t.Errorf("delete = %d", code)
	}
	want := "start:10:1,stop:10:1,rebuild:10:1,cancel:10:1,delete:10:1"
	if got := strings.Join(e.lc.calls, ","); got != want {
		t.Errorf("calls = %s", got)
	}
	e.lc.err = core.ErrIllegalTransition
	if code := e.do(t, &ana, "POST", "/api/workspaces/1/start", "", nil); code != http.StatusConflict {
		t.Errorf("illegal = %d", code)
	}
}

func TestPorts(t *testing.T) {
	e := newEnv()
	var ports []portJSON
	if code := e.do(t, &ana, "GET", "/api/workspaces/1/ports", "", &ports); code != 200 || len(ports) != 1 || ports[0].Port != 3000 {
		t.Fatalf("ports = %d %+v", code, ports)
	}
	if code := e.do(t, &ana, "PATCH", "/api/workspaces/1/ports/3000", `{"visibility":"public"}`, nil); code != http.StatusForbidden {
		t.Errorf("public with default policy = %d", code)
	}
	if code := e.do(t, &ana, "PATCH", "/api/workspaces/1/ports/3000", `{"visibility":"everyone"}`, nil); code != http.StatusBadRequest {
		t.Errorf("bad visibility = %d", code)
	}
	if code := e.do(t, &ana, "PATCH", "/api/workspaces/1/ports/3000", `{"visibility":"org"}`, nil); code != 200 || e.store.ports[1][0].Visibility != core.VisOrg {
		t.Errorf("org = %d %v", code, e.store.ports[1][0].Visibility)
	}
	if code := e.do(t, &bo, "PATCH", "/api/workspaces/1/ports/3000", `{"visibility":"private"}`, nil); code != http.StatusForbidden {
		t.Errorf("other user = %d", code)
	}
	if code := e.do(t, &ana, "PATCH", "/api/workspaces/1/ports/4000", `{"visibility":"org"}`, nil); code != http.StatusNotFound {
		t.Errorf("unknown port = %d", code)
	}
	e.h.PortPolicy = func(context.Context, core.Workspace, core.Visibility) error { return nil }
	if code := e.do(t, &ana, "PATCH", "/api/workspaces/1/ports/3000", `{"visibility":"public"}`, nil); code != 200 {
		t.Errorf("public allowed by policy = %d", code)
	}
}

func TestEventsResolveMachines(t *testing.T) {
	e := newEnv()
	var evs []eventJSON
	if code := e.do(t, &ana, "GET", "/api/workspaces/1/events", "", &evs); code != 200 || len(evs) != 1 || evs[0].Kind != "running" {
		t.Errorf("events = %d %+v", code, evs)
	}
	var res struct {
		Fields []core.ResolvedField `json:"fields"`
	}
	if code := e.do(t, &ana, "POST", "/api/config/resolve", `{"provider_id":1,"repo":"a/x","branch":"main","size":"small"}`, &res); code != 200 || len(res.Fields) != 1 || res.Fields[0].Layer != core.LayerPlatform {
		t.Errorf("resolve = %d %+v", code, res)
	}
	var ms []machineJSON
	if code := e.do(t, &ana, "GET", "/api/machines", "", &ms); code != 200 || len(ms) != 2 || ms[1].Disabled == "" {
		t.Errorf("machines = %d %+v", code, ms)
	}
}

// readSSE reads an SSE body until the server ends the stream.
func readSSE(t *testing.T, srv *httptest.Server, id int) string {
	t.Helper()
	resp, err := srv.Client().Get(fmt.Sprintf("%s/api/workspaces/%d/build/stream", srv.URL, id))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q status %d", ct, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sseServer(e *env, u core.User) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mux.ServeHTTP(w, r.WithContext(core.WithUser(r.Context(), u)))
	}))
}

func TestBuildStreamLive(t *testing.T) {
	e := newEnv()
	srv := sseServer(e, ana)
	defer srv.Close()

	e.log.Step(3, "clone") // before subscribe: arrives via replay
	go func() {
		time.Sleep(50 * time.Millisecond)
		e.log.Line(3, "Cloning into 'three'...")
		e.log.Step(3, "resolve config")
		e.log.Done(3, nil)
	}()
	body := readSSE(t, srv, 3)
	want := "event: step\ndata: {\"step\":\"clone\"}\n\n" +
		"event: line\ndata: {\"line\":\"Cloning into 'three'...\"}\n\n" +
		"event: step\ndata: {\"step\":\"resolve config\"}\n\n" +
		"event: done\ndata: {\"error\":\"\"}\n\n"
	if body != want {
		t.Errorf("stream =\n%s\nwant\n%s", body, want)
	}
}

func TestBuildStreamFinishedWorkspace(t *testing.T) {
	e := newEnv()
	srv := sseServer(e, ana)
	defer srv.Close()

	// Running workspace with nothing buffered (e.g. after a restart).
	if body := readSSE(t, srv, 1); body != "event: done\ndata: {\"error\":\"\"}\n\n" {
		t.Errorf("running = %q", body)
	}
	// Last build failed.
	e.store.ws[1] = core.Workspace{ID: 1, OwnerID: ana.ID, State: core.StateFailed}
	e.store.builds[1] = core.Build{ID: 4, WorkspaceID: 1, Status: "failed"}
	if body := readSSE(t, srv, 1); !strings.Contains(body, `"error":"build failed"`) {
		t.Errorf("failed = %q", body)
	}

	// Another user's stream is forbidden.
	srvBo := sseServer(e, bo)
	defer srvBo.Close()
	resp, err := srvBo.Client().Get(srvBo.URL + "/api/workspaces/1/build/stream")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("other user stream = %d", resp.StatusCode)
	}
}
