// Package provider implements core.GitHost for GitHub, GitLab, Forgejo and
// Gitea, plus the OAuth2 settings and profile lookup used at sign-in.
//
// CloneToken returns the user's OAuth token for every kind today. GitHub App
// installation tokens scoped to one repo are the planned upgrade for GitHub;
// the other hosts have no per-repo short-lived token, so the user token stays.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"webforge/internal/core"
)

// Profile is the signed-in account on the Git host.
type Profile struct {
	Login     string
	Name      string
	Email     string
	AvatarURL string
}

// Host is a core.GitHost plus what sign-in needs.
type Host interface {
	core.GitHost
	OAuth2(redirectURL string) *oauth2.Config
	Profile(ctx context.Context, accessToken string) (Profile, error)
}

// New returns the Host for p.Kind. hc nil uses a client with a 20 s timeout.
func New(p core.GitProvider, hc *http.Client) (Host, error) {
	base := strings.TrimRight(p.BaseURL, "/")
	if u, err := url.Parse(base); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("provider %d: base_url must be an http(s) URL", p.ID)
	}
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	c := client{hc: hc, p: p, base: base}
	switch p.Kind {
	case core.ProviderGitHub:
		c.api = GitHubAPIBase(base)
		c.authPath, c.tokenPath = "/login/oauth/authorize", "/login/oauth/access_token"
		c.scopes = []string{"repo", "read:org", "read:user", "user:email"}
		return &github{c}, nil
	case core.ProviderGitLab:
		c.api = base + "/api/v4"
		c.authPath, c.tokenPath = "/oauth/authorize", "/oauth/token"
		c.scopes = []string{"read_user", "read_api", "read_repository"}
		return &gitlab{c}, nil
	case core.ProviderForgejo, core.ProviderGitea:
		c.api = base + "/api/v1"
		c.authPath, c.tokenPath = "/login/oauth/authorize", "/login/oauth/access_token"
		c.scopes = []string{"read:user", "read:repository", "read:organization"}
		return &gitea{c}, nil
	}
	return nil, fmt.Errorf("provider %d: unknown kind %q", p.ID, p.Kind)
}

// GitHubAPIBase maps github.com to api.github.com and GHE hosts to /api/v3.
func GitHubAPIBase(base string) string {
	if u, err := url.Parse(base); err == nil && u.Host == "github.com" {
		return "https://api.github.com"
	}
	return strings.TrimRight(base, "/") + "/api/v3"
}

// client holds what every kind shares: endpoints, scopes and HTTP helpers.
type client struct {
	hc                  *http.Client
	p                   core.GitProvider
	base, api           string
	authPath, tokenPath string
	scopes              []string
}

func (c *client) Kind() core.ProviderKind { return c.p.Kind }

func (c *client) OAuth2(redirectURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: c.p.OAuthClientID, ClientSecret: c.p.OAuthClientSecret, RedirectURL: redirectURL,
		Scopes: append([]string(nil), c.scopes...),
		Endpoint: oauth2.Endpoint{AuthURL: c.base + c.authPath, TokenURL: c.base + c.tokenPath,
			AuthStyle: oauth2.AuthStyleInParams},
	}
}

func (c *client) CloneToken(_ context.Context, conn core.GitConnection, fullName string) (string, error) {
	if err := validRepo(fullName, true); err != nil {
		return "", err
	}
	return conn.AccessToken, nil
}

const maxBody = 5 << 20

// get calls the API with the user's token and maps auth/404 statuses to core errors.
func (c *client) get(ctx context.Context, token, path, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.api+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.p.Kind, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, fmt.Errorf("%s: %w", c.p.Kind, core.ErrUnauthenticated)
	case resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("%s: %w", c.p.Kind, core.ErrForbidden)
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("%s: %w", c.p.Kind, core.ErrNotFound)
	case resp.StatusCode/100 != 2:
		return nil, fmt.Errorf("%s: GET %s: status %d", c.p.Kind, path, resp.StatusCode)
	}
	return body, nil
}

func (c *client) getJSON(ctx context.Context, token, path string, out any) error {
	body, err := c.get(ctx, token, path, "")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s: decode %s: %w", c.p.Kind, path, err)
	}
	return nil
}

// ---- input validation: names and paths go into API URLs ----

var segmentRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// validRepo accepts owner/name (GitLab: group/sub/name when nested is true).
func validRepo(full string, nested bool) error {
	parts := strings.Split(full, "/")
	if len(parts) < 2 || (!nested && len(parts) != 2) {
		return fmt.Errorf("invalid repo name %q", full)
	}
	for _, s := range parts {
		if !segmentRE.MatchString(s) || s == "." || s == ".." {
			return fmt.Errorf("invalid repo name %q", full)
		}
	}
	return nil
}

// escapePath validates a repo-relative file path and escapes each segment.
func escapePath(p string) (string, error) {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "\\\x00") {
			return "", fmt.Errorf("invalid file path %q", p)
		}
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/"), nil
}

// filterRepos keeps repos whose full name contains q (case-insensitive).
func filterRepos(repos []core.Repo, q string) []core.Repo {
	if q == "" {
		return repos
	}
	q = strings.ToLower(q)
	out := repos[:0]
	for _, r := range repos {
		if strings.Contains(strings.ToLower(r.FullName), q) {
			out = append(out, r)
		}
	}
	return out
}

func branchNames(list []struct{ Name string }) []string {
	out := make([]string, 0, len(list))
	for _, b := range list {
		out = append(out, b.Name)
	}
	return out
}

// ---- env config ----

// FromEnv reads WEBFORGE_<KIND>_CLIENT_ID / _CLIENT_SECRET / _URL for each kind.
// A kind is enabled when its client id is set. GitHub and GitLab default to
// their public hosts; Forgejo and Gitea need _URL.
func FromEnv(getenv func(string) string) ([]core.GitProvider, error) {
	defaults := map[core.ProviderKind]string{core.ProviderGitHub: "https://github.com", core.ProviderGitLab: "https://gitlab.com"}
	var out []core.GitProvider
	var errs []error
	for _, k := range []core.ProviderKind{core.ProviderGitHub, core.ProviderGitLab, core.ProviderForgejo, core.ProviderGitea} {
		prefix := "WEBFORGE_" + strings.ToUpper(string(k)) + "_"
		id := strings.TrimSpace(getenv(prefix + "CLIENT_ID"))
		if id == "" {
			continue
		}
		p := core.GitProvider{Kind: k, OAuthClientID: id, OAuthClientSecret: strings.TrimSpace(getenv(prefix + "CLIENT_SECRET")),
			BaseURL: strings.TrimRight(strings.TrimSpace(getenv(prefix+"URL")), "/")}
		if p.BaseURL == "" {
			p.BaseURL = defaults[k]
		}
		switch {
		case p.OAuthClientSecret == "":
			errs = append(errs, fmt.Errorf("%sCLIENT_SECRET is required when %sCLIENT_ID is set", prefix, prefix))
		case p.BaseURL == "":
			errs = append(errs, fmt.Errorf("%sURL is required for %s", prefix, k))
		default:
			out = append(out, p)
		}
	}
	return out, errors.Join(errs...)
}
