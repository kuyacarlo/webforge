// Package proxy is the single HTTP entry point behind Caddy. It dispatches by
// Host: the dashboard host goes to the dashboard handler, <ws>.ws.<domain> to
// the workspace IDE and <port>-<ws>.ws.<domain> to a forwarded port. Every
// workspace request passes an access check here, never in the container.
package proxy

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"webforge/internal/core"
)

// IDEPort is where openvscode-server listens inside every workspace. It is
// reachable only through <ws>.ws.<domain>, never as a forwarded port.
const IDEPort = 3100

const (
	// DefaultCookieTTL bounds how long a ws host cookie lives before the
	// browser must pass through the dashboard again.
	DefaultCookieTTL = 8 * time.Hour
	ticketTTL        = 60 * time.Second
	orgCacheTTL      = 60 * time.Second
	authorizePath    = "/proxy/authorize"
	callbackPath     = "/__webforge/callback"
)

// Narrow views of the store, engine, auth and policy. core.Store satisfies
// WorkspaceFinder, UserFinder and PortLister; core.Engine satisfies
// AddrResolver; core.Sessions satisfies SessionResolver.
type (
	WorkspaceFinder interface {
		WorkspaceByName(ctx context.Context, name string) (core.Workspace, error)
	}
	UserFinder interface {
		UserByID(ctx context.Context, id int64) (core.User, error)
	}
	PortLister interface {
		Ports(ctx context.Context, workspaceID int64) ([]core.Port, error)
	}
	AddrResolver interface {
		Addr(ctx context.Context, containerID string, port int) (string, error)
	}
	SessionResolver interface {
		UserFromRequestCookie(ctx context.Context, cookieValue string) (core.User, error)
	}
	// OrgChecker answers "is this user in the org that owns the workspace's repo".
	OrgChecker interface {
		IsOrgMember(ctx context.Context, user core.User, ws core.Workspace) (bool, error)
	}
	// Policy returns the admin's port visibility ceiling (locked.portVisibility.max).
	Policy interface {
		MaxPortVisibility(ctx context.Context) core.Visibility
	}
)

// PolicyFunc adapts a function to Policy.
type PolicyFunc func(ctx context.Context) core.Visibility

func (f PolicyFunc) MaxPortVisibility(ctx context.Context) core.Visibility { return f(ctx) }

// Options configures the Handler. Orgs, Policy and the tuning fields are optional.
type Options struct {
	Domain        string // apex, e.g. example.com
	DashboardHost string // default webforge.<Domain>
	DashboardPath string // dashboard prefix on the public site host; default /app
	Secure        bool   // https URLs and Secure, __Host- cookies (false only for local HTTP dev)
	Key           []byte // WEBFORGE_SECRET_KEY bytes; signs tickets and cookies, derives IDE tokens

	Dashboard     http.Handler // the dashboard mux
	SessionCookie string       // name of the dashboard session cookie
	LoginPath     string       // dashboard sign-in page, default /login (gets ?next=)

	Workspaces WorkspaceFinder
	Users      UserFinder
	Ports      PortLister
	Addrs      AddrResolver
	Sessions   SessionResolver
	Orgs       OrgChecker // nil: org ports behave as private
	Policy     Policy     // nil: ceiling is org

	IDEToken  func(core.Workspace) string // default IDEToken(Key, ws.ID)
	ErrorPage func(w http.ResponseWriter, r *http.Request, status int, title, detail string)
	CookieTTL time.Duration
	Transport http.RoundTripper
	Logger    *slog.Logger
	Now       func() time.Time
}

// Handler is the Host-dispatching entry point.
type Handler struct {
	o        Options
	dashHost string
	wsSuffix string
	signer   signer
	nonces   nonceStore
	orgMu    sync.Mutex
	orgCache map[[2]int64]orgEntry
}

type orgEntry struct {
	ok  bool
	exp time.Time
}

