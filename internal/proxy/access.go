package proxy

import (
	"context"
	"errors"
	"strings"

	"webforge/internal/core"
)

var visRank = map[core.Visibility]int{core.VisPrivate: 0, core.VisOrg: 1, core.VisPublic: 2}

// visibility is the effective rule for a target: the IDE is always private;
// a port uses its stored visibility (private if unlisted) capped by policy.
func (h *Handler) visibility(ctx context.Context, ws core.Workspace, t target) core.Visibility {
	if t.Port == 0 {
		return core.VisPrivate
	}
	ports, err := h.o.Ports.Ports(ctx, ws.ID)
	if err != nil {
		h.o.Logger.Warn("proxy: port lookup failed, treating as private", "workspace", ws.Name, "err", err)
		return core.VisPrivate
	}
	vis := core.VisPrivate
	for _, p := range ports {
		if p.Port == t.Port {
			if _, known := visRank[p.Visibility]; known {
				vis = p.Visibility
			}
			break
		}
	}
	ceiling := core.VisOrg
	if h.o.Policy != nil {
		if m := h.o.Policy.MaxPortVisibility(ctx); visRank[m] > 0 || m == core.VisPrivate {
			ceiling = m
		}
	}
	if visRank[vis] > visRank[ceiling] {
		vis = ceiling
	}
	return vis
}

// allowed: owner and admins always; org members on org ports; anyone on public.
func (h *Handler) allowed(ctx context.Context, u core.User, ws core.Workspace, vis core.Visibility) bool {
	switch {
	case vis == core.VisPublic, u.ID == ws.OwnerID, u.IsAdmin:
		return true
	case vis == core.VisOrg && h.o.Orgs != nil:
		return h.orgMember(ctx, u, ws)
	}
	return false
}

// allowedID is allowed for a cookie's user id, loading the user only when needed.
func (h *Handler) allowedID(ctx context.Context, uid int64, ws core.Workspace, vis core.Visibility) bool {
	if uid == ws.OwnerID {
		return true
	}
	u, err := h.o.Users.UserByID(ctx, uid)
	if err != nil {
		return false
	}
	return h.allowed(ctx, u, ws, vis)
}

// orgMember caches Git host answers for a minute; errors are not cached.
func (h *Handler) orgMember(ctx context.Context, u core.User, ws core.Workspace) bool {
	key, now := [2]int64{u.ID, ws.ID}, h.o.Now()
	h.orgMu.Lock()
	e, hit := h.orgCache[key]
	h.orgMu.Unlock()
	if hit && now.Before(e.exp) {
		return e.ok
	}
	ok, err := h.o.Orgs.IsOrgMember(ctx, u, ws)
	if err != nil {
		h.o.Logger.Warn("proxy: org membership check failed", "user", u.ID, "workspace", ws.Name, "err", err)
		return false
	}
	h.orgMu.Lock()
	h.orgCache[key] = orgEntry{ok: ok, exp: now.Add(orgCacheTTL)}
	h.orgMu.Unlock()
	return ok
}

// ConnectionFinder is the slice of core.Store GitOrgs needs.
type ConnectionFinder interface {
	Connection(ctx context.Context, userID, providerID int64) (core.GitConnection, error)
}

// GitOrgs implements OrgChecker with the viewer's own Git connection: the org
// is the repo path before the last slash (GitLab subgroups included).
type GitOrgs struct {
	Conns ConnectionFinder
	Host  func(providerID int64) (core.GitHost, error)
}

func (g GitOrgs) IsOrgMember(ctx context.Context, u core.User, ws core.Workspace) (bool, error) {
	i := strings.LastIndex(ws.RepoFullName, "/")
	if i <= 0 {
		return false, nil
	}
	conn, err := g.Conns.Connection(ctx, u.ID, ws.ProviderID)
	if errors.Is(err, core.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	host, err := g.Host(ws.ProviderID)
	if err != nil {
		return false, err
	}
	return host.IsOrgMember(ctx, conn, ws.RepoFullName[:i])
}
