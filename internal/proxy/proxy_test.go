package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"webforge/internal/core"
)

// fixture is a tiny in-memory world: users, workspaces, ports and backends.
type fixture struct {
	t        *testing.T
	h        *Handler
	now      time.Time
	max      core.Visibility
	users    map[int64]core.User
	ws       map[string]core.Workspace
	ports    map[int64][]core.Port
	backends map[int]string // container port -> backend host:port
	orgs     map[int64]bool // user id -> org member
	orgCalls int
	mu       sync.Mutex
}

var (
	owner    = core.User{ID: 1, DisplayName: "owner"}
	admin    = core.User{ID: 2, DisplayName: "admin", IsAdmin: true}
	member   = core.User{ID: 3, DisplayName: "member"}
	stranger = core.User{ID: 4, DisplayName: "stranger"}
	testKey  = []byte("0123456789abcdef0123456789abcdef")
)

func newFixture(t *testing.T) *fixture {
	f := &fixture{
		t:   t,
		now: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC),
		max: core.VisPublic,
		users: map[int64]core.User{
			1: owner, 2: admin, 3: member, 4: stranger,
		},
		ws: map[string]core.Workspace{
			"demo":   {ID: 10, Name: "demo", OwnerID: 1, ProviderID: 7, RepoFullName: "acme/app", State: core.StateRunning, ContainerID: "c-demo"},
			"sleepy": {ID: 11, Name: "sleepy", OwnerID: 1, State: core.StateStopped},
		},
		ports: map[int64][]core.Port{
			10: {
				{WorkspaceID: 10, Port: 3000, Visibility: core.VisPrivate},
				{WorkspaceID: 10, Port: 4000, Visibility: core.VisOrg},
				{WorkspaceID: 10, Port: 5000, Visibility: core.VisPublic},
			},
		},
		backends: map[int]string{},
		orgs:     map[int64]bool{3: true},
	}
	h, err := New(Options{
		Domain:        "example.com",
		Secure:        true,
		Key:           testKey,
		Dashboard:     http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "dashboard:"+r.URL.Path) }),
		SessionCookie: "webforge_session",
		Workspaces:    f,
		Users:         f,
		Ports:         f,
		Addrs:         f,
		Sessions:      f,
		Orgs:          f,
		Policy:        PolicyFunc(func(context.Context) core.Visibility { return f.max }),
		Now:           func() time.Time { return f.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.h = h
	return f
}

func (f *fixture) WorkspaceByName(_ context.Context, name string) (core.Workspace, error) {
	if w, ok := f.ws[name]; ok {
		return w, nil
	}
	return core.Workspace{}, core.ErrNotFound
}

func (f *fixture) UserByID(_ context.Context, id int64) (core.User, error) {
	if u, ok := f.users[id]; ok {
		return u, nil
	}
	return core.User{}, core.ErrNotFound
}

func (f *fixture) Ports(_ context.Context, id int64) ([]core.Port, error) { return f.ports[id], nil }

func (f *fixture) Addr(_ context.Context, containerID string, port int) (string, error) {
	if a, ok := f.backends[port]; ok && containerID == "c-demo" {
		return a, nil
	}
	return "", errors.New("no such port")
}

func (f *fixture) UserFromRequestCookie(_ context.Context, v string) (core.User, error) {
	for _, u := range f.users {
		if v == "sess-"+u.DisplayName {
			return u, nil
		}
	}
	return core.User{}, core.ErrUnauthenticated
}

func (f *fixture) IsOrgMember(_ context.Context, u core.User, w core.Workspace) (bool, error) {
	f.mu.Lock()
	f.orgCalls++
	f.mu.Unlock()
	return f.orgs[u.ID], nil
}

// backend starts an upstream for a container port and records what it saw.
func (f *fixture) backend(port int, fn http.HandlerFunc) {
	srv := httptest.NewServer(fn)
	f.t.Cleanup(srv.Close)
	f.backends[port] = strings.TrimPrefix(srv.URL, "http://")
}

func (f *fixture) do(method, rawURL string, mod func(*http.Request)) *http.Response {
	r := httptest.NewRequest(method, rawURL, nil)
	if mod != nil {
		mod(r)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w.Result()
}

func browser(r *http.Request) { r.Header.Set("Accept", "text/html,application/xhtml+xml") }

func withCookie(c *http.Cookie) func(*http.Request) {
	return func(r *http.Request) { browser(r); r.AddCookie(c) }
}

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func echo(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "backend:"+r.URL.RequestURI()) }

