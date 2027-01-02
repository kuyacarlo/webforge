package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"webforge/internal/core"
	"webforge/internal/store/memstore"
)

const testToken = "tok123"

// fakeLC records calls and applies simple state changes to the store.
type fakeLC struct {
	st    *memstore.Store
	calls []string
}

func (f *fakeLC) Resolve(_ context.Context, _ core.User, req core.CreateRequest) ([]core.ResolvedField, error) {
	return []core.ResolvedField{
		{Path: "image", Value: "node:20-bookworm", Layer: core.LayerRepo},
		{Path: "resources", Value: req.MachineSize, Layer: core.LayerPlatform, Note: "capped from 8 to 4 CPUs"},
		{Path: "dotfiles", Value: "kuya-carlo/dotfiles", Layer: core.LayerUser},
	}, nil
}
func (f *fakeLC) Machines(context.Context) ([]core.MachineOption, error) {
	return []core.MachineOption{
		{Key: "small", CPUs: 2, MemoryMB: 4096, DiskGB: 10},
		{Key: "medium", CPUs: 4, MemoryMB: 8192, DiskGB: 20},
		{Key: "large", CPUs: 6, MemoryMB: 12288, DiskGB: 40, Disabled: "Not enough free memory"},
	}, nil
}
func (f *fakeLC) Create(ctx context.Context, u core.User, req core.CreateRequest) (core.Workspace, error) {
	f.calls = append(f.calls, "create "+req.RepoFullName+" "+req.MachineSize)
	return f.st.CreateWorkspace(ctx, core.Workspace{Name: "auto", OwnerID: u.ID, RepoFullName: req.RepoFullName, Branch: req.Branch, MachineSize: req.MachineSize, State: core.StateBuilding})
}
func (f *fakeLC) Start(_ context.Context, _ core.User, id int64) error   { return f.rec("start", id) }
func (f *fakeLC) Stop(_ context.Context, _ core.User, id int64) error    { return f.rec("stop", id) }
func (f *fakeLC) Rebuild(_ context.Context, _ core.User, id int64) error { return f.rec("rebuild", id) }
func (f *fakeLC) CancelBuild(_ context.Context, _ core.User, id int64) error {
	return f.rec("cancel", id)
}
func (f *fakeLC) Delete(_ context.Context, _ core.User, id int64) error { return f.rec("delete", id) }
func (f *fakeLC) rec(op string, id int64) error {
	f.calls = append(f.calls, op+" "+itoa(id))
	return nil
}

func itoa(i int64) string { return strconv.FormatInt(i, 10) }

type fakePolicies struct{ p Policy }

func (f *fakePolicies) Get(context.Context) (Policy, error) { return f.p, nil }
func (f *fakePolicies) Set(_ context.Context, key string, on bool) error {
	if key == PolicyPublicPorts {
		f.p.PublicPorts = on
	}
	return nil
}

// memAdmin adapts memstore's extra user methods to the Admin interface.
type memAdmin struct{ st *memstore.Store }

func (m memAdmin) Users(ctx context.Context) ([]AdminUser, error) {
	rows, err := m.st.Users(ctx)
	var out []AdminUser
	for _, r := range rows {
		out = append(out, AdminUser{User: r.User, Login: r.User.DisplayName, Disabled: r.Disabled})
	}
	return out, err
}
func (m memAdmin) SetUserDisabled(ctx context.Context, id int64, d bool) error {
	return m.st.SetUserDisabled(ctx, id, d)
}
func (m memAdmin) AddProvider(_ context.Context, p core.GitProvider) error {
	m.st.AddProvider(p)
	return nil
}

type env struct {
	st    *memstore.Store
	lc    *fakeLC
	mux   *http.ServeMux
	admin core.User
	user  core.User
	ws    map[string]core.Workspace
}

