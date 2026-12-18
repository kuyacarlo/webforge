// Package memstore is an in-memory core.Store for UI development and unit
// tests. It is safe for concurrent use and keeps everything in maps guarded by
// one mutex; nothing is persisted.
package memstore

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"webforge/internal/core"
)

// UserRow is a user plus the admin-only disabled flag (not part of core.User).
type UserRow struct {
	User     core.User
	Disabled bool
}

type config struct {
	resolved, sources []byte
	path              string
}

type Store struct {
	mu          sync.Mutex
	nextID      int64
	users       map[int64]*UserRow
	providers   map[int64]core.GitProvider
	conns       map[[2]int64]core.GitConnection
	workspaces  map[int64]core.Workspace
	configs     map[int64]config
	builds      map[int64][]core.Build
	ports       map[int64]map[int]core.Port
	events      map[int64][]core.Event
	settings    map[int64]core.UserSettings
	secrets     map[int64]core.Secret
	adminConfig string
	now         func() time.Time
}

func New() *Store {
	return &Store{
		users:      map[int64]*UserRow{},
		providers:  map[int64]core.GitProvider{},
		conns:      map[[2]int64]core.GitConnection{},
		workspaces: map[int64]core.Workspace{},
		configs:    map[int64]config{},
		builds:     map[int64][]core.Build{},
		ports:      map[int64]map[int]core.Port{},
		events:     map[int64][]core.Event{},
		settings:   map[int64]core.UserSettings{},
		secrets:    map[int64]core.Secret{},
		now:        time.Now,
	}
}

func (s *Store) id() int64 { s.nextID++; return s.nextID }

// --- Users, providers, connections ---

func (s *Store) UserByID(_ context.Context, id int64) (core.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[id]; ok {
		return u.User, nil
	}
	return core.User{}, core.ErrNotFound
}

// UpsertUserFromProvider finds the user by (provider, login) connection or creates one.
func (s *Store) UpsertUserFromProvider(_ context.Context, providerID int64, login, displayName, email, avatar string) (core.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		if c.ProviderID == providerID && c.ExternalLogin == login {
			u := s.users[c.UserID]
			u.User.DisplayName, u.User.Email, u.User.AvatarURL = displayName, email, avatar
			return u.User, nil
		}
	}
	u := core.User{ID: s.id(), DisplayName: displayName, Email: email, AvatarURL: avatar, IsAdmin: len(s.users) == 0, CreatedAt: s.now()}
	s.users[u.ID] = &UserRow{User: u}
	s.conns[[2]int64{u.ID, providerID}] = core.GitConnection{ID: s.id(), UserID: u.ID, ProviderID: providerID, ExternalLogin: login}
	return u, nil
}

// Users lists every user with the disabled flag, oldest first (admin screen).
func (s *Store) Users(_ context.Context) ([]UserRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]UserRow, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User.ID < out[j].User.ID })
	return out, nil
}

func (s *Store) SetUserDisabled(_ context.Context, id int64, disabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return core.ErrNotFound
	}
	u.Disabled = disabled
	return nil
}

// AddProvider registers a Git provider and returns it with its new ID.
func (s *Store) AddProvider(p core.GitProvider) core.GitProvider {
	s.mu.Lock()
	defer s.mu.Unlock()
	p.ID = s.id()
	s.providers[p.ID] = p
	return p
}

func (s *Store) Providers(_ context.Context) ([]core.GitProvider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.GitProvider, 0, len(s.providers))
	for _, p := range s.providers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Store) ProviderByID(_ context.Context, id int64) (core.GitProvider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.providers[id]; ok {
		return p, nil
	}
	return core.GitProvider{}, core.ErrNotFound
}

func (s *Store) SaveConnection(_ context.Context, c core.GitConnection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]int64{c.UserID, c.ProviderID}
	if old, ok := s.conns[key]; ok && c.ID == 0 {
		c.ID = old.ID
	}
	if c.ID == 0 {
		c.ID = s.id()
	}
	s.conns[key] = c
	return nil
}

func (s *Store) Connection(_ context.Context, userID, providerID int64) (core.GitConnection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.conns[[2]int64{userID, providerID}]; ok {
		return c, nil
	}
	return core.GitConnection{}, core.ErrNotFound
}

