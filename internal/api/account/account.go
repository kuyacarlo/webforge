// Package account serves the signed-in user's JSON API: profile, repo list
// from their Git connection, settings and write-only secrets.
package account

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"webforge/internal/auth"
	"webforge/internal/core"
)

// Store is the slice of core.Store this package reads and writes.
type Store interface {
	Providers(ctx context.Context) ([]core.GitProvider, error)
	ProviderByID(ctx context.Context, id int64) (core.GitProvider, error)
	Connections(ctx context.Context, userID int64) ([]core.GitConnection, error)
	Settings(ctx context.Context, userID int64) (core.UserSettings, error)
	SaveSettings(ctx context.Context, s core.UserSettings) error
	Secrets(ctx context.Context, userID int64) ([]core.Secret, error)
	PutSecret(ctx context.Context, s core.Secret) error
	DeleteSecret(ctx context.Context, userID, id int64) error
}

// Auth guards routes and hands out connections with fresh tokens; *auth.Auth satisfies it.
type Auth interface {
	RequireUser(http.Handler) http.Handler
	Connection(ctx context.Context, userID, providerID int64) (core.GitConnection, error)
}

// Hosts builds the GitHost for a provider (provider.New in production).
type Hosts func(core.GitProvider) (core.GitHost, error)

type Handler struct {
	st    Store
	auth  Auth
	hosts Hosts
}

func New(st Store, a Auth, hosts Hosts) *Handler { return &Handler{st: st, auth: a, hosts: hosts} }

// Routes registers every handler behind RequireUser.
func (h *Handler) Routes(mux *http.ServeMux) {
	handle := func(pattern string, fn func(http.ResponseWriter, *http.Request, core.User)) {
		mux.Handle(pattern, h.auth.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, _ := core.UserFrom(r.Context())
			fn(w, r, u)
		})))
	}
	handle("GET /api/me", h.me)
	handle("GET /api/repos", h.repos)
	handle("GET /api/settings", h.getSettings)
	handle("PUT /api/settings", h.putSettings)
	handle("GET /api/secrets", h.listSecrets)
	handle("PUT /api/secrets", h.putSecret)
	handle("DELETE /api/secrets/{id}", h.deleteSecret)
}

