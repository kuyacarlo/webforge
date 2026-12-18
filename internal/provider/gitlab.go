package provider

import (
	"context"
	"net/url"
	"strings"
	"time"

	"webforge/internal/core"
)

type gitlab struct{ client }

// project addresses a project by its URL-encoded full path (group%2Fname).
func project(fullName string) (string, error) {
	if err := validRepo(fullName, true); err != nil {
		return "", err
	}
	return "/projects/" + url.PathEscape(fullName), nil
}

func (g *gitlab) Profile(ctx context.Context, token string) (Profile, error) {
	var u struct {
		Username  string `json:"username"`
		Name      string `json:"name"`
		Email     string `json:"email"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := g.getJSON(ctx, token, "/user", &u); err != nil {
		return Profile{}, err
	}
	return Profile{Login: u.Username, Name: u.Name, Email: u.Email, AvatarURL: u.AvatarURL}, nil
}

func (g *gitlab) ListRepos(ctx context.Context, conn core.GitConnection, query string) ([]core.Repo, error) {
	var list []struct {
		Path          string    `json:"path_with_namespace"`
		DefaultBranch string    `json:"default_branch"`
		Visibility    string    `json:"visibility"`
		CloneURL      string    `json:"http_url_to_repo"`
		LastActivity  time.Time `json:"last_activity_at"`
	}
	q := url.Values{"membership": {"true"}, "order_by": {"last_activity_at"}, "per_page": {"100"}}
	if query != "" {
		q.Set("search", query)
	}
	if err := g.getJSON(ctx, conn.AccessToken, "/projects?"+q.Encode(), &list); err != nil {
		return nil, err
	}
	out := make([]core.Repo, 0, len(list))
	for _, r := range list {
		out = append(out, core.Repo{ProviderID: g.p.ID, FullName: r.Path, DefaultBranch: r.DefaultBranch,
			Private: r.Visibility != "public", CloneURL: r.CloneURL, UpdatedAt: r.LastActivity})
	}
	return out, nil
}

func (g *gitlab) Branches(ctx context.Context, conn core.GitConnection, fullName string) ([]string, error) {
	p, err := project(fullName)
	if err != nil {
		return nil, err
	}
	var list []struct{ Name string }
	if err := g.getJSON(ctx, conn.AccessToken, p+"/repository/branches?per_page=100", &list); err != nil {
		return nil, err
	}
	return branchNames(list), nil
}

func (g *gitlab) FileAt(ctx context.Context, conn core.GitConnection, fullName, ref, path string) ([]byte, error) {
	p, err := project(fullName)
	if err != nil {
		return nil, err
	}
	if _, err := escapePath(path); err != nil {
		return nil, err
	}
	return g.get(ctx, conn.AccessToken, p+"/repository/files/"+url.PathEscape(path)+"/raw?ref="+url.QueryEscape(ref), "*/*")
}

// IsOrgMember checks the caller's groups (guest or higher) for org's full path.
func (g *gitlab) IsOrgMember(ctx context.Context, conn core.GitConnection, org string) (bool, error) {
	if validRepo(org+"/x", true) != nil {
		return false, nil
	}
	parts := strings.Split(org, "/")
	q := url.Values{"min_access_level": {"10"}, "search": {parts[len(parts)-1]}, "per_page": {"100"}}
	var list []struct {
		FullPath string `json:"full_path"`
	}
	if err := g.getJSON(ctx, conn.AccessToken, "/groups?"+q.Encode(), &list); err != nil {
		return false, err
	}
	for _, gr := range list {
		if strings.EqualFold(gr.FullPath, org) {
			return true, nil
		}
	}
	return false, nil
}
