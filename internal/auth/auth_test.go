package auth_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"webforge/internal/auth"
	"webforge/internal/core"
	"webforge/internal/provider/providertest"
	"webforge/internal/secretbox"
	"webforge/internal/store"
	"webforge/internal/store/storetest"
)

var ctx = context.Background()

type env struct {
	fake *providertest.Fake
	st   *store.Store
	a    *auth.Auth
	srv  *httptest.Server
	prov core.GitProvider
}

func setup(t *testing.T, secure bool) *env {
	t.Helper()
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
	a, err := auth.New(auth.Config{Store: st, Box: box, BaseURL: srv.URL, SecureCookies: secure})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a.Routes(mux)
	mux.Handle("GET /whoami", a.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := core.UserFrom(r.Context())
		json.NewEncoder(w).Encode(map[string]any{"id": u.ID, "admin": u.IsAdmin, "csrf": auth.CSRFToken(r)})
	})))
	mux.Handle("POST /write", a.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })))
	mux.Handle("GET /admin", a.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "admin") })))
	mux.Handle("GET /dash", a.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "dash") })))
	h = a.Middleware(mux)
	return &env{fake: fake, st: st, a: a, srv: srv, prov: prov}
}

func newClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

// signIn runs the full redirect dance and returns the client holding the session.
func (e *env) signIn(t *testing.T, login string) *http.Client {
	t.Helper()
	e.fake.Login = login
	c := newClient()
	resp, err := c.Get(e.srv.URL + "/auth/github/login?next=/whoami")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/whoami" {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("sign-in ended at %s with %d: %s", resp.Request.URL, resp.StatusCode, b)
	}
	return c
}

func whoami(t *testing.T, e *env, c *http.Client) (id int64, admin bool, csrf string) {
	t.Helper()
	resp, err := c.Get(e.srv.URL + "/whoami")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		ID    int64
		Admin bool
		CSRF  string
	}
	json.NewDecoder(resp.Body).Decode(&out)
	return out.ID, out.Admin, out.CSRF
}

func noRedirect(c *http.Client) *http.Client {
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cc
}

func TestLoginFlowCreatesAdminSessionAndConnection(t *testing.T) {
	e := setup(t, false)
	c := e.signIn(t, "octo")
	id, admin, csrf := whoami(t, e, c)
	if id == 0 || !admin || len(csrf) < 32 {
		t.Fatalf("id=%d admin=%v csrf=%d", id, admin, len(csrf))
	}
	conn, err := e.st.Connection(ctx, id, e.prov.ID)
	if err != nil || conn.AccessToken != e.fake.Token || conn.ExternalLogin != "octo" {
		t.Fatalf("connection: %v", err)
	}
	// Second account is not admin.
	c2 := e.signIn(t, "hubot")
	if id2, admin2, _ := whoami(t, e, c2); id2 == id || admin2 {
		t.Fatalf("second user id=%d admin=%v", id2, admin2)
	}
	// Login by numeric provider id works too.
	resp, err := noRedirect(newClient()).Get(e.srv.URL + "/auth/" + itoa(e.prov.ID) + "/login")
	if err != nil || resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), e.fake.URL()) {
		t.Fatalf("login by id: %v %v", err, resp.StatusCode)
	}
	if resp, _ := http.Get(e.srv.URL + "/auth/bitbucket/login"); resp.StatusCode != 404 {
		t.Fatalf("unknown provider = %d", resp.StatusCode)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestSessionCookieAttributes(t *testing.T) {
	for _, secure := range []bool{false, true} {
		e := setup(t, secure)
		c := noRedirect(newClient())
		resp, _ := c.Get(e.srv.URL + "/auth/github/login")
		authURL := resp.Header.Get("Location")
		// Follow the provider leg by hand so we can read the raw Set-Cookie on callback.
		pr, _ := c.Get(authURL)
		cb, _ := url.Parse(pr.Header.Get("Location"))
		req, _ := http.NewRequest("GET", cb.String(), nil)
		for _, ck := range resp.Cookies() {
			req.AddCookie(ck)
		}
		res, err := c.Do(req)
		if err != nil || res.StatusCode != http.StatusFound {
			t.Fatalf("callback = %v %v", err, res.StatusCode)
		}
		var sess *http.Cookie
		for _, ck := range res.Cookies() {
			if ck.Name == e.a.SessionCookieName() {
				sess = ck
			}
		}
		if sess == nil {
			t.Fatalf("no session cookie in %v", res.Header["Set-Cookie"])
		}
		if !sess.HttpOnly || sess.SameSite != http.SameSiteLaxMode || sess.Domain != "" || sess.Path != "/" || sess.Secure != secure {
			t.Fatalf("secure=%v cookie = %+v", secure, sess)
		}
		for _, raw := range res.Header["Set-Cookie"] {
			if strings.Contains(strings.ToLower(raw), "domain=") {
				t.Fatalf("cookie sets Domain: %s", raw)
			}
		}
		if secure && !strings.HasPrefix(sess.Name, "__Host-") {
			t.Fatalf("secure cookie should use the __Host- prefix, got %s", sess.Name)
		}
		if u, err := e.a.UserFromRequestCookie(ctx, sess.Value); err != nil || !u.IsAdmin {
			t.Fatalf("UserFromRequestCookie: %v", err)
		}
	}
}

func TestCallbackRejectsBadState(t *testing.T) {
	e := setup(t, false)
	c := noRedirect(newClient())
	resp, _ := c.Get(e.srv.URL + "/auth/github/login")
	pr, _ := c.Get(resp.Header.Get("Location"))
	cb, _ := url.Parse(pr.Header.Get("Location"))

	q := cb.Query()
	q.Set("state", "forged")
	cb.RawQuery = q.Encode()
	if res, _ := c.Get(cb.String()); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("forged state = %d", res.StatusCode)
	}
	// No state cookie at all (e.g. login CSRF from another browser).
	if res, _ := http.Get(cb.String()); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing cookie = %d", res.StatusCode)
	}
	if _, err := e.a.UserFromRequestCookie(ctx, "garbage"); !errors.Is(err, core.ErrUnauthenticated) {
		t.Fatal(err)
	}
}