// ---- JSON helpers ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// internal logs the cause and returns a generic 500.
func internal(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("api", "path", r.URL.Path, "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

// decode reads a JSON body, or form fields for htmx form submits.
func decode(r *http.Request, dst any, form func(get func(string) string) error) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "application/json" {
		return json.NewDecoder(r.Body).Decode(dst)
	}
	if err := r.ParseForm(); err != nil {
		return err
	}
	return form(r.PostForm.Get)
}

// ---- /api/me ----

type connDTO struct {
	ProviderID int64  `json:"provider_id"`
	Kind       string `json:"kind"`
	BaseURL    string `json:"base_url"`
	Login      string `json:"login"`
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request, u core.User) {
	conns, err := h.st.Connections(r.Context(), u.ID)
	if err != nil {
		internal(w, r, err)
		return
	}
	providers, err := h.st.Providers(r.Context())
	if err != nil {
		internal(w, r, err)
		return
	}
	byID := map[int64]core.GitProvider{}
	for _, p := range providers {
		byID[p.ID] = p
	}
	out := make([]connDTO, 0, len(conns))
	for _, c := range conns {
		p := byID[c.ProviderID]
		out = append(out, connDTO{ProviderID: c.ProviderID, Kind: string(p.Kind), BaseURL: p.BaseURL, Login: c.ExternalLogin})
	}
	writeJSON(w, 200, map[string]any{
		"id": u.ID, "display_name": u.DisplayName, "email": u.Email, "avatar_url": u.AvatarURL,
		"is_admin": u.IsAdmin, "created_at": u.CreatedAt, "csrf_token": auth.CSRFToken(r), "connections": out,
	})
}

// ---- /api/repos ----

type repoDTO struct {
	ProviderID    int64     `json:"provider_id"`
	FullName      string    `json:"full_name"`
	DefaultBranch string    `json:"default_branch"`
	Private       bool      `json:"private"`
	CloneURL      string    `json:"clone_url"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// repos lists repos from the user's connection to ?provider= (id), or their
// first connection when omitted.
func (h *Handler) repos(w http.ResponseWriter, r *http.Request, u core.User) {
	ctx := r.Context()
	var providerID int64
	if v := r.URL.Query().Get("provider"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "provider must be a provider id")
			return
		}
		providerID = id
	} else {
		conns, err := h.st.Connections(ctx, u.ID)
		if err != nil {
			internal(w, r, err)
			return
		}
		if len(conns) == 0 {
			writeErr(w, http.StatusNotFound, "no Git provider connected")
			return
		}
		providerID = conns[0].ProviderID
	}

	conn, err := h.auth.Connection(ctx, u.ID, providerID)
	if errors.Is(err, core.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "no connection to that provider")
		return
	}
	if errors.Is(err, core.ErrUnauthenticated) {
		writeErr(w, http.StatusFailedDependency, "the Git provider rejected your token; sign in again")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	p, err := h.st.ProviderByID(ctx, providerID)
	if err != nil {
		internal(w, r, err)
		return
	}
	host, err := h.hosts(p)
	if err != nil {
		internal(w, r, err)
		return
	}
	repos, err := host.ListRepos(ctx, conn, r.URL.Query().Get("q"))
	if errors.Is(err, core.ErrUnauthenticated) || errors.Is(err, core.ErrForbidden) {
		writeErr(w, http.StatusFailedDependency, "the Git provider rejected your token; sign in again")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	out := make([]repoDTO, 0, len(repos))
	for _, rp := range repos {
		out = append(out, repoDTO{ProviderID: providerID, FullName: rp.FullName, DefaultBranch: rp.DefaultBranch,
			Private: rp.Private, CloneURL: rp.CloneURL, UpdatedAt: rp.UpdatedAt})
	}
	writeJSON(w, 200, out)
}

// ---- /api/settings ----

type settingsDTO struct {
	DotfilesRepo    string `json:"dotfiles_repo"`
	DotfilesInstall string `json:"dotfiles_install"`
	DefaultSize     string `json:"default_size"`
	IdleMinutes     int    `json:"idle_minutes"`
}

func toSettingsDTO(s core.UserSettings) settingsDTO {
	return settingsDTO{s.DotfilesRepo, s.DotfilesInstall, s.DefaultSize, s.IdleMinutes}
}

func (h *Handler) getSettings(w http.ResponseWriter, r *http.Request, u core.User) {
	s, err := h.st.Settings(r.Context(), u.ID)
	if err != nil {
		internal(w, r, err)
		return
	}
	writeJSON(w, 200, toSettingsDTO(s))
}

func (h *Handler) putSettings(w http.ResponseWriter, r *http.Request, u core.User) {
	var in settingsDTO
	err := decode(r, &in, func(get func(string) string) error {
		in = settingsDTO{DotfilesRepo: get("dotfiles_repo"), DotfilesInstall: get("dotfiles_install"), DefaultSize: get("default_size")}
		if v := get("idle_minutes"); v != "" {
			n, err := strconv.Atoi(v)
			in.IdleMinutes = n
			return err
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	// 0 means the platform default; the locked idleTimeout still caps it.
	if in.IdleMinutes < 0 || in.IdleMinutes > 24*60 || len(in.DotfilesRepo) > 512 || len(in.DotfilesInstall) > 1024 || len(in.DefaultSize) > 64 {
		writeErr(w, http.StatusBadRequest, "idle_minutes must be 0-1440 and fields must be short")
		return
	}
	s := core.UserSettings{UserID: u.ID, DotfilesRepo: in.DotfilesRepo, DotfilesInstall: in.DotfilesInstall,
		DefaultSize: in.DefaultSize, IdleMinutes: in.IdleMinutes}
	if err := h.st.SaveSettings(r.Context(), s); err != nil {
		internal(w, r, err)
		return
	}
	writeJSON(w, 200, toSettingsDTO(s))
}

// ---- /api/secrets (values are write-only) ----

type secretDTO struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	ScopeRepo *string `json:"scope_repo"`
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func (h *Handler) listSecrets(w http.ResponseWriter, r *http.Request, u core.User) {
	list, err := h.st.Secrets(r.Context(), u.ID)
	if err != nil {
		internal(w, r, err)
		return
	}
	out := make([]secretDTO, 0, len(list))
	for _, s := range list {
		out = append(out, secretDTO{ID: s.ID, Name: s.Name, ScopeRepo: s.ScopeRepo})
	}
	writeJSON(w, 200, out)
}

func (h *Handler) putSecret(w http.ResponseWriter, r *http.Request, u core.User) {
	var in struct {
		Name      string  `json:"name"`
		Value     string  `json:"value"`
		ScopeRepo *string `json:"scope_repo"`
	}
	err := decode(r, &in, func(get func(string) string) error {
		in.Name, in.Value = get("name"), get("value")
		if v := get("scope_repo"); v != "" {
			in.ScopeRepo = &v
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if in.ScopeRepo != nil && *in.ScopeRepo == "" {
		in.ScopeRepo = nil
	}
	if !envName.MatchString(in.Name) || in.Value == "" || len(in.Value) > 64<<10 {
		writeErr(w, http.StatusBadRequest, "name must be an environment variable name and value must be 1 byte to 64 KiB")
		return
	}
	if err := h.st.PutSecret(r.Context(), core.Secret{UserID: u.ID, Name: in.Name, Value: in.Value, ScopeRepo: in.ScopeRepo}); err != nil {
		internal(w, r, err)
		return
	}
	h.listSecrets(w, r, u)
}

func (h *Handler) deleteSecret(w http.ResponseWriter, r *http.Request, u core.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	err = h.st.DeleteSecret(r.Context(), u.ID, id)
	if errors.Is(err, core.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "secret not found")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
