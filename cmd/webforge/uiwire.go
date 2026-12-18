package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.yaml.in/yaml/v3"

	"webforge/internal/appconfig"
	"webforge/internal/config"
	"webforge/internal/core"
	"webforge/internal/idle"
	"webforge/internal/proxy"
	"webforge/internal/store"
	"webforge/internal/web"
	"webforge/internal/workspace"
)

// ideURL and portURL build the workspace subdomain links the proxy serves.
func ideURL(cfg appconfig.Config) func(core.Workspace) string {
	return func(w core.Workspace) string { return cfg.Scheme() + "://" + w.Name + cfg.WorkspaceSuffix() + "/" }
}

func portURL(cfg appconfig.Config) func(core.Workspace, core.Port) string {
	return func(w core.Workspace, p core.Port) string {
		if p.Port == proxy.IDEPort || p.Port <= 0 {
			return ""
		}
		return fmt.Sprintf("%s://%d-%s%s/", cfg.Scheme(), p.Port, w.Name, cfg.WorkspaceSuffix())
	}
}

// validateConfig lists every webforge.yml problem as one line each.
func validateConfig(yml string) []string {
	_, err := config.ParseBase([]byte(yml))
	if err == nil {
		return nil
	}
	var ve *config.ValidationError
	if errors.As(err, &ve) && len(ve.Issues) > 0 {
		out := make([]string, len(ve.Issues))
		for i, is := range ve.Issues {
			out[i] = is.String()
		}
		return out
	}
	return []string{err.Error()}
}

// idleWarning reports the reaper's warning unless the workspace saw activity
// (e.g. Keep running) after the warning was computed.
func idleWarning(reaper *idle.Reaper, st interface {
	Workspace(ctx context.Context, id int64) (core.Workspace, error)
}, timeout time.Duration, now func() time.Time) func(context.Context, int64) (web.Idle, error) {
	return func(ctx context.Context, id int64) (web.Idle, error) {
		w, ok := reaper.Warning(id)
		if !ok {
			return web.Idle{}, nil
		}
		ws, err := st.Workspace(ctx, id)
		if err != nil {
			return web.Idle{}, err
		}
		if ws.LastActiveAt.Add(timeout).After(w.StopAt) {
			return web.Idle{}, nil
		}
		left := w.StopAt.Sub(now())
		stopIn := max(int(math.Ceil(left.Minutes())), 0)
		return web.Idle{Warn: true, IdleMinutes: int((timeout - left).Minutes()), StopInMinutes: stopIn}, nil
	}
}

// errNotAvailable refuses policy switches this version cannot enforce.
var errNotAvailable = fmt.Errorf("%w: not available in this version", core.ErrIllegalTransition)

// policies maps the admin switches onto webforge.yml (public ports, idle
// limit, running limit) and a small flags file (open sign-up).
type policies struct {
	base  baseSource
	admin interface {
		AdminConfig(ctx context.Context) (string, error)
		SaveAdminConfig(ctx context.Context, yml string) error
	}
	flags *flagFile
}

func (p policies) Get(ctx context.Context) (web.Policy, error) {
	b, err := p.base(ctx)
	if err != nil {
		return web.Policy{}, err
	}
	return web.Policy{
		PublicPorts:    b.Locked.PortVisibility.Max == core.VisPublic,
		OpenSignup:     p.flags.openSignup(),
		IdleMaxMinutes: int(b.Locked.IdleTimeout.Minutes()),
		MaxRunning:     b.Locked.MaxPerUser,
	}, nil
}

func (p policies) Set(ctx context.Context, key string, on bool) error {
	switch key {
	case web.PolicyOpenSignup:
		return p.flags.setOpenSignup(on)
	case web.PolicyPublicPorts:
		yml, err := p.admin.AdminConfig(ctx)
		if err != nil {
			return err
		}
		out, err := setPublicPorts([]byte(yml), on)
		if err != nil {
			return err
		}
		if issues := validateConfig(string(out)); len(issues) > 0 {
			return fmt.Errorf("webforge.yml: %s", strings.Join(issues, "; "))
		}
		return p.admin.SaveAdminConfig(ctx, string(out))
	case web.PolicyDockerInDocker, web.PolicyGVisor:
		if !on {
			return nil // already off: the engine supports neither yet
		}
		return errNotAvailable
	}
	return core.ErrNotFound
}

