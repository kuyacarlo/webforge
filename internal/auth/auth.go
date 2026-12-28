// Package auth signs users in with OAuth2 (state + PKCE) against the
// configured Git providers, keeps a server-side session behind a host-only
// cookie on the dashboard host, and guards writes with a per-session CSRF token.
// It implements core.Sessions.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"webforge/internal/core"
	"webforge/internal/provider"
	"webforge/internal/secretbox"
	"webforge/internal/store"
)

const (
	CSRFHeader = "X-CSRF-Token" // htmx: hx-headers='{"X-CSRF-Token": "..."}'
	CSRFField  = "csrf_token"   // hidden form field
	stateTTL   = 10 * time.Minute
)

// Store is what auth needs from persistence; *store.Store satisfies it.
type Store interface {
	Providers(ctx context.Context) ([]core.GitProvider, error)
	ProviderByID(ctx context.Context, id int64) (core.GitProvider, error)
	UpsertUserFromProvider(ctx context.Context, providerID int64, login, displayName, email, avatar string) (core.User, error)
	SaveConnection(ctx context.Context, c core.GitConnection) error
	Connection(ctx context.Context, userID, providerID int64) (core.GitConnection, error)
	CreateSession(ctx context.Context, s store.Session) error
	SessionByHash(ctx context.Context, hash []byte) (store.Session, core.User, error)
	DeleteSession(ctx context.Context, hash []byte) error
}

type Config struct {
	Store         Store
	Box           *secretbox.Box // seals the short-lived OAuth state cookie
	BaseURL       string         // dashboard URL, e.g. https://webforge.example.com/app
	SecureCookies bool           // false only for plain-http local dev
	SessionTTL    time.Duration  // default 30 days
	LoginPath     string         // where RequireUser sends browsers; default /login
	LogoutPath    string         // where logout lands; default /login
	HTTPClient    *http.Client   // token exchange and provider APIs; default 20 s timeout
	// Hosts builds a provider client; default provider.New.
	Hosts func(core.GitProvider, *http.Client) (provider.Host, error)
}

type Auth struct {
	cfg        Config
	callback   string
	basePath   string
	sessCookie string
	authCookie string
}

var _ core.Sessions = (*Auth)(nil)

func New(cfg Config) (*Auth, error) {
	if cfg.Store == nil || cfg.Box == nil {
		return nil, errors.New("auth: Store and Box are required")
	}
	u, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("auth: BaseURL must be the dashboard URL, e.g. https://webforge.example.com/app")
	}
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 30 * 24 * time.Hour
	}
	if cfg.LoginPath == "" {
		cfg.LoginPath = "/login"
	}
	if cfg.LogoutPath == "" {
		cfg.LogoutPath = "/login"
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	if cfg.Hosts == nil {
		cfg.Hosts = provider.New
	}
	// __Host- makes the browser refuse any Domain attribute: host-only by construction.
	prefix := ""
	if cfg.SecureCookies {
		prefix = "__Host-"
	}
	return &Auth{cfg: cfg, callback: u.String() + "/auth/callback", basePath: strings.TrimRight(u.Path, "/"),
		sessCookie: prefix + "wf_session", authCookie: prefix + "wf_oauth"}, nil
}

// SessionCookieName is the dashboard session cookie's name.
func (a *Auth) SessionCookieName() string { return a.sessCookie }

// Routes registers the sign-in, callback and sign-out handlers.
func (a *Auth) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/{provider}/login", a.login)
	mux.HandleFunc("GET /auth/callback", a.oauthCallback)
	mux.HandleFunc("POST /auth/logout", a.logout)
}

// cookie builds a host-only cookie: no Domain, Path=/, HttpOnly, SameSite=Lax.
func (a *Auth) cookie(name, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode}
}

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(v string) []byte {
	h := sha256.Sum256([]byte(v))
	return h[:]
}

// ---- OAuth login ----

// oauthState rides in a sealed cookie between /login and /callback.
type oauthState struct {
	State      string    `json:"s"`
	Verifier   string    `json:"v"`
	ProviderID int64     `json:"p"`
	Next       string    `json:"n"`
	Expires    time.Time `json:"e"`
}