// newEnv seeds one admin with three workspaces and one member with none.
func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	st := memstore.New()
	gh := st.AddProvider(core.GitProvider{Kind: core.ProviderGitHub, BaseURL: "https://github.com"})
	admin, _ := st.UpsertUserFromProvider(ctx, gh.ID, "kuya-carlo", "kuya-carlo", "k@example.com", "")
	user, _ := st.UpsertUserFromProvider(ctx, gh.ID, "mara-santos", "mara-santos", "m@example.com", "")
	e := &env{st: st, lc: &fakeLC{st: st}, admin: admin, user: user, ws: map[string]core.Workspace{}}
	for _, w := range []core.Workspace{
		{Name: "para-po", RepoFullName: "kuya-carlo/para-po", Branch: "main", MachineSize: "medium", State: core.StateRunning},
		{Name: "sgsite", RepoFullName: "seekers-guild/sgsite", Branch: "main", MachineSize: "small", State: core.StateStopped},
		{Name: "freestack", RepoFullName: "freestackhq/freestack", Branch: "redesign", MachineSize: "small", State: core.StateBuilding},
	} {
		w.OwnerID = admin.ID
		w, _ = st.CreateWorkspace(ctx, w)
		e.ws[w.Name] = w
	}
	st.UpsertPort(ctx, core.Port{WorkspaceID: e.ws["para-po"].ID, Port: 3000, Label: "Web app", Visibility: core.VisPrivate, Source: "forwardPorts"})
	st.SaveAdminConfig(ctx, "defaults:\n  image: webforge/base:bookworm\n")

	h := New(Deps{
		Store: st, Lifecycle: e.lc, CSRFToken: func(*http.Request) string { return testToken },
		CurrentUser: func(r *http.Request) (core.User, bool) {
			switch r.Header.Get("X-Test-User") {
			case "admin":
				return admin, true
			case "user":
				return user, true
			}
			return core.User{}, false
		},
		Admin:    memAdmin{st},
		Policies: &fakePolicies{p: Policy{IdleMaxMinutes: 60, MaxRunning: 4}},
		ValidateConfig: func(y string) []string {
			if strings.Contains(y, "\t") {
				return []string{"line 2: tabs are not allowed in YAML"}
			}
			return nil
		},
		HostStats: func(context.Context) (core.HostStats, error) {
			return core.HostStats{CPUs: 8, CPUPercent: 41, MemTotalMB: 32768, MemUsedMB: 19046, DiskTotalGB: 500, DiskUsedGB: 170, RunningCount: 1}, nil
		},
		PortURL: func(w core.Workspace, p core.Port) string { return "https://3000-" + w.Name + ".ws.example.dev" },
	})
	e.mux = http.NewServeMux()
	h.Routes(e.mux)
	return e
}

func (e *env) do(method, path, who string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	r := httptest.NewRequest(method, path, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	r.Header.Set("X-Test-User", who)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	return w
}

func mustContain(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Errorf("body missing %q", s)
		}
	}
}

func TestLoginAndAuthRedirects(t *testing.T) {
	e := newEnv(t)
	w := e.do("GET", "/login", "", nil, nil)
	if w.Code != 200 {
		t.Fatalf("login = %d", w.Code)
	}
	mustContain(t, w.Body.String(), "Sign in to WebForge", "Continue with GitHub", "github.com", "auth/1/login")

	for _, p := range []string{"/", "/new", "/settings", "/w/1"} {
		if w := e.do("GET", p, "", nil, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
			t.Errorf("%s anonymous = %d %s, want redirect to /login", p, w.Code, w.Header().Get("Location"))
		}
	}
	if w := e.do("GET", "/signed-out", "", nil, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "You're signed out") {
		t.Errorf("signed-out = %d", w.Code)
	}
}

func TestDashboardFiltersAndSearch(t *testing.T) {
	e := newEnv(t)
	w := e.do("GET", "/", "admin", nil, nil)
	if w.Code != 200 {
		t.Fatalf("dashboard = %d", w.Code)
	}
	b := w.Body.String()
	mustContain(t, b, "Workspaces", "para-po", "sgsite", "freestack", "4 vCPU · 8 GB", ">Open<", ">Start<", ">View logs<", `href="admin"`, `<base href="/app/">`)
	if !strings.Contains(b, `All <span class="text-text-3 font-mono">3</span>`) || !strings.Contains(b, `Active <span class="text-text-3 font-mono">2</span>`) {
		t.Error("tab counts wrong")
	}

	b = e.do("GET", "/?filter=stopped", "admin", nil, map[string]string{"HX-Request": "true"}).Body.String()
	if strings.Contains(b, "para-po") || !strings.Contains(b, "sgsite") {
		t.Error("stopped filter should show only sgsite")
	}
	b = e.do("GET", "/?filter=stopped&q=para", "admin", nil, nil).Body.String()
	mustContain(t, b, "No workspaces in this view.")

	// Member has no workspaces: first run, and no Admin link.
	w = e.do("GET", "/", "user", nil, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/welcome" {
		t.Fatalf("empty dashboard = %d %s", w.Code, w.Header().Get("Location"))
	}
	if b := e.do("GET", "/welcome", "user", nil, nil).Body.String(); strings.Contains(b, `href="admin"`) {
		t.Error("Admin link shown to non-admin")
	}
}

