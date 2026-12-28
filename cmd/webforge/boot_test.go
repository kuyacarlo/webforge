package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"webforge/internal/core"
	"webforge/internal/provider/providertest"
	"webforge/internal/secretbox"
	"webforge/internal/store"
	"webforge/internal/store/storetest"
)

const bootDomain = "example.test"

// bootServer runs the real server on a loopback listener against a fresh
// schema of the test database and a fake GitHub.
type bootServer struct {
	addr   string
	fake   *providertest.Fake
	client *http.Client // resolves *.example.test to the server
	env    map[string]string
	done   chan error
}

func freshSchemaURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv(storetest.EnvURL)
	if base == "" {
		t.Skipf("%s not set; run scripts/test-db.sh", storetest.EnvURL)
	}
	ctx := context.Background()
	suffix := make([]byte, 6)
	rand.Read(suffix)
	schema := "wftest_boot_" + hex.EncodeToString(suffix)
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		admin.Close(ctx)
	})
	u, _ := url.Parse(base)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func startBoot(t *testing.T, extra map[string]string) *bootServer {
	t.Helper()
	dsn := freshSchemaURL(t)
	fake := providertest.New(t, core.ProviderGitHub)
	key := make([]byte, 32)
	rand.Read(key)
	dir := t.TempDir()
	env := map[string]string{
		"WEBFORGE_DOMAIN":               bootDomain,
		"WEBFORGE_LISTEN":               "127.0.0.1:0",
		"WEBFORGE_DATABASE_URL":         dsn,
		"WEBFORGE_SECRET_KEY":           base64.StdEncoding.EncodeToString(key),
		"WEBFORGE_DATA_DIR":             dir,
		"WEBFORGE_RUNTIME_DIR":          filepath.Join(dir, "runtime"),
		"WEBFORGE_SECURE_COOKIES":       "false",
		"WEBFORGE_GITHUB_CLIENT_ID":     fake.ClientID,
		"WEBFORGE_GITHUB_CLIENT_SECRET": fake.ClientSecret,
		"WEBFORGE_GITHUB_URL":           fake.URL(),
		"DOCKER_HOST":                   os.Getenv("DOCKER_HOST"),
	}
	for k, v := range extra {
		env[k] = v
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, func(k string) string { return env[k] }, ln) }()
	b := &bootServer{addr: ln.Addr().String(), fake: fake, env: env, done: done}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run returned %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("server did not shut down")
		}
	})

	// Every *.example.test name dials the server, like wildcard DNS would.
	dialer := &net.Dialer{}
	jar, _ := cookiejar.New(nil)
	b.client = &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if h, _, _ := net.SplitHostPort(addr); strings.HasSuffix(h, "."+bootDomain) {
				addr = b.addr
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}}
	b.waitHealthy(t)
	return b
}

func (b *bootServer) waitHealthy(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-b.done:
			t.Fatalf("server exited early: %v", err)
		default:
		}
		resp, err := http.Get("http://" + b.addr + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("server never became healthy")
}