func TestParseHost(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		host string
		kind hostKind
		tgt  target
	}{
		{"webforge.example.com", hostDashboard, target{}},
		{"WEBFORGE.example.com:8443", hostDashboard, target{}},
		{"demo.ws.example.com", hostWorkspace, target{Workspace: "demo"}},
		{"3000-demo.ws.example.com", hostWorkspace, target{Workspace: "demo", Port: 3000}},
		{"3000-my-app.ws.example.com", hostWorkspace, target{Workspace: "my-app", Port: 3000}},
		{"03000-demo.ws.example.com", hostUnknown, target{}}, // non-canonical port
		{"70000-demo.ws.example.com", hostUnknown, target{}}, // out of range
		{"3100-demo.ws.example.com", hostUnknown, target{}},  // IDE port is never a forwarded port
		{"a.b.ws.example.com", hostUnknown, target{}},        // nested label
		{"ws.example.com", hostUnknown, target{}},            // bare ws
		{"-demo.ws.example.com", hostUnknown, target{}},      // invalid label
		{"example.com", hostUnknown, target{}},               // apex not configured as dashboard
		{"demo.ws.example.com.evil.net", hostUnknown, target{}},
	}
	for _, c := range cases {
		kind, tgt := f.h.parseHost(c.host)
		if kind != c.kind || tgt != c.tgt {
			t.Errorf("%s: got %v %+v, want %v %+v", c.host, kind, tgt, c.kind, c.tgt)
		}
	}
}

func TestDashboardAndUnknownHosts(t *testing.T) {
	f := newFixture(t)
	if got := body(t, f.do("GET", "https://webforge.example.com/app/new", nil)); got != "dashboard:/new" {
		t.Errorf("dashboard got %q", got)
	}
	if resp := f.do("GET", "https://webforge.example.com/", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("landing root reached the dashboard origin directly: %d", resp.StatusCode)
	}
	resp := f.do("GET", "https://webforge.example.com/app", nil)
	if resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != "/app/" {
		t.Errorf("dashboard prefix canonical redirect = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	redirect, err := New(Options{Domain: "example.com", Key: testKey,
		Dashboard:     http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/login", http.StatusSeeOther) }),
		SessionCookie: "s", Workspaces: f, Users: f, Ports: f, Addrs: f, Sessions: f})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	redirect.ServeHTTP(w, httptest.NewRequest("GET", "https://webforge.example.com/app/new", nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/app/login" {
		t.Errorf("dashboard redirect lost base path: %d %q", w.Code, w.Header().Get("Location"))
	}
	resp = f.do("GET", "https://other.example.com/", browser)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown host status %d", resp.StatusCode)
	}
	resp = f.do("GET", "https://nope.ws.example.com/", browser)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body(t, resp), "Workspace not found") {
		t.Errorf("unknown workspace status %d", resp.StatusCode)
	}

	// Bare apex as the dashboard host.
	h2, err := New(Options{Domain: "example.com", DashboardHost: "example.com", Key: testKey, Dashboard: f.h.o.Dashboard,
		SessionCookie: "s", Workspaces: f, Users: f, Ports: f, Addrs: f, Sessions: f})
	if err != nil {
		t.Fatal(err)
	}
	if kind, _ := h2.parseHost("example.com"); kind != hostDashboard {
		t.Errorf("apex dashboard kind %v", kind)
	}
	h3, err := New(Options{Domain: "example.com", Key: testKey, Dashboard: f.h.o.Dashboard,
		SessionCookie: "s", Workspaces: f, Users: f, Ports: f, Addrs: f, Sessions: f})
	if err != nil {
		t.Fatal(err)
	}
	if kind, _ := h3.parseHost("webforge.example.com"); kind != hostDashboard {
		t.Errorf("default app dashboard kind %v", kind)
	}
}

func TestNewValidates(t *testing.T) {
	if _, err := New(Options{Domain: "example.com"}); err == nil {
		t.Error("want error for missing dependencies")
	}
}

