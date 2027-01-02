package proxy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"webforge/internal/core"
)

// IDEToken derives the openvscode-server connection token for a workspace.
// The workspace lane passes the same value to the container (e.g. as
// WEBFORGE_IDE_TOKEN for --connection-token); the proxy injects it upstream
// as the vscode-tkn cookie so the browser never holds it.
func IDEToken(secretKey []byte, workspaceID int64) string {
	m := hmac.New(sha256.New, secretKey)
	m.Write([]byte("webforge/ide-token/v1/" + strconv.FormatInt(workspaceID, 10)))
	return hex.EncodeToString(m.Sum(nil))
}

// claims is the signed payload of a ticket ("t") or a ws host cookie ("c").
type claims struct {
	Kind  string `json:"k"`
	Host  string `json:"h"`
	User  int64  `json:"u"`
	Exp   int64  `json:"e"`
	Nonce string `json:"n,omitempty"`
	RD    string `json:"r,omitempty"`
}

// signer makes and checks base64url(json).base64url(hmac) tokens.
type signer struct{ key []byte }

func newSigner(secret []byte) signer {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("webforge/proxy/v1"))
	return signer{key: m.Sum(nil)}
}

func (s signer) mac(payload string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(payload))
	return m.Sum(nil)
}

func (s signer) sign(c claims) string {
	b, _ := json.Marshal(c)
	p := base64.RawURLEncoding.EncodeToString(b)
	return p + "." + base64.RawURLEncoding.EncodeToString(s.mac(p))
}

var errBadToken = errors.New("invalid or expired token")

func (s signer) verify(tok, kind, host string, now time.Time) (claims, error) {
	p, sig, ok := strings.Cut(tok, ".")
	if !ok {
		return claims{}, errBadToken
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(p)) {
		return claims{}, errBadToken
	}
	b, err := base64.RawURLEncoding.DecodeString(p)
	var c claims
	if err != nil || json.Unmarshal(b, &c) != nil {
		return claims{}, errBadToken
	}
	if c.Kind != kind || c.Host != host || now.Unix() >= c.Exp {
		return claims{}, errBadToken
	}
	return c, nil
}

// nonceStore makes tickets single use for their lifetime (one process).
type nonceStore struct {
	mu   sync.Mutex
	used map[string]time.Time
}

func (n *nonceStore) use(nonce string, exp, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, e := range n.used {
		if now.After(e) {
			delete(n.used, k)
		}
	}
	if _, seen := n.used[nonce]; seen {
		return false
	}
	n.used[nonce] = exp
	return true
}

// cookieName is host-scoped by the __Host- prefix whenever cookies are Secure.
func (h *Handler) cookieName() string {
	if h.o.Secure {
		return "__Host-webforge_ws"
	}
	return "webforge_ws"
}

// newCookie mints the ws host cookie: host-only, HttpOnly, Lax, short-lived.
func (h *Handler) newCookie(host string, uid int64) *http.Cookie {
	exp := h.o.Now().Add(h.o.CookieTTL)
	return &http.Cookie{
		Name:     h.cookieName(),
		Value:    h.signer.sign(claims{Kind: "c", Host: host, User: uid, Exp: exp.Unix()}),
		Path:     "/",
		MaxAge:   int(h.o.CookieTTL / time.Second),
		HttpOnly: true,
		Secure:   h.o.Secure,
		SameSite: http.SameSiteLaxMode,
	}
}

// cookieUser returns the user id from a valid ws cookie for this exact host.
func (h *Handler) cookieUser(r *http.Request, host string) (int64, bool) {
	ck, err := r.Cookie(h.cookieName())
	if err != nil {
		return 0, false
	}
	c, err := h.signer.verify(ck.Value, "c", host, h.o.Now())
	if err != nil {
		return 0, false
	}
	return c.User, true
}

