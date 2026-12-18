package provider

import (
	"context"
	"errors"
	"net/url"
	"time"

	"webforge/internal/core"
)

type github struct{ client }

func (g *github) Profile(ctx context.Context, token string) (Profile, error) {
	var u struct {
		Login     string  `json:"login"`
		Name      string  `json:"name"`
		Email     *string `json:"email"`
		AvatarURL string  `json:"avatar_url"`
	}
	if err := g.getJSON(ctx, token, "/user", &u); err != nil {
		return Profile{}, err
	}
	p := Profile{Login: u.Login, Name: u.Name, AvatarURL: u.AvatarURL}
	if u.Email != nil {
		p.Email = *u.Email
	}
	// Private emails are not on /user; fall back to the primary verified one.
	if p.Email == "" {
		var emails []struct {
			Email    string `json:"email"`
			Primary  bool   `json:"primary"`
			Verified bool   `json:"verified"`
		}
		if err := g.getJSON(ctx, token, "/user/emails", &emails); err == nil {
			for _, e := range emails {
				if e.Primary && e.Verified {
					p.Email = e.Email
				}
			}
		}
	}
	if p.Name == "" {
		p.Name = p.Login
	}
	return p, nil
}

func (g *github) ListRepos(ctx context.Context, conn core.GitConnection, query string) ([]core.Repo, error) {
	var list []struct {
		FullName      string    `json:"full_name"`
		DefaultBranch string    `json:"default_branch"`
		Private       bool      `json:"private"`
		CloneURL      string    `json:"clone_url"`
		UpdatedAt     time.Time `json:"updated_at"`
	}
	// First 100 by recent activity; pagination is future work.
	if err := g.getJSON(ctx, conn.AccessToken, "/user/repos?per_page=100&sort=updated&affiliation=owner,collaborator,organization_member", &list); err != nil {
		return nil, err
	}
	out := make([]core.Repo, 0, len(list))
	for _, r := range list {
		out = append(out, core.Repo{ProviderID: g.p.ID, FullName: r.FullName, DefaultBranch: r.DefaultBranch,
			Private: r.Private, CloneURL: r.CloneURL, UpdatedAt: r.UpdatedAt})
	}
	return filterRepos(out, query), nil
}

func (g *github) Branches(ctx context.Context, conn core.GitConnection, fullName string) ([]string, error) {
	if err := validRepo(fullName, false); err != nil {
		return nil, err
	}
	var list []struct{ Name string }
	if err := g.getJSON(ctx, conn.AccessToken, "/repos/"+fullName+"/branches?per_page=100", &list); err != nil {
		return nil, err
	}
	return branchNames(list), nil
}

func (g *github) FileAt(ctx context.Context, conn core.GitConnection, fullName, ref, path string) ([]byte, error) {
	if err := validRepo(fullName, false); err != nil {
		return nil, err
	}
	p, err := escapePath(path)
	if err != nil {
		return nil, err
	}
	return g.get(ctx, conn.AccessToken, "/repos/"+fullName+"/contents/"+p+"?ref="+url.QueryEscape(ref), "application/vnd.github.raw+json")
}

// IsOrgMember uses the caller's own membership, which needs read:org.
func (g *github) IsOrgMember(ctx context.Context, conn core.GitConnection, org string) (bool, error) {
	if !segmentRE.MatchString(org) {
		return false, nil
	}
	var m struct {
		State string `json:"state"`
	}
	err := g.getJSON(ctx, conn.AccessToken, "/user/memberships/orgs/"+org, &m)
	if errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrForbidden) {
		return false, nil
	}
	return m.State == "active", err
}