// The full browser flow: ws host -> dashboard authorize -> callback -> content.
func TestRedirectDance(t *testing.T) {
	f := newFixture(t)
	var seenCookies string
	f.backend(3000, func(w http.ResponseWriter, r *http.Request) {
		seenCookies = r.Header.Get("Cookie")
		if r.Host != "3000-demo.ws.example.com" {
			t.Errorf("upstream host %q", r.Host)
		}
		echo(w, r)
	})

	// 1. Unauthenticated browser hit redirects to the dashboard.
	resp := f.do("GET", "https://3000-demo.ws.example.com/app?x=1", browser)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("step1 status %d", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Host != "webforge.example.com" || loc.Path != "/app/proxy/authorize" || loc.Scheme != "https" ||
		loc.Query().Get("host") != "3000-demo.ws.example.com" || loc.Query().Get("rd") != "/app?x=1" {
		t.Fatalf("step1 location %s", loc)
	}

	// 2. Dashboard checks the session and access, then hands out a ticket.
	resp = f.do("GET", loc.String(), func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "webforge_session", Value: "sess-owner"})
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("step2 status %d: %s", resp.StatusCode, body(t, resp))
	}
	if len(resp.Cookies()) != 0 {
		t.Errorf("authorize must not set cookies: %v", resp.Cookies())
	}
	cb, _ := url.Parse(resp.Header.Get("Location"))
	if cb.Host != "3000-demo.ws.example.com" || cb.Path != "/__webforge/callback" || cb.Query().Get("ticket") == "" {
		t.Fatalf("step2 location %s", cb)
	}

	// 3. Callback sets a host-only cookie and returns to the original path.
	resp = f.do("GET", cb.String(), nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/app?x=1" {
		t.Fatalf("step3 status %d location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	raw := resp.Header.Get("Set-Cookie")
	for _, want := range []string{"__Host-webforge_ws=", "Path=/", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(raw, want) {
			t.Errorf("cookie %q missing %q", raw, want)
		}
	}
	if strings.Contains(strings.ToLower(raw), "domain=") {
		t.Errorf("cookie must be host-only: %q", raw)
	}
	wsCookie := resp.Cookies()[0]

	// 4. The cookie opens the port; neither our cookie nor the dashboard one reaches the app.
	resp = f.do("GET", "https://3000-demo.ws.example.com/app?x=1", func(r *http.Request) {
		r.AddCookie(wsCookie)
		r.AddCookie(&http.Cookie{Name: "webforge_session", Value: "sess-owner"})
		r.AddCookie(&http.Cookie{Name: "app", Value: "keep"})
	})
	if got := body(t, resp); got != "backend:/app?x=1" {
		t.Fatalf("step4 got %d %q", resp.StatusCode, got)
	}
	if seenCookies != "app=keep" {
		t.Errorf("upstream saw cookies %q", seenCookies)
	}

	// 5. The ticket is single use.
	resp = f.do("GET", cb.String(), nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("ticket replay status %d", resp.StatusCode)
	}

	// 6. The cookie is bound to its host.
	resp = f.do("GET", "https://4000-demo.ws.example.com/", func(r *http.Request) { r.AddCookie(wsCookie) })
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-host cookie status %d", resp.StatusCode)
	}
}

func TestTicketRules(t *testing.T) {
	f := newFixture(t)
	issue := func() string {
		resp := f.do("GET", "https://webforge.example.com/app/proxy/authorize?host=demo.ws.example.com&rd=/x", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: "webforge_session", Value: "sess-owner"})
		})
		loc, _ := url.Parse(resp.Header.Get("Location"))
		return loc.Query().Get("ticket")
	}

	// Ticket for one host cannot be redeemed on another.
	tk := issue()
	if resp := f.do("GET", "https://3000-demo.ws.example.com/__webforge/callback?ticket="+url.QueryEscape(tk), nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("wrong host status %d", resp.StatusCode)
	}

	// Tickets expire after 60 s.
	tk = issue()
	f.now = f.now.Add(61 * time.Second)
	if resp := f.do("GET", "https://demo.ws.example.com/__webforge/callback?ticket="+url.QueryEscape(tk), nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("expired ticket status %d", resp.StatusCode)
	}

	// A tampered ticket is rejected.
	tk = issue()
	if resp := f.do("GET", "https://demo.ws.example.com/__webforge/callback?ticket="+url.QueryEscape(tk+"x"), nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("tampered ticket status %d", resp.StatusCode)
	}

	// A cookie value is not a ticket.
	c := f.h.newCookie("demo.ws.example.com", owner.ID)
	if resp := f.do("GET", "https://demo.ws.example.com/__webforge/callback?ticket="+url.QueryEscape(c.Value), nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("cookie-as-ticket status %d", resp.StatusCode)
	}
}