func (s *Store) Connections(_ context.Context, userID int64) ([]core.GitConnection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.GitConnection
	for _, c := range s.conns {
		if c.UserID == userID {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// --- Workspaces ---

func (s *Store) CreateWorkspace(_ context.Context, w core.Workspace) (core.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.workspaces {
		if o.Name == w.Name {
			return core.Workspace{}, fmt.Errorf("workspace name %q already taken", w.Name)
		}
	}
	w.ID = s.id()
	if w.CreatedAt.IsZero() {
		w.CreatedAt = s.now()
	}
	if w.LastActiveAt.IsZero() {
		w.LastActiveAt = w.CreatedAt
	}
	if w.State == "" {
		w.State = core.StatePending
	}
	s.workspaces[w.ID] = w
	return w, nil
}

func (s *Store) Workspace(_ context.Context, id int64) (core.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.workspaces[id]; ok {
		return w, nil
	}
	return core.Workspace{}, core.ErrNotFound
}

func (s *Store) WorkspaceByName(_ context.Context, name string) (core.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.workspaces {
		if w.Name == name {
			return w, nil
		}
	}
	return core.Workspace{}, core.ErrNotFound
}

// Workspaces lists one owner's workspaces (0 = all), newest first.
func (s *Store) Workspaces(_ context.Context, ownerID int64) ([]core.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Workspace
	for _, w := range s.workspaces {
		if ownerID == 0 || w.OwnerID == ownerID {
			out = append(out, w)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Store) SetState(_ context.Context, id int64, from, to core.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workspaces[id]
	if !ok {
		return core.ErrNotFound
	}
	if w.State != from || !core.CanTransition(from, to) {
		return fmt.Errorf("%w: %s -> %s (current %s)", core.ErrIllegalTransition, from, to, w.State)
	}
	w.State = to
	s.workspaces[id] = w
	return nil
}

func (s *Store) UpdateWorkspace(_ context.Context, w core.Workspace) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[w.ID]; !ok {
		return core.ErrNotFound
	}
	s.workspaces[w.ID] = w
	return nil
}

func (s *Store) TouchActivity(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workspaces[id]
	if !ok {
		return core.ErrNotFound
	}
	w.LastActiveAt = s.now()
	s.workspaces[id] = w
	return nil
}

// DeleteWorkspace drops the workspace and everything hanging off it.
func (s *Store) DeleteWorkspace(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[id]; !ok {
		return core.ErrNotFound
	}
	delete(s.workspaces, id)
	delete(s.configs, id)
	delete(s.builds, id)
	delete(s.ports, id)
	delete(s.events, id)
	return nil
}

// --- Config and builds ---

func (s *Store) SaveConfig(_ context.Context, workspaceID int64, resolvedJSON, sourcesJSON []byte, devcontainerPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configs[workspaceID] = config{resolved: resolvedJSON, sources: sourcesJSON, path: devcontainerPath}
	return nil
}

func (s *Store) Config(_ context.Context, workspaceID int64) ([]byte, []byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.configs[workspaceID]
	if !ok {
		return nil, nil, "", core.ErrNotFound
	}
	return c.resolved, c.sources, c.path, nil
}

func (s *Store) CreateBuild(_ context.Context, b core.Build) (core.Build, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.ID = s.id()
	if b.StartedAt.IsZero() {
		b.StartedAt = s.now()
	}
	s.builds[b.WorkspaceID] = append(s.builds[b.WorkspaceID], b)
	return b, nil
}

func (s *Store) UpdateBuild(_ context.Context, b core.Build) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.builds[b.WorkspaceID]
	for i := range list {
		if list[i].ID == b.ID {
			list[i] = b
			return nil
		}
	}
	return core.ErrNotFound
}

func (s *Store) LatestBuild(_ context.Context, workspaceID int64) (core.Build, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.builds[workspaceID]
	if len(list) == 0 {
		return core.Build{}, core.ErrNotFound
	}
	return list[len(list)-1], nil
}

// --- Ports and events ---

func (s *Store) Ports(_ context.Context, workspaceID int64) ([]core.Port, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Port
	for _, p := range s.ports[workspaceID] {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out, nil
}

func (s *Store) UpsertPort(_ context.Context, p core.Port) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ports[p.WorkspaceID] == nil {
		s.ports[p.WorkspaceID] = map[int]core.Port{}
	}
	s.ports[p.WorkspaceID][p.Port] = p
	return nil
}

func (s *Store) SetPortVisibility(_ context.Context, workspaceID int64, port int, v core.Visibility) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.ports[workspaceID][port]
	if !ok {
		return core.ErrNotFound
	}
	p.Visibility = v
	s.ports[workspaceID][port] = p
	return nil
}

func (s *Store) AddEvent(_ context.Context, e core.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.ID = s.id()
	if e.CreatedAt.IsZero() {
		e.CreatedAt = s.now()
	}
	s.events[e.WorkspaceID] = append(s.events[e.WorkspaceID], e)
	return nil
}

// Events returns the newest events first, at most limit (0 = all).
func (s *Store) Events(_ context.Context, workspaceID int64, limit int) ([]core.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.events[workspaceID]
	out := make([]core.Event, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		out = append(out, list[i])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// --- Settings and secrets ---

func (s *Store) Settings(_ context.Context, userID int64) (core.UserSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.settings[userID]; ok {
		return st, nil
	}
	return core.UserSettings{UserID: userID, DefaultSize: "small", IdleMinutes: 30}, nil
}

func (s *Store) SaveSettings(_ context.Context, st core.UserSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[st.UserID] = st
	return nil
}

func (s *Store) Secrets(_ context.Context, userID int64) ([]core.Secret, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Secret
	for _, sec := range s.secrets {
		if sec.UserID == userID {
			out = append(out, sec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// PutSecret inserts (ID 0) or replaces a secret owned by the same user.
func (s *Store) PutSecret(_ context.Context, sec core.Secret) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec.ID == 0 {
		sec.ID = s.id()
	} else if old, ok := s.secrets[sec.ID]; !ok || old.UserID != sec.UserID {
		return core.ErrNotFound
	}
	s.secrets[sec.ID] = sec
	return nil
}

func (s *Store) DeleteSecret(_ context.Context, userID, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec, ok := s.secrets[id]; !ok || sec.UserID != userID {
		return core.ErrNotFound
	}
	delete(s.secrets, id)
	return nil
}

// --- Admin config ---

func (s *Store) AdminConfig(_ context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.adminConfig, nil
}

func (s *Store) SaveAdminConfig(_ context.Context, yml string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adminConfig = yml
	return nil
}
