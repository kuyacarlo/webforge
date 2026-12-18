package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"webforge/internal/core"
)

// repoKey encodes a repo choice as "providerID:owner/name" for form values.
func repoKey(providerID int64, fullName string) string {
	return fmt.Sprintf("%d:%s", providerID, fullName)
}

func parseRepoKey(s string) (int64, string, bool) {
	id, name, ok := strings.Cut(s, ":")
	pid, err := strconv.ParseInt(id, 10, 64)
	return pid, name, ok && err == nil && name != ""
}

func (h *Handler) listRepos(ctx context.Context, u core.User, q string) []RepoInfo {
	if h.d.Repos == nil {
		return nil
	}
	repos, err := h.d.Repos.List(ctx, u, q)
	if err != nil {
		h.log.Warn("list repos", "err", err)
	}
	return repos
}

// --- /welcome (first run) ---

type setupStep struct {
	Label, Href string
	Done        bool
	Optional    bool
}

func (h *Handler) welcome(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	ctx := r.Context()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	repos := h.listRepos(ctx, u, q)

	p := h.page(w, r, "Start your first workspace", "workspaces", nil)
	conns, _ := h.d.Store.Connections(ctx, u.ID)
	wss, _ := h.d.Store.Workspaces(ctx, u.ID)
	st, _ := h.d.Store.Settings(ctx, u.ID)
	provider := ""
	if len(conns) > 0 {
		if prov, err := h.d.Store.ProviderByID(ctx, conns[0].ProviderID); err == nil {
			provider = kindName(prov.Kind)
		}
	}
	steps := []setupStep{
		{Label: "Connect a Git provider", Done: len(conns) > 0},
		{Label: "Open a workspace", Done: len(wss) > 0},
		{Label: "Add dotfiles", Done: st.DotfilesRepo != "", Optional: true, Href: "/settings#dotfiles"},
	}
	done := 0
	for _, s := range steps {
		if s.Done {
			done++
		}
	}
	p.D = map[string]any{
		"Q": q, "Repos": repos, "Provider": provider, "Account": p.ProviderHost + "/" + p.Login,
		"Steps": steps, "StepsDone": done, "StepsPct": done * 100 / len(steps),
		"DefaultSize": h.defaultSize(ctx, u),
	}
	h.render(w, r, http.StatusOK, "welcome", "", p)
}

// cloneURL creates a workspace from a pasted clone URL on a configured provider.
func (h *Handler) cloneURL(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	ctx := r.Context()
	pid, full, ok := h.matchCloneURL(ctx, r.PostFormValue("url"))
	if !ok {
		h.done(w, r, "/welcome", "That URL isn't on one of this server's Git providers.")
		return
	}
	branch := "main"
	for _, repo := range h.listRepos(ctx, u, full) {
		if repo.ProviderID == pid && repo.FullName == full && repo.DefaultBranch != "" {
			branch = repo.DefaultBranch
		}
	}
	h.create(w, r, core.CreateRequest{ProviderID: pid, RepoFullName: full, Branch: branch, MachineSize: h.defaultSize(ctx, u)}, "")
}

// matchCloneURL maps https://host/owner/name(.git) to a configured provider.
func (h *Handler) matchCloneURL(ctx context.Context, raw string) (int64, string, bool) {
	pu, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || pu.Host == "" {
		return 0, "", false
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(pu.Path, ".git"), "/"), "/")
	if len(parts) < 2 {
		return 0, "", false
	}
	provs, _ := h.d.Store.Providers(ctx)
	for _, p := range provs {
		if hostOf(p.BaseURL) == pu.Host {
			return p.ID, strings.Join(parts[len(parts)-2:], "/"), true
		}
	}
	return 0, "", false
}

// defaultSize is the user's saved default, else the first size that is available.
func (h *Handler) defaultSize(ctx context.Context, u core.User) string {
	machines, _ := h.d.Lifecycle.Machines(ctx)
	st, _ := h.d.Store.Settings(ctx, u.ID)
	first := ""
	for _, m := range machines {
		if m.Disabled != "" {
			continue
		}
		if m.Key == st.DefaultSize {
			return m.Key
		}
		if first == "" {
			first = m.Key
		}
	}
	return first
}

