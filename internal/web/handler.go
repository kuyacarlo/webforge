// Package web serves the WebForge dashboard: Go html/template pages, htmx
// partials and the build SSE stream, styled with the embedded Tailwind build.
package web

//go:generate pnpm --dir ../../web install --frozen-lockfile
//go:generate pnpm --dir ../../web run build

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"webforge/internal/core"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Handler holds parsed templates and dependencies.
type Handler struct {
	d     Deps
	pages map[string]*template.Template
	log   *slog.Logger
}

// New parses every page template against the shared layout. It panics on a
// template error, which is a build-time bug.
func New(d Deps) *Handler {
	if d.CurrentUser == nil {
		d.CurrentUser = func(r *http.Request) (core.User, bool) { return core.UserFrom(r.Context()) }
	}
	if d.LoginURL == nil {
		d.LoginURL = func(p core.GitProvider) string { return fmt.Sprintf("/auth/%d/login", p.ID) }
	}
	if d.IDEURL == nil {
		d.IDEURL = func(core.Workspace) string { return "about:blank" }
	}
	if d.PortURL == nil {
		d.PortURL = func(core.Workspace, core.Port) string { return "" }
	}
	h := &Handler{d: d, pages: map[string]*template.Template{}, log: d.Logger}
	if h.log == nil {
		h.log = slog.Default()
	}
	base := template.Must(template.New("layout").Funcs(funcs).ParseFS(templateFS, "templates/layout.html"))
	names, _ := fs.Glob(templateFS, "templates/*.html")
	for _, n := range names {
		name := strings.TrimSuffix(strings.TrimPrefix(n, "templates/"), ".html")
		if name == "layout" {
			continue
		}
		h.pages[name] = template.Must(template.Must(base.Clone()).ParseFS(templateFS, n))
	}
	return h
}

// Routes registers every UI route on mux.
func (h *Handler) Routes(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheStatic(http.FileServerFS(static))))

	pub := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, h.recover(fn)) }
	auth := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, h.recover(h.requireUser(fn))) }
	write := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, h.recover(h.requireUser(h.csrf(fn)))) }
	admin := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, h.recover(h.requireUser(h.requireAdmin(fn))))
	}
	adminWrite := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, h.recover(h.requireUser(h.requireAdmin(h.csrf(fn)))))
	}

	pub("GET /login", h.login)
	pub("GET /signup", h.login)
	pub("GET /signed-out", h.signedOut)
	pub("/", h.notFound)

	auth("GET /{$}", h.dashboard)
	auth("GET /welcome", h.welcome)
	write("POST /welcome/clone", h.cloneURL)
	auth("GET /new", h.newWorkspace)
	auth("GET /new/resolve", h.newResolve)
	auth("GET /new/repos", h.newRepos)
	write("POST /new", h.createWorkspace)

	auth("GET /w/{id}", h.workspace)
	auth("GET /w/{id}/build", h.building)
	auth("GET /w/{id}/ide", h.ide)
	auth("GET /w/{id}/idle", h.idle)
	write("POST /w/{id}/keep-alive", h.keepAlive)
	write("POST /w/{id}/{action}", h.workspaceAction)
	write("POST /w/{id}/ports/{port}", h.portVisibility)

	auth("GET /settings", h.settings)
	write("POST /settings/dotfiles", h.saveDotfiles)
	write("POST /settings/defaults", h.saveDefaults)
	write("POST /settings/secrets", h.addSecret)
	write("POST /settings/secrets/{sid}", h.replaceSecret)
	write("POST /settings/secrets/{sid}/delete", h.deleteSecret)

	admin("GET /admin", h.admin)
	adminWrite("POST /admin/config", h.saveAdminConfig)
	adminWrite("POST /admin/config/validate", h.validateAdminConfig)
	adminWrite("POST /admin/policies/{key}", h.togglePolicy)
	adminWrite("POST /admin/providers", h.addProvider)
	adminWrite("POST /admin/users/{uid}/{action}", h.userAction)
	adminWrite("POST /admin/workspaces/{id}/stop", h.forceStop)
}

func cacheStatic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=300")
		next.ServeHTTP(w, r)
	})
}

// --- middleware ---

type ctxUser struct{}

func (h *Handler) requireUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := h.d.CurrentUser(r); !ok {
			if isHX(r) {
				w.Header().Set("HX-Redirect", "/login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

// requireAdmin answers 404 to non-admins so the page does not advertise itself.
func (h *Handler) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if u, _ := h.d.CurrentUser(r); !u.IsAdmin {
			h.notFound(w, r)
			return
		}
		next(w, r)
	}
}

// CSRFField is the hidden form field the auth lane checks (header: X-CSRF-Token).
const CSRFField = "csrf_token"

// csrf rejects writes whose token (form field or header) does not match the session's.
func (h *Handler) csrf(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		want := ""
		if h.d.CSRFToken != nil {
			want = h.d.CSRFToken(r)
		}
		got := r.Header.Get("X-CSRF-Token")
		if got == "" {
			got = r.PostFormValue(CSRFField)
		}
		if want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// recover turns a panic into the 500 page with an error ID.
func (h *Handler) recover(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				h.serverError(w, r, fmt.Errorf("panic: %v", v))
			}
		}()
		next(w, r)
	})
}