func TestAuthorizeEndpoint(t *testing.T) {
	f := newFixture(t)
	sess := func(name string) func(*http.Request) {
		return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "webforge_session", Value: "sess-" + name}) }
	}
	base := "https://webforge.example.com/app/proxy/authorize?"

	// No session: go sign in first, then come back.
	resp := f.do("GET", base+"host=3000-demo.ws.example.com&rd=/", nil)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || loc.Path != "/app/login" || !strings.HasPrefix(loc.Query().Get("next"), "/app/proxy/authorize?") {
		t.Errorf("no session: %d %s", resp.StatusCode, loc)
	}

	cases := []struct {
		name, query, user string
		status            int
	}{
		{"stranger on private port", "host=3000-demo.ws.example.com", "stranger", http.StatusForbidden},
		{"member on IDE", "host=demo.ws.example.com", "member", http.StatusForbidden},
		{"admin on IDE", "host=demo.ws.example.com", "admin", http.StatusFound},
		{"member on org port", "host=4000-demo.ws.example.com", "member", http.StatusFound},
		{"dashboard host is not a target", "host=webforge.example.com", "owner", http.StatusBadRequest},
		{"foreign host", "host=evil.com", "owner", http.StatusBadRequest},
		{"unknown workspace", "host=nope.ws.example.com", "owner", http.StatusNotFound},
	}
	for _, c := range cases {
		resp := f.do("GET", base+c.query, sess(c.user))
		if resp.StatusCode != c.status {
			t.Errorf("%s: status %d, want %d", c.name, resp.StatusCode, c.status)
		}
	}

	// rd must stay a local path; anything else falls back to "/".
	for _, rd := range []string{"https://evil.com/", "//evil.com/", "/\\evil.com", "relative"} {
		resp := f.do("GET", base+"host=demo.ws.example.com&rd="+url.QueryEscape(rd), sess("owner"))
		loc, _ := url.Parse(resp.Header.Get("Location"))
		cb := f.do("GET", loc.String(), nil)
		if got := cb.Header.Get("Location"); got != "/" {
			t.Errorf("rd %q redirected to %q", rd, got)
		}
	}
}

func TestNonBrowserGets403(t *testing.T) {
	f := newFixture(t)
	f.backend(3000, echo)
	resp := f.do("GET", "https://3000-demo.ws.example.com/api", func(r *http.Request) { r.Header.Set("Accept", "application/json") })
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status %d", resp.StatusCode)
	}
	if resp.Header.Get("Location") != "" {
		t.Error("non-browser must not be redirected")
	}
}

// Who reaches which port, for every visibility and policy ceiling.
func TestVisibilityMatrix(t *testing.T) {
	const ok, redirect, forbidden = http.StatusOK, http.StatusFound, http.StatusForbidden
	cases := []struct {
		port   int
		max    core.Visibility
		viewer *core.User // nil = anonymous browser
		want   int
	}{
		// private
		{3000, core.VisPublic, &owner, ok},
		{3000, core.VisPublic, &admin, ok},
		{3000, core.VisPublic, &member, forbidden},
		{3000, core.VisPublic, &stranger, forbidden},
		{3000, core.VisPublic, nil, redirect},
		// org
		{4000, core.VisPublic, &owner, ok},
		{4000, core.VisPublic, &member, ok},
		{4000, core.VisPublic, &stranger, forbidden},
		{4000, core.VisPublic, nil, redirect},
		{4000, core.VisPrivate, &member, forbidden}, // policy caps org to private
		// public
		{5000, core.VisPublic, nil, ok},
		{5000, core.VisPublic, &stranger, ok},
		{5000, core.VisOrg, nil, redirect}, // policy caps public to org
		{5000, core.VisOrg, &member, ok},   // ...which members still reach
		{5000, core.VisOrg, &stranger, forbidden},
		{5000, core.VisPrivate, &member, forbidden},
		// unlisted port defaults to private
		{6000, core.VisPublic, &owner, ok},
		{6000, core.VisPublic, &member, forbidden},
	}
	for _, c := range cases {
		name := "anon"
		if c.viewer != nil {
			name = c.viewer.DisplayName
		}
		t.Run(fmt.Sprintf("%d/%s/%s", c.port, c.max, name), func(t *testing.T) {
			f := newFixture(t)
			f.max = c.max
			f.backend(c.port, echo)
			host := fmt.Sprintf("%d-demo.ws.example.com", c.port)
			mod := browser
			if c.viewer != nil {
				mod = withCookie(f.h.newCookie(host, c.viewer.ID))
			}
			resp := f.do("GET", "https://"+host+"/", mod)
			if resp.StatusCode != c.want {
				t.Errorf("status %d, want %d", resp.StatusCode, c.want)
			}
		})
	}
}

