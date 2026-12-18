package web

import (
	"net/http"

	"webforge/internal/core"
)

type providerButton struct{ Kind, Host, URL string }

// kindName is the provider's display name on buttons and admin rows.
func kindName(k core.ProviderKind) string {
	switch k {
	case core.ProviderGitHub:
		return "GitHub"
	case core.ProviderGitLab:
		return "GitLab"
	case core.ProviderForgejo:
		return "Forgejo"
	case core.ProviderGitea:
		return "Gitea"
	}
	return string(k)
}

// login lists one "Continue with" button per configured provider.
func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.d.CurrentUser(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	provs, err := h.d.Store.Providers(r.Context())
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	var btns []providerButton
	for _, p := range provs {
		btns = append(btns, providerButton{Kind: kindName(p.Kind), Host: hostOf(p.BaseURL), URL: h.d.LoginURL(p)})
	}
	h.render(w, r, http.StatusOK, "login", "", h.page(w, r, "Sign in", "", map[string]any{"Providers": btns}))
}

func (h *Handler) signedOut(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, http.StatusOK, "signedout", "", h.page(w, r, "Signed out", "", nil))
}