// --- page data and rendering ---

// page is the data every template receives; D holds the screen's own data.
type page struct {
	Title        string
	Nav          string
	User         core.User
	Login        string
	ProviderHost string
	CSRF         string
	Flash        string
	SiteURL      string
	SupportEmail string
	D            any
}

func (h *Handler) page(w http.ResponseWriter, r *http.Request, title, nav string, d any) page {
	p := page{Title: title, Nav: nav, D: d, SiteURL: h.d.SiteURL, SupportEmail: h.d.SupportEmail}
	if h.d.CSRFToken != nil {
		p.CSRF = h.d.CSRFToken(r)
	}
	if u, ok := h.d.CurrentUser(r); ok {
		p.User, p.Login = u, u.DisplayName
		if conns, err := h.d.Store.Connections(r.Context(), u.ID); err == nil && len(conns) > 0 {
			p.Login = conns[0].ExternalLogin
			if prov, err := h.d.Store.ProviderByID(r.Context(), conns[0].ProviderID); err == nil {
				p.ProviderHost = hostOf(prov.BaseURL)
			}
		}
	}
	if !isHX(r) {
		p.Flash = takeFlash(w, r)
	}
	return p
}

// render executes a page (or one of its named blocks) into a buffer first so
// a template error becomes a clean 500 instead of half a page.
func (h *Handler) render(w http.ResponseWriter, r *http.Request, status int, name, block string, p page) {
	t, ok := h.pages[name]
	if !ok {
		h.serverError(w, r, fmt.Errorf("no template %q", name))
		return
	}
	if block == "" {
		block = "base"
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, block, p); err != nil {
		h.serverError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

// toast answers an htmx write with an out-of-band toast (plus any extra HTML).
func (h *Handler) toast(w http.ResponseWriter, msg string, extra ...string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	for _, e := range extra {
		fmt.Fprint(w, e)
	}
	fmt.Fprintf(w, `<div id="toast" hx-swap-oob="true">%s</div>`, toastHTML(msg))
}

func toastHTML(msg string) string {
	if msg == "" {
		return ""
	}
	return `<p role="status" class="toast">` + template.HTMLEscapeString(msg) +
		` <button type="button" class="min-h-11 border-0 bg-transparent text-link font-[inherit] cursor-pointer" data-dismiss>Dismiss</button></p>`
}

// done finishes a write: htmx gets a toast, plain forms get a redirect with a flash.
func (h *Handler) done(w http.ResponseWriter, r *http.Request, to, msg string) {
	if isHX(r) {
		if to != "" {
			setFlash(w, msg)
			w.Header().Set("HX-Redirect", to)
			return
		}
		h.toast(w, msg)
		return
	}
	setFlash(w, msg)
	if to == "" {
		to = r.Referer()
		if to == "" {
			to = "/"
		}
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// fail maps domain errors to pages: missing/forbidden is a 404, anything else a 500.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, core.ErrNotFound), errors.Is(err, core.ErrForbidden):
		h.notFound(w, r)
	case isHX(r) && (errors.Is(err, core.ErrIllegalTransition) || errors.Is(err, core.ErrQuota)):
		h.toast(w, userMessage(err))
	case errors.Is(err, core.ErrIllegalTransition), errors.Is(err, core.ErrQuota):
		h.done(w, r, "", userMessage(err))
	default:
		h.serverError(w, r, err)
	}
}

func userMessage(err error) string {
	switch {
	case errors.Is(err, core.ErrQuota):
		return "You've reached your workspace limit. Stop or delete one first."
	case errors.Is(err, core.ErrIllegalTransition):
		return "That action isn't possible in the workspace's current state."
	}
	return "Something went wrong."
}

func (h *Handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, http.StatusNotFound, "notfound", "", h.page(w, r, "Page not found", "", nil))
}

// serverError logs the real error under a random ID and shows only the ID.
func (h *Handler) serverError(w http.ResponseWriter, r *http.Request, err error) {
	var b [5]byte
	rand.Read(b[:])
	id := "req_" + hex.EncodeToString(b[:])
	h.log.Error("request failed", "error_id", id, "method", r.Method, "path", r.URL.Path, "err", err)
	if isHX(r) {
		h.toast(w, "Something broke on our side. Error ID "+id+".")
		return
	}
	p := page{Title: "Something went wrong", SiteURL: h.d.SiteURL, SupportEmail: h.d.SupportEmail, D: id}
	var buf bytes.Buffer
	if t := h.pages["error"]; t != nil && t.ExecuteTemplate(&buf, "base", p) == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		buf.WriteTo(w)
		return
	}
	http.Error(w, "Internal error. Error ID "+id, http.StatusInternalServerError)
}

// --- small helpers ---

func isHX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

const flashCookie = "wf_flash"

func setFlash(w http.ResponseWriter, msg string) {
	if msg == "" {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: flashCookie, Value: url.QueryEscape(msg), Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 60})
}

func takeFlash(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(flashCookie)
	if err != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{Name: flashCookie, Path: "/", MaxAge: -1})
	msg, _ := url.QueryUnescape(c.Value)
	return msg
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}