func TestOrgMembershipIsCached(t *testing.T) {
	f := newFixture(t)
	f.backend(4000, echo)
	c := withCookie(f.h.newCookie("4000-demo.ws.example.com", member.ID))
	for range 3 {
		f.do("GET", "https://4000-demo.ws.example.com/", c)
	}
	if f.orgCalls != 1 {
		t.Errorf("org calls = %d, want 1", f.orgCalls)
	}
	f.now = f.now.Add(2 * time.Minute)
	f.do("GET", "https://4000-demo.ws.example.com/", c)
	if f.orgCalls != 2 {
		t.Errorf("org calls after expiry = %d, want 2", f.orgCalls)
	}
}

func TestCookieExpires(t *testing.T) {
	f := newFixture(t)
	f.backend(3000, echo)
	c := f.h.newCookie("3000-demo.ws.example.com", owner.ID)
	f.now = f.now.Add(DefaultCookieTTL + time.Second)
	resp := f.do("GET", "https://3000-demo.ws.example.com/", withCookie(c))
	if resp.StatusCode != http.StatusFound {
		t.Errorf("expired cookie status %d", resp.StatusCode)
	}
}

func TestIDETokenInjection(t *testing.T) {
	f := newFixture(t)
	var seen *http.Request
	f.backend(IDEPort, func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(context.Background())
		http.SetCookie(w, &http.Cookie{Name: "vscode-tkn", Value: "leak", Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "vscode-other", Value: "ok", Path: "/"})
		echo(w, r)
	})
	host := "demo.ws.example.com"
	resp := f.do("GET", "https://"+host+"/?folder=/workspaces/app", func(r *http.Request) {
		withCookie(f.h.newCookie(host, owner.ID))(r)
		r.AddCookie(&http.Cookie{Name: "vscode-tkn", Value: "forged"})
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	want := IDEToken(testKey, 10)
	if c, err := seen.Cookie("vscode-tkn"); err != nil || c.Value != want {
		t.Errorf("upstream token cookie = %v, %v; want %q", c, err, want)
	}
	if n := strings.Count(seen.Header.Get("Cookie"), "vscode-tkn="); n != 1 {
		t.Errorf("upstream cookie header %q", seen.Header.Get("Cookie"))
	}
	if strings.Contains(seen.Header.Get("Cookie"), "webforge_ws") {
		t.Error("ws cookie forwarded to IDE")
	}
	for _, c := range resp.Cookies() {
		if c.Name == "vscode-tkn" {
			t.Errorf("token cookie reached the browser: %v", c)
		}
	}
	if len(resp.Cookies()) != 1 {
		t.Errorf("other cookies should pass: %v", resp.Cookies())
	}
	if strings.Contains(body(t, resp), want) {
		t.Error("token in body")
	}
	if IDEToken(testKey, 10) == IDEToken(testKey, 11) || IDEToken(testKey, 10) == IDEToken([]byte("other"), 10) {
		t.Error("IDE token must depend on key and workspace")
	}
}

func TestStoppedWorkspace(t *testing.T) {
	f := newFixture(t)
	resp := f.do("GET", "https://sleepy.ws.example.com/", withCookie(f.h.newCookie("sleepy.ws.example.com", owner.ID)))
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body(t, resp), "stopped") {
		t.Errorf("status %d", resp.StatusCode)
	}
	// A stranger learns nothing about state.
	resp = f.do("GET", "https://sleepy.ws.example.com/", withCookie(f.h.newCookie("sleepy.ws.example.com", stranger.ID)))
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("stranger status %d", resp.StatusCode)
	}
}