// setPublicPorts rewrites locked.portVisibility.max (public, or org when
// turned off) and lowers the default if it is above the new ceiling.
func setPublicPorts(yml []byte, on bool) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(yml, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("webforge.yml is empty")
	}
	pv := ensureMap(ensureMap(doc.Content[0], "locked"), "portVisibility")
	max := "org"
	if on {
		max = "public"
	}
	setScalar(pv, "max", max)
	if d := scalar(pv, "default"); !on && d == "public" {
		setScalar(pv, "default", "org")
	}
	return yaml.Marshal(&doc)
}

func ensureMap(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			v := m.Content[i+1]
			if v.Kind != yaml.MappingNode {
				*v = yaml.Node{Kind: yaml.MappingNode}
			}
			v.Style = 0
			return v
		}
	}
	v := &yaml.Node{Kind: yaml.MappingNode}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, v)
	return v
}

func scalar(m *yaml.Node, key string) string {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1].Value
		}
	}
	return ""
}

func setScalar(m *yaml.Node, key, val string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Value: val}
			return
		}
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &yaml.Node{Kind: yaml.ScalarNode, Value: val})
}

// flagFile keeps the instance switches that webforge.yml has no field for,
// as JSON under WEBFORGE_DATA_DIR.
type flagFile struct {
	path string
	mu   sync.Mutex
}

type flagValues struct {
	OpenSignup *bool `json:"open_signup,omitempty"`
}

func (f *flagFile) read() flagValues {
	var v flagValues
	if b, err := os.ReadFile(f.path); err == nil {
		json.Unmarshal(b, &v)
	}
	return v
}

// openSignup defaults to on: any user of a configured provider may sign in.
func (f *flagFile) openSignup() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.read()
	return v.OpenSignup == nil || *v.OpenSignup
}