// New validates options and fills defaults.
func New(o Options) (*Handler, error) {
	var missing []string
	for name, set := range map[string]bool{
		"Domain": o.Domain != "", "Key": len(o.Key) >= 16, "Dashboard": o.Dashboard != nil,
		"SessionCookie": o.SessionCookie != "", "Workspaces": o.Workspaces != nil, "Users": o.Users != nil,
		"Ports": o.Ports != nil, "Addrs": o.Addrs != nil, "Sessions": o.Sessions != nil,
	} {
		if !set {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, errors.New("proxy: missing options: " + strings.Join(missing, ", "))
	}
	o.Domain = normHost(o.Domain)
	if o.DashboardHost == "" {
		o.DashboardHost = "webforge." + o.Domain
	}
	if o.DashboardPath == "" {
		o.DashboardPath = "/app"
	}
	if !strings.HasPrefix(o.DashboardPath, "/") || strings.HasSuffix(o.DashboardPath, "/") || strings.Contains(o.DashboardPath, "..") {
		return nil, errors.New("proxy: DashboardPath must be a clean path prefix such as /app")
	}
	if o.LoginPath == "" {
		o.LoginPath = o.DashboardPath + "/login"
	}
	if o.CookieTTL == 0 {
		o.CookieTTL = DefaultCookieTTL
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.IDEToken == nil {
		key := o.Key
		o.IDEToken = func(ws core.Workspace) string { return IDEToken(key, ws.ID) }
	}
	return &Handler{
		o:        o,
		dashHost: normHost(o.DashboardHost),
		wsSuffix: ".ws." + o.Domain,
		signer:   newSigner(o.Key),
		nonces:   nonceStore{used: map[string]time.Time{}},
		orgCache: map[[2]int64]orgEntry{},
	}, nil
}

// ServeHTTP dispatches by Host.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind, t := h.parseHost(r.Host)
	switch kind {
	case hostDashboard:
		if r.URL.Path == h.o.DashboardPath {
			http.Redirect(w, r, h.o.DashboardPath+"/", http.StatusPermanentRedirect)
			return
		}
		if !strings.HasPrefix(r.URL.Path, h.o.DashboardPath+"/") {
			http.NotFound(w, r)
			return
		}
		app := r.Clone(r.Context())
		app.URL.Path = strings.TrimPrefix(r.URL.Path, h.o.DashboardPath)
		if app.URL.Path == authorizePath {
			h.authorize(w, app)
			return
		}
		h.o.Dashboard.ServeHTTP(dashboardResponseWriter{ResponseWriter: w, prefix: h.o.DashboardPath}, app)
	case hostWorkspace:
		h.serveWorkspace(w, r, t)
	default:
		h.page(w, r, http.StatusNotFound, "Unknown host", "Nothing is served at "+r.Host+".")
	}
}

// serveWorkspace runs the access check, then forwards to the container.
func (h *Handler) serveWorkspace(w http.ResponseWriter, r *http.Request, t target) {
	host := normHost(r.Host)
	if r.URL.Path == callbackPath {
		h.callback(w, r, host)
		return
	}
	ctx := r.Context()
	ws, ok := h.lookup(w, r, t.Workspace)
	if !ok {
		return
	}

	vis := h.visibility(ctx, ws, t)
	if vis != core.VisPublic {
		uid, ok := h.cookieUser(r, host)
		if !ok {
			if wantsHTML(r) {
				h.redirectToAuthorize(w, r, host)
				return
			}
			h.page(w, r, http.StatusForbidden, "Sign-in required", "This address is private.")
			return
		}
		if !h.allowedID(ctx, uid, ws, vis) {
			h.page(w, r, http.StatusForbidden, "No access", "Your account cannot open this address.")
			return
		}
	}

	if ws.State != core.StateRunning {
		h.page(w, r, http.StatusServiceUnavailable, "Workspace is "+string(ws.State), "Start it from the dashboard, then reload.")
		return
	}
	port := t.Port
	if port == 0 {
		port = IDEPort
	}
	addr, err := h.o.Addrs.Addr(ctx, ws.ContainerID, port)
	if err != nil {
		h.o.Logger.Warn("proxy: resolve container address", "workspace", ws.Name, "port", port, "err", err)
		h.page(w, r, http.StatusBadGateway, "Not reachable", "Nothing answered on this port.")
		return
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, strconv.Itoa(port)) // engine returned a bare IP
	}
	h.forward(w, r, ws, t, addr)
}

// lookup finds a live workspace or writes a 404/502 page.
func (h *Handler) lookup(w http.ResponseWriter, r *http.Request, name string) (core.Workspace, bool) {
	ws, err := h.o.Workspaces.WorkspaceByName(r.Context(), name)
	if errors.Is(err, core.ErrNotFound) || (err == nil && (ws.State == core.StateDeleting || ws.State == core.StateDeleted)) {
		h.page(w, r, http.StatusNotFound, "Workspace not found", "No workspace is named "+name+".")
		return ws, false
	}
	if err != nil {
		h.o.Logger.Error("proxy: workspace lookup", "name", name, "err", err)
		h.page(w, r, http.StatusBadGateway, "Something went wrong", "Try again in a moment.")
		return ws, false
	}
	return ws, true
}

// Host parsing.

type hostKind int

const (
	hostUnknown hostKind = iota
	hostDashboard
	hostWorkspace
)

// target is what a ws host names: a workspace and a port (0 = IDE).
type target struct {
	Workspace string
	Port      int
}

var (
	dnsLabel   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	portPrefix = regexp.MustCompile(`^[0-9]+-`)
	portLabel  = regexp.MustCompile(`^([1-9][0-9]{0,4})-([a-z0-9][a-z0-9-]*)$`)
)

func (h *Handler) parseHost(raw string) (hostKind, target) {
	host := normHost(raw)
	if host == h.dashHost {
		return hostDashboard, target{}
	}
	label, ok := strings.CutSuffix(host, h.wsSuffix)
	if !ok || !dnsLabel.MatchString(label) {
		return hostUnknown, target{}
	}
	if !portPrefix.MatchString(label) {
		return hostWorkspace, target{Workspace: label}
	}
	m := portLabel.FindStringSubmatch(label)
	if m == nil {
		return hostUnknown, target{}
	}
	port, _ := strconv.Atoi(m[1])
	if port > 65535 || port == IDEPort {
		return hostUnknown, target{}
	}
	return hostWorkspace, target{Workspace: m[2], Port: port}
}

// normHost lowercases and drops the port and a trailing dot.
func normHost(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// portSuffix keeps a non-default listener port (local dev) on redirects.
func portSuffix(h string) string {
	if _, port, err := net.SplitHostPort(h); err == nil && port != "" {
		return ":" + port
	}
	return ""
}

func (h *Handler) scheme() string {
	if h.o.Secure {
		return "https"
	}
	return "http"
}

// wantsHTML tells a browser navigation apart from API and WebSocket clients.
func wantsHTML(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		r.Header.Get("Upgrade") == "" &&
		strings.Contains(r.Header.Get("Accept"), "text/html")
}