// --- /new ---

type machineCard struct {
	core.MachineOption
	Label, Spec, Note string
	Checked           bool
}

type resolvedRow struct {
	core.ResolvedField
	Chip   string
	Locked bool
}

type newForm struct {
	Repos      []RepoInfo
	RepoKey    string
	Repo       RepoInfo
	HasRepo    bool
	IsURL      bool
	Q          string
	Branches   []string
	Branch     string
	Name       string
	Machines   []machineCard
	Size       string
	Fields     []resolvedRow
	ResolveErr string
	OOB        bool // resolved panel is swapped out-of-band on partial renders
}

func (h *Handler) newWorkspace(w http.ResponseWriter, r *http.Request) {
	f := h.buildNewForm(r, r.URL.Query())
	h.render(w, r, http.StatusOK, "new", "", h.page(w, r, "New workspace", "new", f))
}

// newResolve re-renders the branch/name section plus the resolved config panel (OOB).
func (h *Handler) newResolve(w http.ResponseWriter, r *http.Request) {
	f := h.buildNewForm(r, r.URL.Query())
	f.OOB = true
	h.render(w, r, http.StatusOK, "new", "new-dynamic", h.page(w, r, "New workspace", "new", f))
}

// newRepos filters the repository radio list.
func (h *Handler) newRepos(w http.ResponseWriter, r *http.Request) {
	f := h.buildNewForm(r, r.URL.Query())
	h.render(w, r, http.StatusOK, "new", "repo-list", h.page(w, r, "New workspace", "new", f))
}

// buildNewForm resolves the current repo/branch/size choice into everything the form shows.
func (h *Handler) buildNewForm(r *http.Request, v url.Values) *newForm {
	u, _ := h.d.CurrentUser(r)
	ctx := r.Context()
	f := &newForm{Q: strings.TrimSpace(v.Get("q")), RepoKey: v.Get("repo"), Branch: v.Get("branch"), Size: v.Get("size"), Name: v.Get("name")}
	f.Repos = h.listRepos(ctx, u, f.Q)
	if len(f.Repos) > 6 {
		f.Repos = f.Repos[:6]
	}

	// A pasted clone URL becomes its own choice at the top of the list.
	if pid, full, ok := h.matchCloneURL(ctx, f.Q); ok {
		f.IsURL = true
		found := false
		for _, repo := range f.Repos {
			found = found || (repo.ProviderID == pid && repo.FullName == full)
		}
		if !found {
			f.Repos = append([]RepoInfo{{ProviderID: pid, FullName: full, Description: f.Q, DefaultBranch: "main"}}, f.Repos...)
		}
		if f.RepoKey == "" {
			f.RepoKey = repoKey(pid, full)
		}
	}
	if f.RepoKey == "" && len(f.Repos) > 0 {
		f.RepoKey = repoKey(f.Repos[0].ProviderID, f.Repos[0].FullName)
	}
	if pid, full, ok := parseRepoKey(f.RepoKey); ok {
		f.HasRepo = true
		f.Repo = RepoInfo{ProviderID: pid, FullName: full, DefaultBranch: "main"}
		for _, repo := range append(f.Repos, h.listRepos(ctx, u, full)...) {
			if repo.ProviderID == pid && repo.FullName == full {
				f.Repo = repo
				break
			}
		}
		if h.d.Repos != nil {
			f.Branches, _ = h.d.Repos.Branches(ctx, u, pid, full)
		}
		if len(f.Branches) == 0 {
			f.Branches = []string{f.Repo.DefaultBranch}
		}
		if !contains(f.Branches, f.Branch) {
			f.Branch = f.Repo.DefaultBranch
		}
		if f.Name == "" || v.Get("repo_changed") == "1" {
			f.Name = h.freeName(ctx, full[strings.LastIndex(full, "/")+1:])
		}
	}

	machines, _ := h.d.Lifecycle.Machines(ctx)
	if f.Size == "" {
		f.Size = h.defaultSize(ctx, u)
	}
	for _, m := range machines {
		card := machineCard{MachineOption: m, Label: titleCase(m.Key), Spec: specOf(m), Note: fmt.Sprintf("%d GB disk", m.DiskGB)}
		if m.Disabled != "" {
			card.Note = m.Disabled
		}
		card.Checked = m.Key == f.Size && m.Disabled == ""
		f.Machines = append(f.Machines, card)
	}

	if f.HasRepo {
		fields, err := h.d.Lifecycle.Resolve(ctx, u, f.request())
		if err != nil {
			h.log.Warn("resolve config", "err", err)
			f.ResolveErr = "Couldn't read this repo's config. Check that the branch exists and try again."
		}
		for _, fl := range fields {
			f.Fields = append(f.Fields, resolvedRow{ResolvedField: fl, Chip: layerChip(fl.Layer), Locked: isLocked(fl)})
		}
	}
	return f
}