func TestNextIsLocalOnly(t *testing.T) {
	e := setup(t, false)
	for _, next := range []string{"https://evil.example/", "//evil.example/x", "/\\evil.example", "javascript:alert(1)"} {
		e.fake.Login = "octo"
		c := newClient()
		resp, err := c.Get(e.srv.URL + "/auth/github/login?next=" + url.QueryEscape(next))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Request.URL.Host != strings.TrimPrefix(e.srv.URL, "http://") || resp.Request.URL.Path != "/" {
			t.Fatalf("next=%q landed on %s", next, resp.Request.URL)
		}
	}
}

func TestCSRFAndGuards(t *testing.T) {
	e := setup(t, false)
	admin := e.signIn(t, "octo")
	_, _, csrf := whoami(t, e, admin)

	post := func(c *http.Client, path string, header, form string) int {
		body := url.Values{}
		if form != "" {
			body.Set(auth.CSRFField, form)
		}
		req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if header != "" {
			req.Header.Set(auth.CSRFHeader, header)
		}
		resp, err := noRedirect(c).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	if got := post(admin, "/write", "", ""); got != http.StatusForbidden {
		t.Fatalf("no token = %d", got)
	}
	if got := post(admin, "/write", "wrong", ""); got != http.StatusForbidden {
		t.Fatalf("wrong token = %d", got)
	}
	if got := post(admin, "/write", csrf, ""); got != 200 {
		t.Fatalf("header token = %d", got)
	}
	if got := post(admin, "/write", "", csrf); got != 200 {
		t.Fatalf("form token = %d", got)
	}

	anon := newClient()
	if got := post(anon, "/write", "", ""); got != http.StatusUnauthorized {
		t.Fatalf("anon write = %d", got)
	}
	resp, _ := noRedirect(anon).Get(e.srv.URL + "/dash")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login?next=%2Fdash" {
		t.Fatalf("anon html = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if r, _ := admin.Get(e.srv.URL + "/admin"); r.StatusCode != 200 {
		t.Fatalf("admin = %d", r.StatusCode)
	}
	user := e.signIn(t, "hubot")
	if r, _ := user.Get(e.srv.URL + "/admin"); r.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin = %d", r.StatusCode)
	}

	// Logout needs the token, then kills the session server-side.
	if got := post(admin, "/auth/logout", "", ""); got != http.StatusForbidden {
		t.Fatalf("logout without csrf = %d", got)
	}
	if got := post(admin, "/auth/logout", "", csrf); got != http.StatusSeeOther {
		t.Fatalf("logout = %d", got)
	}
	if r, _ := admin.Get(e.srv.URL + "/whoami"); r.StatusCode != http.StatusUnauthorized && r.Request.URL.Path != "/login" {
		t.Fatalf("after logout whoami = %d %s", r.StatusCode, r.Request.URL)
	}
}

func TestConnectionRefreshesExpiredTokens(t *testing.T) {
	e := setup(t, false)
	e.fake.RefreshToken, e.fake.ExpiresIn = "refresh-1", 3600
	c := e.signIn(t, "octo")
	id, _, _ := whoami(t, e, c)

	conn, _ := e.st.Connection(ctx, id, e.prov.ID)
	if conn.RefreshToken != "refresh-1" || conn.ExpiresAt.Before(time.Now().Add(50*time.Minute)) {
		t.Fatalf("stored expiry %v", conn.ExpiresAt)
	}
	// Fresh token: returned as is.
	got, err := e.a.Connection(ctx, id, e.prov.ID)
	if err != nil || got.AccessToken != conn.AccessToken {
		t.Fatalf("fresh: %v", err)
	}
	// Expired: refreshed through the token endpoint and saved.
	conn.ExpiresAt = time.Now().Add(-time.Minute)
	e.st.SaveConnection(ctx, conn)
	got, err = e.a.Connection(ctx, id, e.prov.ID)
	if err != nil || got.AccessToken == conn.AccessToken || got.AccessToken != e.fake.CurrentToken() || !got.ExpiresAt.After(time.Now()) {
		t.Fatalf("refresh: err=%v", err)
	}
	saved, _ := e.st.Connection(ctx, id, e.prov.ID)
	if saved.AccessToken != got.AccessToken {
		t.Fatal("refreshed token not saved")
	}
}