func (b *bootServer) get(t *testing.T, rawURL string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", rawURL, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

const dash = "http://webforge." + bootDomain
const dashApp = dash + "/app"

func TestBootSignInAndRouting(t *testing.T) {
	b := startBoot(t, nil)

	// The origin rejects the landing root; Cloudflare owns it, and forwards /app.
	if resp, _ := b.get(t, dash+"/", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("origin landing root = %d", resp.StatusCode)
	}
	if resp, _ := b.get(t, "http://"+b.addr+"/healthz", nil); resp.StatusCode != 200 {
		t.Fatalf("origin /healthz = %d", resp.StatusCode)
	}
	if resp, body := b.get(t, dashApp+"/login", nil); resp.StatusCode != 200 || !strings.Contains(body, `href="auth/github/login`) {
		t.Fatalf("/login = %d %s", resp.StatusCode, body)
	}

	// Anonymous /api/me is refused.
	if resp, _ := b.get(t, dashApp+"/api/me", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon /api/me = %d", resp.StatusCode)
	}

	// Fake GitHub OAuth -> callback -> session on the dashboard host.
	resp, body := b.get(t, dashApp+"/auth/github/login?next=/api/me", nil)
	if resp.StatusCode != 200 || resp.Request.URL.Host != "webforge."+bootDomain || resp.Request.URL.Path != "/app/api/me" {
		t.Fatalf("sign-in ended at %s (%d): %s", resp.Request.URL, resp.StatusCode, body)
	}
	var me struct {
		ID      int64  `json:"id"`
		IsAdmin bool   `json:"is_admin"`
		CSRF    string `json:"csrf_token"`
	}
	if err := json.Unmarshal([]byte(body), &me); err != nil || me.ID == 0 || !me.IsAdmin || me.CSRF == "" {
		t.Fatalf("/api/me = %s (%v)", body, err)
	}

	// The seeded webforge.yml drives the machine list.
	resp, body = b.get(t, dashApp+"/api/machines", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "small") {
		t.Fatalf("/api/machines = %d %s", resp.StatusCode, body)
	}

	// Writes without the CSRF token are refused.
	req, _ := http.NewRequest("POST", dashApp+"/api/workspaces", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	if r, err := b.client.Do(req); err != nil || r.StatusCode != http.StatusForbidden {
		t.Fatalf("POST without CSRF = %v %v", r, err)
	} else {
		r.Body.Close()
	}

	// *.ws hosts go to the workspace proxy: unknown names 404 there,
	// a private workspace sends a browser through the dashboard to authorize.
	if resp, _ := b.get(t, "http://nope.ws."+bootDomain+"/", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown ws = %d", resp.StatusCode)
	}
	if resp, _ := b.get(t, "http://3000-nope.ws."+bootDomain+"/", map[string]string{"Accept": "application/json"}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown port host = %d", resp.StatusCode)
	}
	noFollow := *b.client
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	wsReq, _ := http.NewRequest("GET", "http://boot-ws.ws."+bootDomain+"/", nil)
	wsReq.Header.Set("Accept", "text/html")
	// No workspace row yet: still 404 from the proxy.
	if r, err := noFollow.Do(wsReq); err != nil || r.StatusCode != http.StatusNotFound {
		t.Fatalf("missing ws = %v %v", r, err)
	}

	// Agent heartbeats reach the API on an internal host without a token -> 401.
	hb, _ := http.NewRequest("POST", "http://"+b.addr+"/agent/heartbeat", strings.NewReader(`{}`))
	if r, err := http.DefaultClient.Do(hb); err != nil || r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("heartbeat without token = %v %v", r, err)
	}
}

// A private workspace host redirects an anonymous browser to the dashboard
// authorize endpoint; the signed-in owner gets through the access check.
func TestBootWorkspaceHostRoutesToProxy(t *testing.T) {
	b := startBoot(t, nil)
	resp, body := b.get(t, dashApp+"/auth/github/login?next=/api/me", nil)
	var me struct {
		ID int64 `json:"id"`
	}
	if resp.Request.URL.Path != "/app/api/me" || json.Unmarshal([]byte(body), &me) != nil || me.ID == 0 {
		t.Fatalf("sign-in failed at %s: %s", resp.Request.URL, body)
	}
	st, closeStore := openTestStore(t, b.env)
	defer closeStore()
	ctx := context.Background()
	provs, err := st.Providers(ctx)
	if err != nil || len(provs) != 1 {
		t.Fatalf("providers = %v %v", provs, err)
	}
	ws, err := st.CreateWorkspace(ctx, core.Workspace{Name: "boot-ws", OwnerID: me.ID, ProviderID: provs[0].ID,
		RepoFullName: "octo/hello", Branch: "main", MachineSize: "small", State: core.StateRunning,
		ContainerID: "wftest-integration-missing", VolumeName: "wftest-integration-vol"})
	if err != nil {
		t.Fatal(err)
	}

	anon := &http.Client{Transport: b.client.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("GET", "http://"+ws.Name+".ws."+bootDomain+"/", nil)
	req.Header.Set("Accept", "text/html")
	r, err := anon.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	loc, _ := url.Parse(r.Header.Get("Location"))
	if r.StatusCode/100 != 3 || loc == nil || loc.Host != "webforge."+bootDomain || loc.Path != "/app/proxy/authorize" {
		t.Fatalf("anon ws = %d Location %q", r.StatusCode, r.Header.Get("Location"))
	}

	// The owner passes the ticket dance; the container does not exist, so the
	// proxy answers 502 from the ws host after the access check.
	resp, body = b.get(t, "http://"+ws.Name+".ws."+bootDomain+"/", map[string]string{"Accept": "text/html"})
	if resp.Request.URL.Host != ws.Name+".ws."+bootDomain || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("owner ws = %d at %s: %.200s", resp.StatusCode, resp.Request.URL, body)
	}
}

// openTestStore opens the server's database with the server's secret key.
func openTestStore(t *testing.T, env map[string]string) (*store.Store, func()) {
	t.Helper()
	key, _ := base64.StdEncoding.DecodeString(env["WEBFORGE_SECRET_KEY"])
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(context.Background(), env["WEBFORGE_DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	return store.New(pool, box), pool.Close
}

// newClient is a browser with its own cookie jar on the same wildcard DNS.
func (b *bootServer) newClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, Timeout: b.client.Timeout, Transport: b.client.Transport}
}

type session struct {
	c    *http.Client
	id   int64
	csrf string
}

// signIn runs the fake GitHub OAuth flow as login and returns the session.
func (b *bootServer) signIn(t *testing.T, login string) (session, int) {
	t.Helper()
	b.fake.Login = login
	c := b.newClient()
	resp, err := c.Get(dashApp + "/auth/github/login?next=/api/me")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var me struct {
		ID   int64  `json:"id"`
		CSRF string `json:"csrf_token"`
	}
	if resp.StatusCode == 200 {
		json.NewDecoder(resp.Body).Decode(&me)
	}
	return session{c: c, id: me.ID, csrf: me.CSRF}, resp.StatusCode
}

func (s session) do(t *testing.T, method, rawURL string, form url.Values) (*http.Response, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		form.Set("csrf_token", s.csrf)
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, rawURL, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "text/html")
	resp, err := s.c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestBootUI(t *testing.T) {
	b := startBoot(t, nil)

	// Signed out: /login renders the provider button, / sends browsers to it.
	anon := session{c: b.newClient()}
	if resp, body := anon.do(t, "GET", dashApp+"/login", nil); resp.StatusCode != 200 || !strings.Contains(body, `href="auth/github/login`) {
		t.Fatalf("/login = %d %.300s", resp.StatusCode, body)
	}
	if resp, _ := anon.do(t, "GET", dashApp+"/", nil); resp.Request.URL.Path != "/app/login" {
		t.Fatalf("anon / ended at %s", resp.Request.URL)
	}

	admin, code := b.signIn(t, "octo")
	if code != 200 || admin.id == 0 {
		t.Fatalf("sign-in = %d", code)
	}

	// First run: no workspaces -> /welcome lists repos through the Repos adapter.
	resp, body := admin.do(t, "GET", dashApp+"/", nil)
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/app/welcome" || !strings.Contains(body, "acme/app") {
		t.Fatalf("/ first run = %d at %s: %.300s", resp.StatusCode, resp.Request.URL, body)
	}

	// With a workspace, / renders the workspace list.
	st, closeStore := openTestStore(t, b.env)
	defer closeStore()
	ctx := context.Background()
	provs, _ := st.Providers(ctx)
	if _, err := st.CreateWorkspace(ctx, core.Workspace{Name: "ui-ws", OwnerID: admin.id, ProviderID: provs[0].ID,
		RepoFullName: "acme/app", Branch: "main", MachineSize: "small", State: core.StateStopped, VolumeName: "wftest-integration-ui"}); err != nil {
		t.Fatal(err)
	}
	resp, body = admin.do(t, "GET", dashApp+"/", nil)
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/app/" || !strings.Contains(body, "ui-ws") {
		t.Fatalf("/ = %d at %s: %.300s", resp.StatusCode, resp.Request.URL, body)
	}

	// Unknown paths get the UI 404; API and auth routes still win over "/".
	if resp, body := admin.do(t, "GET", dashApp+"/no/such/page", nil); resp.StatusCode != 404 || !strings.Contains(body, "This page doesn") {
		t.Fatalf("404 = %d %.200s", resp.StatusCode, body)
	}
	if resp, body := admin.do(t, "GET", dashApp+"/api/me", nil); resp.StatusCode != 200 || !strings.Contains(body, `"csrf_token"`) {
		t.Fatalf("/api/me = %d %.200s", resp.StatusCode, body)
	}
	noFollow := *admin.c
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if r, err := noFollow.Get(dashApp + "/auth/github/login"); err != nil || r.StatusCode != http.StatusFound || !strings.HasPrefix(r.Header.Get("Location"), b.fake.URL()) {
		t.Fatalf("/auth/github/login = %v %v", r, err)
	}

	// Admin renders every adapter-backed panel.
	resp, body = admin.do(t, "GET", dashApp+"/admin", nil)
	for _, want := range []string{"Public ports", "octo", "ui-ws", "small"} {
		if resp.StatusCode != 200 || !strings.Contains(body, want) {
			t.Fatalf("/admin = %d lacks %q", resp.StatusCode, want)
		}
	}

	// Public ports switch rewrites locked.portVisibility.max in webforge.yml.
	if resp, _ := admin.do(t, "POST", dashApp+"/admin/policies/public-ports", url.Values{"on": {"true"}}); resp.StatusCode != 200 {
		t.Fatalf("public-ports = %d", resp.StatusCode)
	}
	if yml, _ := st.AdminConfig(ctx); !strings.Contains(yml, "max: public") {
		t.Fatalf("webforge.yml after toggle:\n%s", yml)
	}

	// Disabling a user ends their session and refuses their next sign-in.
	other, code := b.signIn(t, "hubot")
	if code != 200 {
		t.Fatalf("second sign-in = %d", code)
	}
	if resp, _ := admin.do(t, "POST", fmt.Sprintf("%s/admin/users/%d/disable", dashApp, other.id), url.Values{}); resp.StatusCode != 200 {
		t.Fatalf("disable = %d", resp.StatusCode)
	}
	if resp, _ := other.do(t, "GET", dashApp+"/api/me", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled user's /api/me = %d", resp.StatusCode)
	}
	if _, code := b.signIn(t, "hubot"); code == 200 {
		t.Fatal("disabled user signed in again")
	}

	// Closed sign-up refuses new users but keeps existing ones.
	if resp, _ := admin.do(t, "POST", dashApp+"/admin/policies/open-signup", url.Values{"on": {"false"}}); resp.StatusCode != 200 {
		t.Fatalf("open-signup = %d", resp.StatusCode)
	}
	if _, code := b.signIn(t, "newcomer"); code == 200 {
		t.Fatal("new user signed in with sign-up closed")
	}
	if _, code := b.signIn(t, "octo"); code != 200 {
		t.Fatalf("existing user refused with sign-up closed: %d", code)
	}

	// Sign out lands on /signed-out and the session is gone.
	resp, body = admin.do(t, "POST", dashApp+"/auth/logout", url.Values{})
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/app/signed-out" || !strings.Contains(body, "signed out") {
		t.Fatalf("logout = %d at %s", resp.StatusCode, resp.Request.URL)
	}
	if resp, _ := admin.do(t, "GET", dashApp+"/api/me", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("/api/me after logout = %d", resp.StatusCode)
	}
}