// redirectToAuthorize sends a browser through the dashboard to get a cookie.
func (h *Handler) redirectToAuthorize(w http.ResponseWriter, r *http.Request, host string) {
	q := url.Values{"host": {host}, "rd": {r.URL.RequestURI()}}
	dest := h.scheme() + "://" + h.dashHost + portSuffix(r.Host) + h.o.DashboardPath + authorizePath + "?" + q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, dest, http.StatusFound)
}

// authorize runs on the dashboard host: check session and access, then hand
// the browser a one-time ticket for the ws host.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.page(w, r, http.StatusMethodNotAllowed, "Method not allowed", "Use GET.")
		return
	}
	wsHost := normHost(r.URL.Query().Get("host"))
	kind, t := h.parseHost(wsHost)
	if kind != hostWorkspace {
		h.page(w, r, http.StatusBadRequest, "Bad request", "That is not a workspace address.")
		return
	}

	user, ok := h.sessionUser(r)
	if !ok {
		login := h.o.LoginPath + "?" + url.Values{"next": {h.o.DashboardPath + r.URL.RequestURI()}}.Encode()
		http.Redirect(w, r, login, http.StatusFound)
		return
	}
	ws, ok := h.lookup(w, r, t.Workspace)
	if !ok {
		return
	}
	if !h.allowed(r.Context(), user, ws, h.visibility(r.Context(), ws, t)) {
		h.page(w, r, http.StatusForbidden, "No access", "Your account cannot open "+wsHost+".")
		return
	}

	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	tk := h.signer.sign(claims{
		Kind: "t", Host: wsHost, User: user.ID, Exp: h.o.Now().Add(ticketTTL).Unix(),
		Nonce: hex.EncodeToString(nonce), RD: safePath(r.URL.Query().Get("rd")),
	})
	dest := h.scheme() + "://" + wsHost + portSuffix(r.Host) + callbackPath + "?" + url.Values{"ticket": {tk}}.Encode()
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, dest, http.StatusFound)
}

// callback runs on the ws host: redeem the ticket once, set our own cookie.
func (h *Handler) callback(w http.ResponseWriter, r *http.Request, host string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	now := h.o.Now()
	c, err := h.signer.verify(r.URL.Query().Get("ticket"), "t", host, now)
	if err != nil || c.Nonce == "" || !h.nonces.use(c.Nonce, time.Unix(c.Exp, 0), now) {
		h.page(w, r, http.StatusForbidden, "Link expired", "This sign-in link expired or was already used. Open the address again.")
		return
	}
	http.SetCookie(w, h.newCookie(host, c.User))
	http.Redirect(w, r, safePath(c.RD), http.StatusFound)
}

func (h *Handler) sessionUser(r *http.Request) (u core.User, ok bool) {
	ck, err := r.Cookie(h.o.SessionCookie)
	if err != nil || ck.Value == "" {
		return u, false
	}
	u, err = h.o.Sessions.UserFromRequestCookie(r.Context(), ck.Value)
	return u, err == nil
}

// safePath keeps redirects on the same host: a rooted path, nothing else.
func safePath(rd string) string {
	if !strings.HasPrefix(rd, "/") || strings.HasPrefix(rd, "//") || strings.ContainsAny(rd, "\\\r\n") {
		return "/"
	}
	return rd
}

type dashboardResponseWriter struct {
	http.ResponseWriter
	prefix string
}

func (w dashboardResponseWriter) WriteHeader(status int) {
	for _, key := range []string{"Location", "HX-Redirect"} {
		if path := w.Header().Get(key); strings.HasPrefix(path, "/") &&
			!strings.HasPrefix(path, w.prefix+"/") && !strings.HasPrefix(path, w.prefix+"?") && path != w.prefix {
			w.Header().Set(key, w.prefix+path)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w dashboardResponseWriter) Write(p []byte) (int, error) {
	return w.ResponseWriter.Write(p)
}

func (w dashboardResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w dashboardResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