func TestCSRF(t *testing.T) {
	e := newEnv(t)
	id := itoa(e.ws["para-po"].ID)
	if w := e.do("POST", "/w/"+id+"/stop", "admin", url.Values{}, nil); w.Code != http.StatusForbidden {
		t.Fatalf("no token = %d, want 403", w.Code)
	}
	if w := e.do("POST", "/w/"+id+"/stop", "admin", url.Values{"csrf_token": {"wrong"}}, nil); w.Code != http.StatusForbidden {
		t.Fatalf("bad token = %d, want 403", w.Code)
	}
	if len(e.lc.calls) != 0 {
		t.Fatalf("lifecycle called despite bad token: %v", e.lc.calls)
	}
	w := e.do("POST", "/w/"+id+"/stop", "admin", url.Values{"csrf_token": {testToken}}, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("form post = %d", w.Code)
	}
	w = e.do("POST", "/w/"+id+"/start", "admin", url.Values{}, map[string]string{"HX-Request": "true", "X-CSRF-Token": testToken})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `hx-swap-oob`) {
		t.Fatalf("htmx post = %d %s", w.Code, w.Body.String())
	}
	if len(e.lc.calls) != 2 {
		t.Fatalf("calls = %v", e.lc.calls)
	}
	// The form field the auth lane checks is csrf_token; the old name must not work.
	if w := e.do("POST", "/w/"+id+"/stop", "admin", url.Values{"csrf": {testToken}}, nil); w.Code != http.StatusForbidden {
		t.Fatalf("legacy csrf field = %d, want 403", w.Code)
	}
	b := e.do("GET", "/", "admin", nil, nil).Body.String()
	mustContain(t, b, `name="csrf_token" value="`+testToken+`"`, `action="auth/logout"`, `aria-label="Sign out"`)
}

func TestWorkspaceDetailAndPorts(t *testing.T) {
	e := newEnv(t)
	ws := e.ws["para-po"]
	id := itoa(ws.ID)
	b := e.do("GET", "/w/"+id, "admin", nil, nil).Body.String()
	mustContain(t, b, "Open in browser", "Public (admin disabled)", "3000-para-po.ws.example.dev", "Ports", "Config", "Lifecycle", "Events", "Type <code")

	hx := map[string]string{"HX-Request": "true", "X-CSRF-Token": testToken}
	w := e.do("POST", "/w/"+id+"/ports/3000", "admin", url.Values{"visibility": {"public"}}, hx)
	mustContain(t, w.Body.String(), "disabled by your admin")
	ports, _ := e.st.Ports(context.Background(), ws.ID)
	if ports[0].Visibility != core.VisPrivate {
		t.Fatal("public visibility saved despite policy")
	}
	e.do("POST", "/w/"+id+"/ports/3000", "admin", url.Values{"visibility": {"org"}}, hx)
	ports, _ = e.st.Ports(context.Background(), ws.ID)
	if ports[0].Visibility != core.VisOrg {
		t.Fatal("org visibility not saved")
	}

	// Another user's workspace is a 404, and delete needs the exact name.
	if w := e.do("GET", "/w/"+id, "user", nil, nil); w.Code != 404 {
		t.Fatalf("foreign workspace = %d", w.Code)
	}
	e.do("POST", "/w/"+id+"/delete", "admin", url.Values{"csrf_token": {testToken}, "confirm": {"nope"}}, nil)
	if len(e.lc.calls) != 0 {
		t.Fatalf("delete ran without confirmation: %v", e.lc.calls)
	}
}

