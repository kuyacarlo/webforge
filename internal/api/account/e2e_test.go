package account_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"webforge/internal/api/account"
	"webforge/internal/auth"
	"webforge/internal/core"
	"webforge/internal/provider"
	"webforge/internal/provider/providertest"
	"webforge/internal/secretbox"
	"webforge/internal/store"
	"webforge/internal/store/storetest"
)

type stack struct {
	srv  *httptest.Server
	fake *providertest.Fake
	st   *store.Store
	prov core.GitProvider
}

// newStack wires the real store, auth and account handlers against a fake GitHub.
func newStack(t *testing.T) *stack {
	t.Helper()
	ctx := context.Background()
	key := make([]byte, 32)
	rand.Read(key)
	box, _ := secretbox.New(key)
	st := store.New(storetest.Migrated(t), box)
	fake := providertest.New(t, core.ProviderGitHub)
	prov, err := st.UpsertProvider(ctx, core.GitProvider{Kind: core.ProviderGitHub, BaseURL: fake.URL(),
		OAuthClientID: fake.ClientID, OAuthClientSecret: fake.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	a, err := auth.New(auth.Config{Store: st, Box: box, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a.Routes(mux)
	account.New(st, a, func(p core.GitProvider) (core.GitHost, error) { return provider.New(p, nil) }).Routes(mux)
	h = a.Middleware(mux)
	return &stack{srv: srv, fake: fake, st: st, prov: prov}
}

type client struct {
	t    *testing.T
	s    *stack
	http *http.Client
	csrf string
}

func (s *stack) signIn(t *testing.T, login string) *client {
	t.Helper()
	s.fake.Login = login
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, s: s, http: &http.Client{Jar: jar}}
	resp, err := c.http.Get(s.srv.URL + "/auth/github/login?next=/api/me")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/api/me" {
		t.Fatalf("sign-in ended at %s (%d)", resp.Request.URL, resp.StatusCode)
	}
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	json.NewDecoder(resp.Body).Decode(&me)
	c.csrf = me.CSRF
	return c
}

func (c *client) do(method, path string, body any, out any) int {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.s.srv.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if c.csrf != "" {
		req.Header.Set(auth.CSRFHeader, c.csrf)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			c.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
		}
	}
	return resp.StatusCode
}

type me struct {
	ID          int64  `json:"id"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
	IsAdmin     bool   `json:"is_admin"`
	CSRF        string `json:"csrf_token"`
	Connections []struct {
		ProviderID int64  `json:"provider_id"`
		Kind       string `json:"kind"`
		Login      string `json:"login"`
	} `json:"connections"`
}

// The acceptance test: fake GitHub OAuth -> login -> callback -> session cookie -> /api/me is the admin.
func TestEndToEndSignInMakesFirstUserAdmin(t *testing.T) {
	s := newStack(t)
	c := s.signIn(t, "octo")
	var m me
	if code := c.do("GET", "/api/me", nil, &m); code != 200 {
		t.Fatalf("/api/me = %d", code)
	}
	if m.ID == 0 || !m.IsAdmin || m.DisplayName != "Octo Cat" || m.Email != "octo@example.com" || m.CSRF == "" ||
		len(m.Connections) != 1 || m.Connections[0].Kind != "github" || m.Connections[0].Login != "octo" {
		t.Fatalf("me = %+v", m)
	}
	var m2 me
	s.signIn(t, "hubot").do("GET", "/api/me", nil, &m2)
	if m2.IsAdmin || m2.ID == m.ID {
		t.Fatalf("second user = %+v", m2)
	}

	anon := &client{t: t, s: s, http: http.DefaultClient}
	if code := anon.do("GET", "/api/me", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("anon /api/me = %d", code)
	}
}

func TestReposFromConnection(t *testing.T) {
	s := newStack(t)
	c := s.signIn(t, "octo")
	var repos []struct {
		ProviderID    int64  `json:"provider_id"`
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
	}
	if code := c.do("GET", "/api/repos", nil, &repos); code != 200 || len(repos) != 2 {
		t.Fatalf("repos = %d %+v", code, repos)
	}
	if code := c.do("GET", "/api/repos?provider="+itoa(s.prov.ID)+"&q=acme", nil, &repos); code != 200 || len(repos) != 1 ||
		repos[0].FullName != "acme/app" || !repos[0].Private || repos[0].ProviderID != s.prov.ID {
		t.Fatalf("filtered = %d %+v", code, repos)
	}
	if code := c.do("GET", "/api/repos?provider=999", nil, nil); code != http.StatusNotFound {
		t.Fatalf("unknown provider = %d", code)
	}
	// Expired token whose refresh the host rejects: ask to sign in again, never use the stale token.
	var m me
	c.do("GET", "/api/me", nil, &m)
	conn, _ := s.st.Connection(context.Background(), m.ID, s.prov.ID)
	saved := conn
	conn.RefreshToken, conn.ExpiresAt = "not-the-fakes", time.Now().Add(-time.Minute)
	s.st.SaveConnection(context.Background(), conn)
	if code := c.do("GET", "/api/repos", nil, nil); code != http.StatusFailedDependency {
		t.Fatalf("failed refresh = %d", code)
	}
	s.st.SaveConnection(context.Background(), saved)
	// Token revoked at the host: a clear error, not an empty list.
	s.fake.Token = "rotated-elsewhere"
	if code := c.do("GET", "/api/repos", nil, nil); code != http.StatusFailedDependency {
		t.Fatalf("revoked token = %d", code)
	}
}

func TestSettingsRoundTripAndCSRF(t *testing.T) {
	s := newStack(t)
	c := s.signIn(t, "octo")
	var got map[string]any
	if code := c.do("GET", "/api/settings", nil, &got); code != 200 || got["idle_minutes"] != float64(0) {
		t.Fatalf("defaults = %d %v", code, got)
	}
	in := map[string]any{"dotfiles_repo": "octo/dotfiles", "dotfiles_install": "./install.sh", "default_size": "medium", "idle_minutes": 45}
	if code := c.do("PUT", "/api/settings", in, &got); code != 200 || got["dotfiles_repo"] != "octo/dotfiles" {
		t.Fatalf("put = %d %v", code, got)
	}
	c.do("GET", "/api/settings", nil, &got)
	if got["idle_minutes"] != float64(45) || got["default_size"] != "medium" {
		t.Fatalf("after put = %v", got)
	}
	if code := c.do("PUT", "/api/settings", map[string]any{"idle_minutes": -1}, nil); code != http.StatusBadRequest {
		t.Fatalf("negative idle = %d", code)
	}
	// htmx form posts work too.
	req, _ := http.NewRequest("PUT", s.srv.URL+"/api/settings", strings.NewReader("dotfiles_repo=a%2Fb&idle_minutes=10&csrf_token="+c.csrf))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, _ := c.http.Do(req); resp.StatusCode != 200 {
		t.Fatalf("form put = %d", resp.StatusCode)
	}
	c.do("GET", "/api/settings", nil, &got)
	if got["dotfiles_repo"] != "a/b" || got["idle_minutes"] != float64(10) {
		t.Fatalf("after form put = %v", got)
	}

	noCSRF := *c
	noCSRF.csrf = ""
	if code := noCSRF.do("PUT", "/api/settings", in, nil); code != http.StatusForbidden {
		t.Fatalf("put without csrf = %d", code)
	}
}

func TestSecretsAreWriteOnly(t *testing.T) {
	s := newStack(t)
	c := s.signIn(t, "octo")
	if code := c.do("PUT", "/api/secrets", map[string]any{"name": "NPM_TOKEN", "value": "npm_supersecret"}, nil); code != 200 {
		t.Fatalf("put = %d", code)
	}
	if code := c.do("PUT", "/api/secrets", map[string]any{"name": "NPM_TOKEN", "value": "scoped_supersecret", "scope_repo": "acme/app"}, nil); code != 200 {
		t.Fatalf("put scoped = %d", code)
	}
	for _, bad := range []map[string]any{{"name": "1BAD", "value": "x"}, {"name": "has space", "value": "x"}, {"name": "OK", "value": ""}} {
		if code := c.do("PUT", "/api/secrets", bad, nil); code != http.StatusBadRequest {
			t.Fatalf("bad secret %v = %d", bad, code)
		}
	}

	req, _ := http.NewRequest("GET", s.srv.URL+"/api/secrets", nil)
	resp, _ := c.http.Do(req)
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), "supersecret") || strings.Contains(string(raw), `"value"`) {
		t.Fatalf("GET /api/secrets leaks values: %s", raw)
	}
	var list []struct {
		ID        int64   `json:"id"`
		Name      string  `json:"name"`
		ScopeRepo *string `json:"scope_repo"`
	}
	json.Unmarshal(raw, &list)
	if len(list) != 2 || list[0].Name != "NPM_TOKEN" || list[0].ScopeRepo != nil || list[1].ScopeRepo == nil {
		t.Fatalf("list = %s", raw)
	}

	// Another user cannot delete it; the owner can.
	other := s.signIn(t, "hubot")
	if code := other.do("DELETE", "/api/secrets/"+itoa(list[0].ID), nil, nil); code != http.StatusNotFound {
		t.Fatalf("other delete = %d", code)
	}
	if code := c.do("DELETE", "/api/secrets/"+itoa(list[0].ID), nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete = %d", code)
	}
	c.do("GET", "/api/secrets", nil, &list)
	if len(list) != 1 {
		t.Fatalf("after delete = %d", len(list))
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }
