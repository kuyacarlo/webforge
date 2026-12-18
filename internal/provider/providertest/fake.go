// Package providertest is an in-process fake of the GitHub, GitLab and
// Forgejo/Gitea APIs plus their OAuth2 authorize/token endpoints (with PKCE
// checks). No real provider credentials exist in tests.
package providertest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"webforge/internal/core"
)

type Repo struct {
	FullName      string
	DefaultBranch string
	Private       bool
	Branches      []string
	Files         map[string]string // "ref:path" -> content
}

type Fake struct {
	Server       *httptest.Server
	Kind         core.ProviderKind
	ClientID     string
	ClientSecret string
	Token        string // the access token handed out and accepted
	RefreshToken string
	ExpiresIn    int // seconds; 0 = no expiry

	Login, Name, Email, PrimaryEmail, Avatar string
	Repos                                    []Repo
	Orgs                                     []string

	mu    sync.Mutex
	codes map[string]pending
}

type pending struct{ challenge, redirect string }

// New starts a fake for kind with one user, two repos and one org.
func New(t testing.TB, kind core.ProviderKind) *Fake {
	f := &Fake{
		Kind: kind, ClientID: "client-" + string(kind), ClientSecret: "secret-" + string(kind),
		Token: "tok-" + string(kind), Login: "octo", Name: "Octo Cat", Email: "octo@example.com",
		Avatar: "https://avatars.example/octo.png", Orgs: []string{"acme"},
		Repos: []Repo{
			{FullName: "acme/app", DefaultBranch: "main", Private: true, Branches: []string{"main", "dev"},
				Files: map[string]string{"main:.devcontainer/devcontainer.json": `{"image":"node:22"}`}},
			{FullName: "octo/dotfiles", DefaultBranch: "trunk", Branches: []string{"trunk"}},
		},
		codes: map[string]pending{},
	}
	f.Server = httptest.NewServer(f.routes())
	t.Cleanup(f.Server.Close)
	return f
}

func (f *Fake) URL() string { return f.Server.URL }

func (f *Fake) apiPrefix() string {
	switch f.Kind {
	case core.ProviderGitHub:
		return "/api/v3"
	case core.ProviderGitLab:
		return "/api/v4"
	default:
		return "/api/v1"
	}
}

func (f *Fake) oauthPaths() (authorize, token string) {
	if f.Kind == core.ProviderGitLab {
		return "/oauth/authorize", "/oauth/token"
	}
	return "/login/oauth/authorize", "/login/oauth/access_token"
}

func (f *Fake) routes() http.Handler {
	mux := http.NewServeMux()
	authz, tok := f.oauthPaths()
	mux.HandleFunc("GET "+authz, f.authorize)
	mux.HandleFunc("POST "+tok, f.token)
	mux.Handle(f.apiPrefix()+"/", http.StripPrefix(f.apiPrefix(), f.requireToken(f.api())))
	return mux
}