func TestUnreachableBackend(t *testing.T) {
	f := newFixture(t)
	resp := f.do("GET", "https://7000-demo.ws.example.com/", withCookie(f.h.newCookie("7000-demo.ws.example.com", owner.ID)))
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
}

// User content may not plant cookies on the parent domain.
func TestSetCookieDomainStripped(t *testing.T) {
	f := newFixture(t)
	f.backend(5000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "webforge_session=evil; Domain=example.com; Path=/; HttpOnly")
		w.Header().Add("Set-Cookie", "__Host-webforge_ws=clobber; Path=/")
		w.Header().Add("Set-Cookie", "plain=1; Path=/")
	})
	resp := f.do("GET", "https://5000-demo.ws.example.com/", nil)
	got := resp.Header.Values("Set-Cookie")
	want := []string{"webforge_session=evil; Path=/; HttpOnly", "plain=1; Path=/"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("set-cookie = %q, want %q", got, want)
	}
}

func TestWebSocketThroughProxy(t *testing.T) {
	f := newFixture(t)
	f.backend(3000, func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, msg, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, append([]byte("echo:"), msg...)); err != nil {
				return
			}
		}
	})
	srv := httptest.NewServer(f.h)
	defer srv.Close()
	host := "3000-demo.ws.example.com"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Without a cookie the upgrade is refused.
	_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/socket", &websocket.DialOptions{Host: host})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("anonymous upgrade: err=%v resp=%v", err, resp)
	}

	hdr := http.Header{}
	hdr.Set("Cookie", f.h.newCookie(host, owner.ID).String())
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/socket", &websocket.DialOptions{Host: host, HTTPHeader: hdr})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	for _, msg := range []string{"hello", "world"} {
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		_, got, err := conn.Read(ctx)
		if err != nil || string(got) != "echo:"+msg {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	conn.Close(websocket.StatusNormalClosure, "")
}

func TestGitOrgs(t *testing.T) {
	host := &fakeGitHost{members: map[string]bool{"acme": true, "group/sub": true}}
	g := GitOrgs{
		Conns: connFinder(func(_ context.Context, uid, pid int64) (core.GitConnection, error) {
			if uid == 4 {
				return core.GitConnection{}, core.ErrNotFound
			}
			return core.GitConnection{UserID: uid, ProviderID: pid}, nil
		}),
		Host: func(pid int64) (core.GitHost, error) { return host, nil },
	}
	cases := []struct {
		user core.User
		repo string
		want bool
	}{
		{member, "acme/app", true},
		{member, "other/app", false},
		{member, "group/sub/app", true}, // GitLab subgroup
		{stranger, "acme/app", false},   // no connection to the provider
		{member, "noslash", false},
	}
	for _, c := range cases {
		got, err := g.IsOrgMember(context.Background(), c.user, core.Workspace{ProviderID: 7, RepoFullName: c.repo})
		if err != nil || got != c.want {
			t.Errorf("%s %s: %v %v, want %v", c.user.DisplayName, c.repo, got, err, c.want)
		}
	}
}

type connFinder func(ctx context.Context, uid, pid int64) (core.GitConnection, error)

func (f connFinder) Connection(ctx context.Context, uid, pid int64) (core.GitConnection, error) {
	return f(ctx, uid, pid)
}

type fakeGitHost struct {
	core.GitHost
	members map[string]bool
}

func (h *fakeGitHost) IsOrgMember(_ context.Context, _ core.GitConnection, org string) (bool, error) {
	return h.members[org], nil
}

// An engine may return a bare container IP; the proxy adds the target port.
func TestBareIPAddr(t *testing.T) {
	f := newFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(echo))
	t.Cleanup(srv.Close)
	host, portStr, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	port, _ := strconv.Atoi(portStr)
	f.backends[port] = host
	f.ports[10] = append(f.ports[10], core.Port{WorkspaceID: 10, Port: port, Visibility: core.VisPublic})
	resp := f.do("GET", "https://"+portStr+"-demo.ws.example.com/x", nil)
	if b := body(t, resp); resp.StatusCode != http.StatusOK || b != "backend:/x" {
		t.Errorf("status %d body %q", resp.StatusCode, b)
	}
}