// findProvider resolves {provider} as a numeric id or a kind (first match).
func (a *Auth) findProvider(ctx context.Context, key string) (core.GitProvider, error) {
	if id, err := strconv.ParseInt(key, 10, 64); err == nil {
		return a.cfg.Store.ProviderByID(ctx, id)
	}
	list, err := a.cfg.Store.Providers(ctx)
	if err != nil {
		return core.GitProvider{}, err
	}
	for _, p := range list {
		if string(p.Kind) == key {
			return p, nil
		}
	}
	return core.GitProvider{}, core.ErrNotFound
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	p, err := a.findProvider(r.Context(), r.PathValue("provider"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	host, err := a.cfg.Hosts(p, a.cfg.HTTPClient)
	if err != nil {
		a.fail(w, "provider misconfigured", err)
		return
	}
	st := oauthState{State: randomToken(), Verifier: oauth2.GenerateVerifier(), ProviderID: p.ID,
		Next: a.localPath(safeNext(r.URL.Query().Get("next"))), Expires: time.Now().Add(stateTTL)}
	raw, _ := json.Marshal(st)
	sealed, err := a.cfg.Box.Seal(raw)
	if err != nil {
		a.fail(w, "sign-in failed", err)
		return
	}
	http.SetCookie(w, a.cookie(a.authCookie, base64.RawURLEncoding.EncodeToString(sealed), int(stateTTL.Seconds())))
	http.Redirect(w, r, host.OAuth2(a.callback).AuthCodeURL(st.State, oauth2.S256ChallengeOption(st.Verifier)), http.StatusFound)
}

// safeNext only allows local absolute paths, never another origin.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	if u, err := url.Parse(next); err != nil || u.Host != "" || u.Scheme != "" {
		return "/"
	}
	return next
}

func (a *Auth) localPath(path string) string {
	if a.basePath == "" || path == a.basePath || strings.HasPrefix(path, a.basePath+"/") {
		return path
	}
	if path == "/" {
		return a.basePath + "/"
	}
	return a.basePath + path
}

func (a *Auth) readState(r *http.Request) (oauthState, error) {
	var st oauthState
	c, err := r.Cookie(a.authCookie)
	if err != nil {
		return st, errors.New("missing state cookie")
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return st, errors.New("bad state cookie")
	}
	plain, err := a.cfg.Box.Open(raw)
	if err != nil || json.Unmarshal(plain, &st) != nil {
		return st, errors.New("bad state cookie")
	}
	if time.Now().After(st.Expires) {
		return st, errors.New("state expired")
	}
	if subtle.ConstantTimeCompare([]byte(st.State), []byte(r.URL.Query().Get("state"))) != 1 {
		return st, errors.New("state mismatch")
	}
	return st, nil
}

// oauthCallback exchanges the code (with the PKCE verifier), upserts the user
// and their connection, then starts a fresh session.
func (a *Auth) oauthCallback(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, a.cookie(a.authCookie, "", -1))
	st, err := a.readState(r)
	if err != nil {
		a.fail(w, "sign-in failed: invalid state, please try again", err)
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		http.Redirect(w, r, a.cfg.LoginPath+"?error="+url.QueryEscape(e), http.StatusFound)
		return
	}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, a.cfg.HTTPClient)
	p, err := a.cfg.Store.ProviderByID(ctx, st.ProviderID)
	if err != nil {
		a.fail(w, "sign-in failed", err)
		return
	}
	host, err := a.cfg.Hosts(p, a.cfg.HTTPClient)
	if err != nil {
		a.fail(w, "sign-in failed", err)
		return
	}
	tok, err := host.OAuth2(a.callback).Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		a.fail(w, "sign-in failed: the provider rejected the code", err)
		return
	}
	prof, err := host.Profile(ctx, tok.AccessToken)
	if err != nil || prof.Login == "" {
		a.fail(w, "sign-in failed: could not read your profile", err)
		return
	}
	u, err := a.cfg.Store.UpsertUserFromProvider(ctx, p.ID, prof.Login, prof.Name, prof.Email, prof.AvatarURL)
	if err != nil {
		a.fail(w, "sign-in failed", err)
		return
	}
	conn := core.GitConnection{UserID: u.ID, ProviderID: p.ID, ExternalLogin: prof.Login,
		AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, Scopes: scopes(tok), ExpiresAt: tok.Expiry}
	if err := a.cfg.Store.SaveConnection(ctx, conn); err != nil {
		a.fail(w, "sign-in failed", err)
		return
	}
	// Drop any previous session so a planted cookie cannot survive sign-in.
	if old, err := r.Cookie(a.sessCookie); err == nil {
		a.cfg.Store.DeleteSession(ctx, hashToken(old.Value))
	}
	if err := a.startSession(w, r.Context(), u.ID); err != nil {
		a.fail(w, "sign-in failed", err)
		return
	}
	http.Redirect(w, r, st.Next, http.StatusFound)
}

func scopes(tok *oauth2.Token) []string {
	s, _ := tok.Extra("scope").(string)
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

func (a *Auth) startSession(w http.ResponseWriter, ctx context.Context, userID int64) error {
	value := randomToken()
	se := store.Session{IDHash: hashToken(value), UserID: userID, CSRF: randomToken(), ExpiresAt: time.Now().Add(a.cfg.SessionTTL)}
	if err := a.cfg.Store.CreateSession(ctx, se); err != nil {
		return err
	}
	http.SetCookie(w, a.cookie(a.sessCookie, value, int(a.cfg.SessionTTL.Seconds())))
	return nil
}

// fail logs the cause (never tokens) and shows a generic message.
func (a *Auth) fail(w http.ResponseWriter, msg string, err error) {
	slog.Warn("auth: "+msg, "err", err)
	http.Error(w, msg, http.StatusBadRequest)
}

// ---- Sign out ----

// logout deletes the server-side session; CSRF is checked by Middleware.
func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(a.sessCookie); err == nil {
		a.cfg.Store.DeleteSession(r.Context(), hashToken(c.Value))
	}
	http.SetCookie(w, a.cookie(a.sessCookie, "", -1))
	if r.Header.Get("HX-Request") != "" {
		w.Header().Set("HX-Redirect", a.cfg.LogoutPath)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, a.cfg.LogoutPath, http.StatusSeeOther)
}