func (f *flagFile) setOpenSignup(on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.read()
	v.OpenSignup = &on
	b, _ := json.Marshal(v)
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

// users is the admin's view of accounts plus the disabled flag
// (users.disabled_at) that core.Store has no method for.
type users struct {
	pool  *pgxpool.Pool
	store *store.Store
}

func (u users) Users(ctx context.Context) ([]web.AdminUser, error) {
	rows, err := u.pool.Query(ctx, `SELECT u.id, u.display_name, u.email, u.avatar_url, u.is_admin, u.created_at,
		u.disabled_at IS NOT NULL, COALESCE((SELECT min(external_login) FROM user_identities i WHERE i.user_id = u.id), '')
		FROM users u ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []web.AdminUser
	for rows.Next() {
		var a web.AdminUser
		if err := rows.Scan(&a.User.ID, &a.User.DisplayName, &a.User.Email, &a.User.AvatarURL, &a.User.IsAdmin,
			&a.User.CreatedAt, &a.Disabled, &a.Login); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetUserDisabled flips the flag; disabling also ends every session.
func (u users) SetUserDisabled(ctx context.Context, id int64, disabled bool) error {
	tag, err := u.pool.Exec(ctx, `UPDATE users SET disabled_at = CASE WHEN $2 THEN now() ELSE NULL END WHERE id = $1`, id, disabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return core.ErrNotFound
	}
	if disabled {
		_, err = u.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, id)
	}
	return err
}

func (u users) AddProvider(ctx context.Context, p core.GitProvider) error {
	_, err := u.store.UpsertProvider(ctx, p)
	return err
}

func (u users) disabled(ctx context.Context, id int64) (bool, error) {
	var d bool
	err := u.pool.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM users WHERE id = $1`, id).Scan(&d)
	return d, err
}

// errSignInRefused is what auth reports for a disabled or not-yet-allowed user.
var errSignInRefused = errors.New("sign-in refused by the instance admin")

// authStore enforces the disabled flag and closed sign-up around the store
// auth uses, so sessions of a disabled user stop resolving everywhere
// (dashboard and proxy).
type authStore struct {
	*store.Store
	users users
	flags *flagFile
}

func (s authStore) UpsertUserFromProvider(ctx context.Context, providerID int64, login, name, email, avatar string) (core.User, error) {
	if !s.flags.openSignup() {
		var known, any bool
		err := s.users.pool.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM user_identities WHERE provider_id = $1 AND external_login = $2),
			EXISTS (SELECT 1 FROM users)`, providerID, login).Scan(&known, &any)
		if err != nil {
			return core.User{}, err
		}
		if any && !known {
			return core.User{}, errSignInRefused
		}
	}
	u, err := s.Store.UpsertUserFromProvider(ctx, providerID, login, name, email, avatar)
	if err != nil {
		return u, err
	}
	if d, err := s.users.disabled(ctx, u.ID); err != nil || d {
		return core.User{}, errors.Join(errSignInRefused, err)
	}
	return u, nil
}

func (s authStore) SessionByHash(ctx context.Context, hash []byte) (store.Session, core.User, error) {
	se, u, err := s.Store.SessionByHash(ctx, hash)
	if err != nil {
		return se, u, err
	}
	if d, err := s.users.disabled(ctx, u.ID); err != nil || d {
		return store.Session{}, core.User{}, core.ErrNotFound
	}
	return se, u, nil
}

// repos lists repositories over every Git connection of the user.
type repos struct {
	store interface {
		Connections(ctx context.Context, userID int64) ([]core.GitConnection, error)
	}
	conn func(ctx context.Context, userID, providerID int64) (core.GitConnection, error)
	host func(ctx context.Context, providerID int64) (core.GitHost, error)
}

func (r repos) List(ctx context.Context, u core.User, query string) ([]web.RepoInfo, error) {
	conns, err := r.store.Connections(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	var out []web.RepoInfo
	var errs []error
	for _, c := range conns {
		list, err := withHost(ctx, r, u, c.ProviderID, func(h core.GitHost, c core.GitConnection) ([]core.Repo, error) {
			return h.ListRepos(ctx, c, query)
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, rp := range list {
			out = append(out, web.RepoInfo{ProviderID: c.ProviderID, FullName: rp.FullName, DefaultBranch: rp.DefaultBranch,
				Private: rp.Private, UpdatedAt: rp.UpdatedAt})
		}
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

func (r repos) Branches(ctx context.Context, u core.User, providerID int64, fullName string) ([]string, error) {
	return withHost(ctx, r, u, providerID, func(h core.GitHost, c core.GitConnection) ([]string, error) {
		return h.Branches(ctx, c, fullName)
	})
}

// withHost runs fn with a fresh connection token and the provider's host.
func withHost[T any](ctx context.Context, r repos, u core.User, providerID int64, fn func(core.GitHost, core.GitConnection) (T, error)) (T, error) {
	var zero T
	c, err := r.conn(ctx, u.ID, providerID)
	if err != nil {
		return zero, err
	}
	h, err := r.host(ctx, providerID)
	if err != nil {
		return zero, err
	}
	return fn(h, c)
}

// runtimeInfo fills the Lifecycle tab from the stored config, the latest
// build and the agent's hook reports.
type runtimeInfo struct {
	store interface {
		Config(ctx context.Context, workspaceID int64) ([]byte, []byte, string, error)
		LatestBuild(ctx context.Context, workspaceID int64) (core.Build, error)
	}
	agentHooks func(id int64) []core.Hook
}

func (r runtimeInfo) Hooks(ctx context.Context, id int64) ([]web.HookRun, error) {
	var cfg workspace.Resolved
	if raw, _, _, err := r.store.Config(ctx, id); err == nil {
		json.Unmarshal(raw, &cfg)
	} else if !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	b, err := r.store.LatestBuild(ctx, id)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	var reported []core.Hook
	if r.agentHooks != nil {
		reported = r.agentHooks(id)
	}
	return hookRuns(cfg, b, reported), nil
}

// Usage needs per-container stats the engine does not expose yet.
func (r runtimeInfo) Usage(context.Context, int64) (web.Usage, error) {
	return web.Usage{}, errors.New("usage not available")
}

// hookRuns derives each hook's status: the build runs onCreate and
// postCreate as steps; postStart runs on every start; agent reports win.
func hookRuns(cfg workspace.Resolved, b core.Build, reported []core.Hook) []web.HookRun {
	stepIdx := func(s string) int { return slices.Index(core.BuildSteps, s) }
	cur := stepIdx(b.Step)
	out := []web.HookRun{
		{Name: "onCreateCommand", Command: cfg.OnCreateCommand},
		{Name: "postCreateCommand", Command: cfg.PostCreateCommand},
		{Name: "postStartCommand", Command: cfg.PostStartCommand},
	}
	for i := range out {
		h := &out[i]
		idx := stepIdx(h.Name)
		if h.Name == "postStartCommand" {
			idx = stepIdx("ready")
		}
		switch {
		case h.Command == "":
			h.Status = "skipped"
		case b.ID == 0 || cur < idx:
			h.Status = "pending"
		case cur > idx || b.Status == "succeeded":
			h.Status = "ok"
		case b.Status == "running":
			h.Status = "running"
		default:
			h.Status = "failed"
		}
		for _, r := range reported {
			if r.Name == h.Name && r.Status != "" {
				h.Status = r.Status
			}
		}
	}
	return out
}