func TestNewWorkspaceResolveAndCreate(t *testing.T) {
	e := newEnv(t)
	b := e.do("GET", "/new/resolve?repo=1:kuya-carlo/para-po&size=medium", "admin", nil, map[string]string{"HX-Request": "true"}).Body.String()
	mustContain(t, b, `id="branch-section"`, `hx-swap-oob="true"`, "capped from 8 to 4 CPUs", "locked", "bg-dot-building", "bg-accent", "bg-text-3")

	b = e.do("GET", "/new", "admin", nil, nil).Body.String()
	mustContain(t, b, "New workspace", "Not enough free memory", "disabled", "Create workspace")

	w := e.do("POST", "/new", "admin", url.Values{"csrf_token": {testToken}, "repo": {"1:kuya-carlo/webforge"}, "branch": {"main"}, "size": {"small"}, "name": {"webforge-api"}}, nil)
	if w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), "/build") {
		t.Fatalf("create = %d %s", w.Code, w.Header().Get("Location"))
	}
	if _, err := e.st.WorkspaceByName(context.Background(), "webforge-api"); err != nil {
		t.Fatalf("custom name not applied: %v", err)
	}
}

func TestBuildPage(t *testing.T) {
	e := newEnv(t)
	id := itoa(e.ws["freestack"].ID)
	b := e.do("GET", "/w/"+id+"/build", "admin", nil, nil).Body.String()
	// The page subscribes to the engine's JSON stream through the htmx SSE extension.
	mustContain(t, b, "Cancel build", `aria-disabled="true"`, "Clone repository", `hx-ext="sse"`,
		`sse-connect="/app/api/workspaces/`+id+`/build/stream"`, `sse-swap="step,line,done"`, `data-step="clone"`)

	// The UI must not register the stream itself: the engine API owns that route.
	if w := e.do("GET", "/api/workspaces/"+id+"/build/stream", "admin", nil, nil); w.Code != 404 {
		t.Fatalf("UI served the build stream: %d", w.Code)
	}

	// After "done", the client refetches the header with the outcome.
	b = e.do("GET", "/w/"+id+"/build?done=1", "admin", nil, nil).Body.String()
	mustContain(t, b, "Ready", `href="/app/w/`+id+`/ide" class="btn btn-primary`)
	b = e.do("GET", "/w/"+id+"/build?done=1&error=postCreateCommand+exited+1", "admin", nil, nil).Body.String()
	mustContain(t, b, "Failed", "postCreateCommand exited 1", "Rebuild")
	if strings.Contains(b, "sse-connect") {
		t.Error("finished build page still connects to the stream")
	}
}

func TestConfigCopyBlock(t *testing.T) {
	e := newEnv(t)
	ws := e.ws["para-po"]
	e.st.SaveConfig(context.Background(), ws.ID, []byte(`[{"path":"image","value":"node:20","layer":"repo"}]`), nil, ".devcontainer/devcontainer.json")
	b := e.do("GET", "/w/"+itoa(ws.ID)+"?tab=config", "admin", nil, nil).Body.String()
	mustContain(t, b, "image: node:20", `data-copy="#merged-config"`, "Copy")
}

