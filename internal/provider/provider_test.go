package provider_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"webforge/internal/core"
	"webforge/internal/provider"
	"webforge/internal/provider/providertest"
)

var ctx = context.Background()

var kinds = []core.ProviderKind{core.ProviderGitHub, core.ProviderGitLab, core.ProviderForgejo, core.ProviderGitea}

func setup(t *testing.T, kind core.ProviderKind) (*providertest.Fake, provider.Host, core.GitConnection) {
	t.Helper()
	f := providertest.New(t, kind)
	h, err := provider.New(core.GitProvider{ID: 1, Kind: kind, BaseURL: f.URL(), OAuthClientID: f.ClientID, OAuthClientSecret: f.ClientSecret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f, h, core.GitConnection{ProviderID: 1, ExternalLogin: f.Login, AccessToken: f.Token}
}

func TestHostsAgainstFakes(t *testing.T) {
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			f, h, conn := setup(t, kind)
			if h.Kind() != kind {
				t.Fatalf("kind %s", h.Kind())
			}

			prof, err := h.Profile(ctx, conn.AccessToken)
			if err != nil || prof.Login != "octo" || prof.Name != "Octo Cat" || prof.Email != "octo@example.com" || prof.AvatarURL == "" {
				t.Fatalf("profile = %+v, %v", prof, err)
			}

			repos, err := h.ListRepos(ctx, conn, "")
			if err != nil || len(repos) != 2 {
				t.Fatalf("repos = %+v, %v", repos, err)
			}
			r := repos[0]
			if r.FullName != "acme/app" || r.DefaultBranch != "main" || !r.Private || r.ProviderID != 1 || r.CloneURL == "" || r.UpdatedAt.IsZero() {
				t.Fatalf("repo = %+v", r)
			}
			if repos, _ := h.ListRepos(ctx, conn, "DOT"); len(repos) != 1 && kind != core.ProviderGitLab {
				t.Fatalf("query filter: %+v", repos)
			}

			br, err := h.Branches(ctx, conn, "acme/app")
			if err != nil || !slices.Equal(br, []string{"main", "dev"}) {
				t.Fatalf("branches = %v, %v", br, err)
			}

			b, err := h.FileAt(ctx, conn, "acme/app", "main", ".devcontainer/devcontainer.json")
			if err != nil || string(b) != `{"image":"node:22"}` {
				t.Fatalf("file = %q, %v", b, err)
			}
			if _, err := h.FileAt(ctx, conn, "acme/app", "main", ".devcontainer.json"); !errors.Is(err, core.ErrNotFound) {
				t.Fatalf("missing file err = %v", err)
			}

			if ok, err := h.IsOrgMember(ctx, conn, "acme"); err != nil || !ok {
				t.Fatalf("acme member = %v, %v", ok, err)
			}
			if ok, err := h.IsOrgMember(ctx, conn, "evilcorp"); err != nil || ok {
				t.Fatalf("evilcorp member = %v, %v", ok, err)
			}

			if tok, err := h.CloneToken(ctx, conn, "acme/app"); err != nil || tok != f.Token {
				t.Fatalf("clone token err=%v", err)
			}

			// A bad token is an auth error, not a silent empty result.
			bad := conn
			bad.AccessToken = "nope"
			if _, err := h.ListRepos(ctx, bad, ""); !errors.Is(err, core.ErrUnauthenticated) {
				t.Fatalf("bad token err = %v", err)
			}
		})
	}
}

func TestRejectsUnsafeRepoNamesAndPaths(t *testing.T) {
	for _, kind := range kinds {
		_, h, conn := setup(t, kind)
		for _, full := range []string{"", "acme", "../x", "acme/../app", "acme/app?x=1", "acme//app", "/acme/app"} {
			if _, err := h.Branches(ctx, conn, full); err == nil {
				t.Errorf("%s: accepted repo %q", kind, full)
			}
		}
		if _, err := h.FileAt(ctx, conn, "acme/app", "main", "../../etc/passwd"); err == nil {
			t.Errorf("%s: accepted traversal path", kind)
		}
	}
}

func TestGitHubPrimaryEmailFallback(t *testing.T) {
	f, h, conn := setup(t, core.ProviderGitHub)
	f.Email, f.PrimaryEmail = "", "private@example.com"
	prof, err := h.Profile(ctx, conn.AccessToken)
	if err != nil || prof.Email != "private@example.com" {
		t.Fatalf("email = %q, %v", prof.Email, err)
	}
}