// authorize auto-approves and redirects back with a code bound to the PKCE challenge.
func (f *Fake) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != f.ClientID || q.Get("response_type") != "code" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" {
		http.Error(w, "bad authorize request", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	code := fmt.Sprintf("code-%d", len(f.codes)+1)
	f.codes[code] = pending{challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri")}
	f.mu.Unlock()
	u, _ := url.Parse(q.Get("redirect_uri"))
	v := u.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	u.RawQuery = v.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// CurrentToken is the access token the fake accepts right now (it rotates on refresh).
func (f *Fake) CurrentToken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Token
}

func (f *Fake) token(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if r.PostForm.Get("grant_type") == "refresh_token" {
		f.refresh(w, r, id, secret)
		return
	}
	f.mu.Lock()
	p, found := f.codes[r.PostForm.Get("code")]
	delete(f.codes, r.PostForm.Get("code"))
	f.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	switch {
	case id != f.ClientID || secret != f.ClientSecret:
		writeJSON(w, 401, map[string]string{"error": "invalid_client"})
	case !found || p.redirect != r.PostForm.Get("redirect_uri"):
		writeJSON(w, 400, map[string]string{"error": "invalid_grant"})
	case base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge:
		writeJSON(w, 400, map[string]string{"error": "invalid_grant", "error_description": "pkce"})
	default:
		resp := map[string]any{"access_token": f.CurrentToken(), "token_type": "bearer", "scope": "repo,read:org"}
		if f.RefreshToken != "" {
			resp["refresh_token"] = f.RefreshToken
		}
		if f.ExpiresIn > 0 {
			resp["expires_in"] = f.ExpiresIn
		}
		writeJSON(w, 200, resp)
	}
}

// refresh rotates the access token when the stored refresh token matches.
func (f *Fake) refresh(w http.ResponseWriter, r *http.Request, id, secret string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != f.ClientID || secret != f.ClientSecret || f.RefreshToken == "" || r.PostForm.Get("refresh_token") != f.RefreshToken {
		writeJSON(w, 400, map[string]string{"error": "invalid_grant"})
		return
	}
	f.Token += "-r"
	writeJSON(w, 200, map[string]any{"access_token": f.Token, "token_type": "bearer", "refresh_token": f.RefreshToken, "expires_in": 3600})
}

func (f *Fake) requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+f.CurrentToken() {
			writeJSON(w, 401, map[string]string{"message": "Bad credentials"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (f *Fake) repo(full string) *Repo {
	for i := range f.Repos {
		if f.Repos[i].FullName == full {
			return &f.Repos[i]
		}
	}
	return nil
}

// api serves the per-kind REST shapes the provider package relies on.
func (f *Fake) api() http.Handler {
	mux := http.NewServeMux()
	branches := func(w http.ResponseWriter, full string) {
		rp := f.repo(full)
		if rp == nil {
			writeJSON(w, 404, nil)
			return
		}
		var out []map[string]string
		for _, b := range rp.Branches {
			out = append(out, map[string]string{"name": b})
		}
		writeJSON(w, 200, out)
	}
	file := func(w http.ResponseWriter, full, ref, path string) {
		rp := f.repo(full)
		if rp == nil || rp.Files[ref+":"+path] == "" {
			writeJSON(w, 404, map[string]string{"message": "Not Found"})
			return
		}
		w.Write([]byte(rp.Files[ref+":"+path]))
	}

	switch f.Kind {
	case core.ProviderGitHub:
		mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]any{"login": f.Login, "name": f.Name, "email": nullable(f.Email), "avatar_url": f.Avatar})
		})
		mux.HandleFunc("GET /user/emails", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, []map[string]any{
				{"email": "noreply@example.com", "primary": false, "verified": true},
				{"email": f.PrimaryEmail, "primary": true, "verified": true},
			})
		})
		mux.HandleFunc("GET /user/repos", func(w http.ResponseWriter, r *http.Request) {
			var out []map[string]any
			for _, rp := range f.Repos {
				out = append(out, map[string]any{"full_name": rp.FullName, "default_branch": rp.DefaultBranch,
					"private": rp.Private, "clone_url": f.URL() + "/" + rp.FullName + ".git", "updated_at": "2026-11-20T10:00:00Z"})
			}
			writeJSON(w, 200, out)
		})
		mux.HandleFunc("GET /repos/{o}/{r}/branches", func(w http.ResponseWriter, r *http.Request) {
			branches(w, r.PathValue("o")+"/"+r.PathValue("r"))
		})
		mux.HandleFunc("GET /repos/{o}/{r}/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.Header.Get("Accept"), "raw") {
				http.Error(w, "want raw accept", 400)
				return
			}
			file(w, r.PathValue("o")+"/"+r.PathValue("r"), r.URL.Query().Get("ref"), r.PathValue("path"))
		})
		mux.HandleFunc("GET /user/memberships/orgs/{org}", func(w http.ResponseWriter, r *http.Request) {
			if contains(f.Orgs, r.PathValue("org")) {
				writeJSON(w, 200, map[string]string{"state": "active"})
				return
			}
			writeJSON(w, 404, map[string]string{"message": "Not Found"})
		})

	case core.ProviderGitLab:
		mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]any{"username": f.Login, "name": f.Name, "email": f.Email, "avatar_url": f.Avatar})
		})
		mux.HandleFunc("GET /projects", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("membership") != "true" {
				http.Error(w, "want membership=true", 400)
				return
			}
			q := r.URL.Query().Get("search")
			var out []map[string]any
			for _, rp := range f.Repos {
				if q != "" && !strings.Contains(rp.FullName, q) {
					continue
				}
				vis := "public"
				if rp.Private {
					vis = "private"
				}
				out = append(out, map[string]any{"path_with_namespace": rp.FullName, "default_branch": rp.DefaultBranch,
					"visibility": vis, "http_url_to_repo": f.URL() + "/" + rp.FullName + ".git", "last_activity_at": "2026-11-20T10:00:00Z"})
			}
			writeJSON(w, 200, out)
		})
		// GitLab addresses projects by URL-encoded path; RawPath keeps %2F intact.
		mux.HandleFunc("GET /projects/{rest...}", func(w http.ResponseWriter, r *http.Request) {
			raw := strings.TrimPrefix(r.URL.EscapedPath(), "/projects/")
			id, rest, _ := strings.Cut(raw, "/")
			full, _ := url.PathUnescape(id)
			switch {
			case rest == "repository/branches":
				branches(w, full)
			case strings.HasPrefix(rest, "repository/files/") && strings.HasSuffix(rest, "/raw"):
				p, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(rest, "repository/files/"), "/raw"))
				file(w, full, r.URL.Query().Get("ref"), p)
			default:
				writeJSON(w, 404, nil)
			}
		})
		mux.HandleFunc("GET /groups", func(w http.ResponseWriter, r *http.Request) {
			var out []map[string]any
			for _, o := range f.Orgs {
				out = append(out, map[string]any{"full_path": o})
			}
			writeJSON(w, 200, out)
		})

	default: // forgejo, gitea
		mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]any{"login": f.Login, "full_name": f.Name, "email": f.Email, "avatar_url": f.Avatar})
		})
		mux.HandleFunc("GET /user/repos", func(w http.ResponseWriter, r *http.Request) {
			var out []map[string]any
			for _, rp := range f.Repos {
				out = append(out, map[string]any{"full_name": rp.FullName, "default_branch": rp.DefaultBranch,
					"private": rp.Private, "clone_url": f.URL() + "/" + rp.FullName + ".git", "updated_at": "2026-11-20T10:00:00Z"})
			}
			writeJSON(w, 200, out)
		})
		mux.HandleFunc("GET /repos/{o}/{r}/branches", func(w http.ResponseWriter, r *http.Request) {
			branches(w, r.PathValue("o")+"/"+r.PathValue("r"))
		})
		mux.HandleFunc("GET /repos/{o}/{r}/raw/{path...}", func(w http.ResponseWriter, r *http.Request) {
			file(w, r.PathValue("o")+"/"+r.PathValue("r"), r.URL.Query().Get("ref"), r.PathValue("path"))
		})
		mux.HandleFunc("GET /user/orgs", func(w http.ResponseWriter, r *http.Request) {
			var out []map[string]any
			for _, o := range f.Orgs {
				out = append(out, map[string]any{"username": o, "name": o})
			}
			writeJSON(w, 200, out)
		})
	}
	return mux
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}