func (f *newForm) request() core.CreateRequest {
	return core.CreateRequest{ProviderID: f.Repo.ProviderID, RepoFullName: f.Repo.FullName, Branch: f.Branch, MachineSize: f.Size}
}

// layerChip: grey platform, orange repo, blue user.
func layerChip(l core.Layer) string {
	switch l {
	case core.LayerRepo:
		return "bg-dot-building"
	case core.LayerUser:
		return "bg-accent"
	}
	return "bg-text-3"
}

// isLocked marks platform fields that come from webforge.yml's locked: block.
func isLocked(f core.ResolvedField) bool {
	if f.Layer != core.LayerPlatform {
		return false
	}
	for _, k := range []string{"resources", "idleTimeout", "network", "portVisibility", "runArgs"} {
		if f.Path == k || strings.HasPrefix(f.Path, k+".") {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// slug turns a repo name into a DNS label usable as a workspace name.
func slug(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 50 {
		out = out[:50]
	}
	if out == "" {
		out = "workspace"
	}
	return out
}

// freeName returns slug(base), or slug(base)-2, -3… if taken.
func (h *Handler) freeName(ctx context.Context, base string) string {
	name := slug(base)
	for i := 2; ; i++ {
		if _, err := h.d.Store.WorkspaceByName(ctx, name); errors.Is(err, core.ErrNotFound) {
			return name
		}
		name = fmt.Sprintf("%s-%d", slug(base), i)
	}
}

// createWorkspace handles the New workspace form and the /welcome Open buttons.
func (h *Handler) createWorkspace(w http.ResponseWriter, r *http.Request) {
	pid, full, ok := parseRepoKey(r.PostFormValue("repo"))
	if !ok {
		h.done(w, r, "/new", "Pick a repository first.")
		return
	}
	req := core.CreateRequest{ProviderID: pid, RepoFullName: full, Branch: r.PostFormValue("branch"), MachineSize: r.PostFormValue("size")}
	if req.MachineSize == "" {
		u, _ := h.d.CurrentUser(r)
		req.MachineSize = h.defaultSize(r.Context(), u)
	}
	h.create(w, r, req, strings.TrimSpace(r.PostFormValue("name")))
}

// create starts the build and sends the user to the Building screen. A custom
// name is applied after Create because core.CreateRequest has no name field.
func (h *Handler) create(w http.ResponseWriter, r *http.Request, req core.CreateRequest, name string) {
	u, _ := h.d.CurrentUser(r)
	ctx := r.Context()
	if name != "" && !dnsLabel.MatchString(name) {
		h.done(w, r, "", "Workspace names use lowercase letters, digits and dashes.")
		return
	}
	if name != "" {
		if _, err := h.d.Store.WorkspaceByName(ctx, name); err == nil {
			h.done(w, r, "", "A workspace called "+name+" already exists.")
			return
		}
	}
	if req.Branch == "" {
		req.Branch = "main"
	}
	ws, err := h.d.Lifecycle.Create(ctx, u, req)
	if err != nil {
		if errors.Is(err, core.ErrQuota) || errors.Is(err, core.ErrIllegalTransition) {
			h.done(w, r, "", userMessage(err))
			return
		}
		h.fail(w, r, err)
		return
	}
	if name != "" && name != ws.Name {
		ws.Name = name
		if err := h.d.Store.UpdateWorkspace(ctx, ws); err != nil {
			h.log.Warn("rename new workspace", "err", err)
		}
	}
	h.done(w, r, fmt.Sprintf("/w/%d/build", ws.ID), "")
}