func TestOAuthConfig(t *testing.T) {
	cases := []struct {
		kind            core.ProviderKind
		base            string
		authURL, tokURL string
		scopes          []string
	}{
		{core.ProviderGitHub, "https://github.com", "https://github.com/login/oauth/authorize", "https://github.com/login/oauth/access_token",
			[]string{"repo", "read:org", "read:user", "user:email"}},
		{core.ProviderGitLab, "https://gitlab.example.com/", "https://gitlab.example.com/oauth/authorize", "https://gitlab.example.com/oauth/token",
			[]string{"read_user", "read_api", "read_repository"}},
		{core.ProviderForgejo, "https://codeberg.org", "https://codeberg.org/login/oauth/authorize", "https://codeberg.org/login/oauth/access_token",
			[]string{"read:user", "read:repository", "read:organization"}},
		{core.ProviderGitea, "https://gitea.example.com/sub", "https://gitea.example.com/sub/login/oauth/authorize", "https://gitea.example.com/sub/login/oauth/access_token",
			[]string{"read:user", "read:repository", "read:organization"}},
	}
	for _, c := range cases {
		h, err := provider.New(core.GitProvider{Kind: c.kind, BaseURL: c.base, OAuthClientID: "id", OAuthClientSecret: "sec"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		cfg := h.OAuth2("https://webforge.example.com/app/auth/callback")
		if cfg.Endpoint.AuthURL != c.authURL || cfg.Endpoint.TokenURL != c.tokURL || !slices.Equal(cfg.Scopes, c.scopes) ||
			cfg.ClientID != "id" || cfg.ClientSecret != "sec" || cfg.RedirectURL != "https://webforge.example.com/app/auth/callback" {
			t.Errorf("%s: %+v", c.kind, cfg.Endpoint)
		}
	}
	if _, err := provider.New(core.GitProvider{Kind: "bitbucket", BaseURL: "https://x"}, nil); err == nil {
		t.Error("unknown kind accepted")
	}
	if _, err := provider.New(core.GitProvider{Kind: core.ProviderGitea, BaseURL: "not a url"}, nil); err == nil {
		t.Error("bad base url accepted")
	}
}

func TestGitHubDotComUsesAPISubdomain(t *testing.T) {
	if got := provider.GitHubAPIBase("https://github.com"); got != "https://api.github.com" {
		t.Fatal(got)
	}
	if got := provider.GitHubAPIBase("https://ghe.corp.example"); got != "https://ghe.corp.example/api/v3" {
		t.Fatal(got)
	}
}

func TestFromEnv(t *testing.T) {
	env := map[string]string{
		"WEBFORGE_GITHUB_CLIENT_ID": "gh-id", "WEBFORGE_GITHUB_CLIENT_SECRET": "gh-sec",
		"WEBFORGE_FORGEJO_URL": "https://codeberg.org", "WEBFORGE_FORGEJO_CLIENT_ID": "fj-id", "WEBFORGE_FORGEJO_CLIENT_SECRET": "fj-sec",
	}
	ps, err := provider.FromEnv(func(k string) string { return env[k] })
	if err != nil || len(ps) != 2 || ps[0].Kind != core.ProviderGitHub || ps[0].BaseURL != "https://github.com" ||
		ps[1].Kind != core.ProviderForgejo || ps[1].BaseURL != "https://codeberg.org" || ps[1].OAuthClientSecret != "fj-sec" {
		t.Fatalf("providers = %d, %v", len(ps), err)
	}
	// Forgejo/Gitea have no default host; an id without URL or secret is an error.
	for _, bad := range []map[string]string{
		{"WEBFORGE_GITEA_CLIENT_ID": "x", "WEBFORGE_GITEA_CLIENT_SECRET": "y"},
		{"WEBFORGE_GITLAB_CLIENT_ID": "x"},
	} {
		if _, err := provider.FromEnv(func(k string) string { return bad[k] }); err == nil {
			t.Errorf("accepted %v", keys(bad))
		} else if strings.Contains(err.Error(), "y") && strings.Contains(err.Error(), "SECRET=") {
			t.Errorf("error leaks secret: %v", err)
		}
	}
}

func keys(m map[string]string) (out []string) {
	for k := range m {
		out = append(out, k)
	}
	return
}
