package provider

import (
	"context"
	"net/url"
	"strings"
	"time"

	"webforge/internal/core"
)

// gitea serves both Forgejo and Gitea; their REST APIs match for what we use.
type gitea struct{ client }

func (g *gitea) Profile(ctx context.Context, token string) (Profile, error) {
	var u struct {
		Login     string `json:"login"`
		FullName  string `json:"full_name"`
		Email     string `json:"email"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := g.getJSON(ctx, token, "/user", &u); err != nil {
		return Profile{}, err
	}
	name := u.FullName
	if name == "" {
		name = u.Login
	}
	return Profile{Login: u.Login, Name: name, Email: u.Email, AvatarURL: u.AvatarURL}, nil
}

func (g *gitea) ListRepos(ctx context.Context, conn core.GitConnection, query string) ([]core.Repo, error) {
	var list []struct {
		FullName      string    `json:"full_name"`
		DefaultBranch string    `json:"default_branch"`
		Private       bool      `json:"private"`
		CloneURL      string    `json:"clone_url"`
		UpdatedAt     time.Time `json:"updated_at"`
	}
	if err := g.getJSON(ctx, conn.AccessToken, "/user/repos?limit=50", &list); err != nil {
		return nil, err
	}
	out := make([]core.Repo, 0, len(list))
	for _, r := range list {
		out = append(out, core.Repo{ProviderID: g.p.ID, FullName: r.FullName, DefaultBranch: r.DefaultBranch,
			Private: r.Private, CloneURL: r.CloneURL, UpdatedAt: r.UpdatedAt})
	}
	return filterRepos(out, query), nil
}

func (g *gitea) Branches(ctx context.Context, conn core.GitConnection, fullName string) ([]string, error) {
	if err := validRepo(fullName, false); err != nil {
		return nil, err
	}
	var list []struct{ Name string }
	if err := g.getJSON(ctx, conn.AccessToken, "/repos/"+fullName+"/branches?limit=50", &list); err != nil {
		return nil, err
	}
	return branchNames(list), nil
}

func (g *gitea) FileAt(ctx context.Context, conn core.GitConnection, fullName, ref, path string) ([]byte, error) {
	if err := validRepo(fullName, false); err != nil {
		return nil, err
	}
	p, err := escapePath(path)
	if err != nil {
		return nil, err
	}
	return g.get(ctx, conn.AccessToken, "/repos/"+fullName+"/raw/"+p+"?ref="+url.QueryEscape(ref), "*/*")
}

// IsOrgMember lists the caller's own orgs, which works for private orgs too.
func (g *gitea) IsOrgMember(ctx context.Context, conn core.GitConnection, org string) (bool, error) {
	var list []struct {
		Username string `json:"username"`
	}
	if err := g.getJSON(ctx, conn.AccessToken, "/user/orgs?limit=50", &list); err != nil {
		return false, err
	}
	for _, o := range list {
		if strings.EqualFold(o.Username, org) {
			return true, nil
		}
	}
	return false, nil
}
