package web

import (
	"net/http"
	"strconv"
	"strings"

	"webforge/internal/core"
)

type connRow struct {
	Provider  core.GitProvider
	Host      string
	Login     string
	Scopes    string
	Connected bool
	URL       string
}

type secretRow struct {
	core.Secret
	Scope string
}

// settings shows Git connections, dotfiles, secrets and defaults for the user.
func (h *Handler) settings(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	ctx := r.Context()
	provs, err := h.d.Store.Providers(ctx)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	var conns []connRow
	for _, p := range provs {
		row := connRow{Provider: p, Host: hostOf(p.BaseURL), URL: h.d.LoginURL(p)}
		if c, err := h.d.Store.Connection(ctx, u.ID, p.ID); err == nil {
			row.Connected, row.Login, row.Scopes = true, c.ExternalLogin, strings.Join(c.Scopes, " ")
		}
		conns = append(conns, row)
	}
	st, _ := h.d.Store.Settings(ctx, u.ID)
	secs, _ := h.d.Store.Secrets(ctx, u.ID)
	var rows []secretRow
	for _, s := range secs {
		scope := "All workspaces"
		if s.ScopeRepo != nil && *s.ScopeRepo != "" {
			scope = *s.ScopeRepo
		}
		rows = append(rows, secretRow{Secret: s, Scope: scope})
	}
	machines, _ := h.d.Lifecycle.Machines(ctx)
	var sizes []machineCard
	for _, m := range machines {
		if m.Disabled == "" {
			sizes = append(sizes, machineCard{MachineOption: m, Label: titleCase(m.Key), Spec: specOf(m), Checked: m.Key == st.DefaultSize})
		}
	}
	idleMax := 60
	if h.d.Policies != nil {
		if pol, err := h.d.Policies.Get(ctx); err == nil && pol.IdleMaxMinutes > 0 {
			idleMax = pol.IdleMaxMinutes
		}
	}
	var idle []int
	for _, m := range []int{15, 30, 60, 120} {
		if m <= idleMax {
			idle = append(idle, m)
		}
	}
	d := map[string]any{"Conns": conns, "Settings": st, "Secrets": rows, "Sizes": sizes, "Idle": idle, "IdleMax": idleMax}
	h.render(w, r, http.StatusOK, "settings", "", h.page(w, r, "Settings", "settings", d))
}

func (h *Handler) saveDotfiles(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	st, _ := h.d.Store.Settings(r.Context(), u.ID)
	st.UserID = u.ID
	st.DotfilesRepo = strings.TrimSpace(r.PostFormValue("dotfiles_repo"))
	st.DotfilesInstall = strings.TrimSpace(r.PostFormValue("dotfiles_install"))
	if err := h.d.Store.SaveSettings(r.Context(), st); err != nil {
		h.fail(w, r, err)
		return
	}
	h.done(w, r, "", "Dotfiles saved. New workspaces pick them up.")
}

// saveDefaults stores default size and idle minutes, capped at the instance max.
func (h *Handler) saveDefaults(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	ctx := r.Context()
	st, _ := h.d.Store.Settings(ctx, u.ID)
	st.UserID = u.ID
	if size := r.PostFormValue("default_size"); size != "" {
		st.DefaultSize = size
	}
	if m, err := strconv.Atoi(r.PostFormValue("idle_minutes")); err == nil && m > 0 {
		if h.d.Policies != nil {
			if pol, err := h.d.Policies.Get(ctx); err == nil && pol.IdleMaxMinutes > 0 && m > pol.IdleMaxMinutes {
				m = pol.IdleMaxMinutes
			}
		}
		st.IdleMinutes = m
	}
	if err := h.d.Store.SaveSettings(ctx, st); err != nil {
		h.fail(w, r, err)
		return
	}
	h.done(w, r, "", "Defaults saved.")
}

func (h *Handler) addSecret(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	name := strings.ToUpper(strings.TrimSpace(r.PostFormValue("name")))
	value := r.PostFormValue("value")
	if !validEnvName(name) || value == "" {
		h.done(w, r, "/settings#secrets", "Secrets need a name like NPM_TOKEN and a value.")
		return
	}
	sec := core.Secret{UserID: u.ID, Name: name, Value: value}
	if scope := strings.TrimSpace(r.PostFormValue("scope")); scope != "" {
		sec.ScopeRepo = &scope
	}
	if err := h.d.Store.PutSecret(r.Context(), sec); err != nil {
		h.fail(w, r, err)
		return
	}
	h.done(w, r, "/settings#secrets", name+" saved. The value is encrypted and won't be shown again.")
}

// replaceSecret swaps the value of one of the user's secrets, keeping name and scope.
func (h *Handler) replaceSecret(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	ctx := r.Context()
	id, ok := pathID(r, "sid")
	value := r.PostFormValue("value")
	if !ok || value == "" {
		h.done(w, r, "/settings#secrets", "Enter a new value to replace this secret.")
		return
	}
	secs, _ := h.d.Store.Secrets(ctx, u.ID)
	for _, s := range secs {
		if s.ID == id {
			s.Value = value
			if err := h.d.Store.PutSecret(ctx, s); err != nil {
				h.fail(w, r, err)
				return
			}
			h.done(w, r, "/settings#secrets", s.Name+" replaced.")
			return
		}
	}
	h.notFound(w, r)
}

func (h *Handler) deleteSecret(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	id, ok := pathID(r, "sid")
	if !ok {
		h.notFound(w, r)
		return
	}
	if err := h.d.Store.DeleteSecret(r.Context(), u.ID, id); err != nil {
		h.fail(w, r, err)
		return
	}
	h.done(w, r, "/settings#secrets", "Secret deleted.")
}

func validEnvName(s string) bool {
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		return false
	}
	for _, c := range s {
		if !(c == '_' || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}