// ---- Sessions, middleware and guards ----

// UserFromRequestCookie implements core.Sessions.
func (a *Auth) UserFromRequestCookie(ctx context.Context, cookieValue string) (core.User, error) {
	_, u, err := a.session(ctx, cookieValue)
	return u, err
}

func (a *Auth) session(ctx context.Context, cookieValue string) (store.Session, core.User, error) {
	if cookieValue == "" {
		return store.Session{}, core.User{}, core.ErrUnauthenticated
	}
	se, u, err := a.cfg.Store.SessionByHash(ctx, hashToken(cookieValue))
	if errors.Is(err, core.ErrNotFound) {
		return se, u, core.ErrUnauthenticated
	}
	return se, u, err
}

type csrfKey struct{}

// Middleware loads the session user into the context (core.WithUser) and
// rejects unsafe requests from a session that lack its CSRF token.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(a.sessCookie)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		se, u, err := a.session(r.Context(), c.Value)
		if err != nil {
			if !errors.Is(err, core.ErrUnauthenticated) {
				slog.Error("auth: load session", "err", err)
			}
			next.ServeHTTP(w, r)
			return
		}
		if !safeMethod(r.Method) && !validCSRF(r, se.CSRF) {
			http.Error(w, "invalid or missing CSRF token", http.StatusForbidden)
			return
		}
		ctx := core.WithUser(r.Context(), u)
		ctx = context.WithValue(ctx, csrfKey{}, se.CSRF)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions || m == http.MethodTrace
}

func validCSRF(r *http.Request, want string) bool {
	got := r.Header.Get(CSRFHeader)
	if got == "" {
		got = r.PostFormValue(CSRFField)
	}
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// CSRFToken returns the session's CSRF token for templates and htmx headers.
func CSRFToken(r *http.Request) string {
	t, _ := r.Context().Value(csrfKey{}).(string)
	return t
}

// RequireUser returns 401 JSON for API/htmx calls and redirects browsers to login.
func (a *Auth) RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := core.UserFrom(r.Context()); !ok {
			a.unauthenticated(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAdmin is RequireUser plus a 403 for non-admins.
func (a *Auth) RequireAdmin(next http.Handler) http.Handler {
	return a.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, _ := core.UserFrom(r.Context()); !u.IsAdmin {
			writeError(w, http.StatusForbidden, "admin only")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

func (a *Auth) unauthenticated(w http.ResponseWriter, r *http.Request) {
	login := a.cfg.LoginPath + "?next=" + url.QueryEscape(r.URL.RequestURI())
	switch {
	case r.Header.Get("HX-Request") != "":
		w.Header().Set("HX-Redirect", login)
		writeError(w, http.StatusUnauthorized, "sign in required")
	case strings.HasPrefix(r.URL.Path, "/api/") || !safeMethod(r.Method) ||
		strings.Contains(r.Header.Get("Accept"), "application/json"):
		writeError(w, http.StatusUnauthorized, "sign in required")
	default:
		http.Redirect(w, r, login, http.StatusFound)
	}
}

func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	fmt.Fprintf(w, "{\"error\":%q}\n", msg)
}

// ---- Fresh tokens for other packages ----

// Connection returns the user's connection to a provider, refreshing and
// saving the token first if it expires within a minute and can be refreshed.
func (a *Auth) Connection(ctx context.Context, userID, providerID int64) (core.GitConnection, error) {
	conn, err := a.cfg.Store.Connection(ctx, userID, providerID)
	if err != nil || conn.ExpiresAt.IsZero() || time.Until(conn.ExpiresAt) > time.Minute || conn.RefreshToken == "" {
		return conn, err
	}
	p, err := a.cfg.Store.ProviderByID(ctx, providerID)
	if err != nil {
		return conn, err
	}
	host, err := a.cfg.Hosts(p, a.cfg.HTTPClient)
	if err != nil {
		return conn, err
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, a.cfg.HTTPClient)
	tok, err := host.OAuth2(a.callback).TokenSource(ctx, &oauth2.Token{RefreshToken: conn.RefreshToken, Expiry: time.Unix(1, 0)}).Token()
	if err != nil {
		return conn, fmt.Errorf("auth: refresh %s token: %w", p.Kind, core.ErrUnauthenticated)
	}
	conn.AccessToken, conn.ExpiresAt = tok.AccessToken, tok.Expiry
	if tok.RefreshToken != "" {
		conn.RefreshToken = tok.RefreshToken
	}
	return conn, a.cfg.Store.SaveConnection(ctx, conn)
}