func TestAdmin(t *testing.T) {
	e := newEnv(t)
	if w := e.do("GET", "/admin", "user", nil, nil); w.Code != 404 {
		t.Fatalf("non-admin /admin = %d", w.Code)
	}
	b := e.do("GET", "/admin", "admin", nil, nil).Body.String()
	mustContain(t, b, "Instance admin", "3.3 / 8 cores", "18.6 / 32 GB", "170 / 500 GB", "1 / 4 max", "webforge/base:bookworm", "OAuth app · GitHub", "mara-santos")
	if n := strings.Count(b, ">Force stop<"); n != 1 {
		t.Fatalf("Force stop buttons = %d, want 1 (running rows only)", n)
	}

	hx := map[string]string{"HX-Request": "true", "X-CSRF-Token": testToken}
	w := e.do("POST", "/admin/config", "admin", url.Values{"yaml": {"defaults:\n\timage: x\n"}}, hx)
	mustContain(t, w.Body.String(), "tabs are not allowed", "Nothing was saved")
	if y, _ := e.st.AdminConfig(context.Background()); strings.Contains(y, "\t") {
		t.Fatal("invalid config saved")
	}
	w = e.do("POST", "/admin/config", "admin", url.Values{"yaml": {"defaults: {}\n"}}, hx)
	mustContain(t, w.Body.String(), "Saved.")
	if y, _ := e.st.AdminConfig(context.Background()); y != "defaults: {}\n" {
		t.Fatalf("config not saved: %q", y)
	}
	e.do("POST", "/admin/users/"+itoa(e.user.ID)+"/disable", "admin", url.Values{}, hx)
	if users, _ := e.st.Users(context.Background()); !users[1].Disabled {
		t.Fatal("user not disabled")
	}
	if w := e.do("POST", "/admin/users/"+itoa(e.admin.ID)+"/disable", "admin", url.Values{}, hx); !strings.Contains(w.Body.String(), "disable your own account") {
		t.Fatal("admin could disable themselves")
	}
	if w := e.do("POST", "/admin/config", "user", url.Values{"yaml": {"x"}}, hx); w.Code != 404 {
		t.Fatalf("non-admin save = %d", w.Code)
	}
}

// errStore fails one read to exercise the 500 page.
type errStore struct{ *memstore.Store }

func (errStore) Workspaces(context.Context, int64) ([]core.Workspace, error) {
	return nil, errors.New("pq: password authentication failed for user webforge")
}

func TestErrorPages(t *testing.T) {
	e := newEnv(t)
	if w := e.do("GET", "/no/such/page", "admin", nil, nil); w.Code != 404 || !strings.Contains(w.Body.String(), "This page doesn't exist") {
		t.Fatalf("404 = %d", w.Code)
	}
	if w := e.do("GET", "/w/999", "admin", nil, nil); w.Code != 404 {
		t.Fatalf("missing workspace = %d", w.Code)
	}

	h := New(Deps{Store: errStore{e.st}, Lifecycle: e.lc, CSRFToken: func(*http.Request) string { return testToken },
		CurrentUser: func(*http.Request) (core.User, bool) { return e.admin, true }})
	mux := http.NewServeMux()
	h.Routes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	b := w.Body.String()
	if w.Code != 500 || !strings.Contains(b, "Error ID") || !strings.Contains(b, "req_") {
		t.Fatalf("500 page = %d", w.Code)
	}
	if strings.Contains(b, "password") || strings.Contains(b, "goroutine") {
		t.Fatal("500 page leaks error details")
	}
}

func TestAgoInline(t *testing.T) {
	defer func(old func() time.Time) { now = old }(now)
	n := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)
	now = func() time.Time { return n }
	for in, want := range map[time.Time]string{
		n.Add(-3 * time.Hour): "3 hours ago",
		n.AddDate(0, 0, -1):   "yesterday",
		n.AddDate(0, 0, -9):   "last week",
		n.AddDate(0, 0, -20):  "Nov 4",
		n.AddDate(-1, 0, 0):   "Nov 24, 2025",
	} {
		if got := agoInline(in); got != want {
			t.Errorf("agoInline(%v) = %q, want %q", in, got, want)
		}
	}
}

// Below 50rem every data table stacks its rows: no inner horizontal scroll
// hides the status pill or the row's action.
func TestTablesStackOnPhones(t *testing.T) {
	e := newEnv(t)
	pp := itoa(e.ws["para-po"].ID)
	e.st.PutSecret(context.Background(), core.Secret{UserID: e.admin.ID, Name: "NPM_TOKEN", Value: "x"})
	for path, want := range map[string][]string{
		"/":         {`<td class="st-pill`, ">Running</span></td>", `<td class="st-act`},
		"/admin":    {`<td class="st-pill`, `data-label="Memory"`, `<td class="st-act`},
		"/w/" + pp:  {`<td class="st-main`, `data-label="Source"`},
		"/settings": {`<td class="st-main`, `<td class="st-act`},
	} {
		b := e.do("GET", path, "admin", nil, nil).Body.String()
		mustContain(t, b, append(want, `class="stack`)...)
		if strings.Contains(b, `<table class="min-w-[`) {
			t.Errorf("%s: table keeps a min width on phones", path)
		}
	}
}
