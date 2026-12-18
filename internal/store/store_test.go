package store_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"webforge/internal/core"
	"webforge/internal/secretbox"
	"webforge/internal/store"
	"webforge/internal/store/storetest"
)

var ctx = context.Background()

func newStore(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	pool := storetest.Migrated(t)
	key := make([]byte, secretbox.KeySize)
	rand.Read(key)
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return store.New(pool, box), pool
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func seedProvider(t *testing.T, s *store.Store) core.GitProvider {
	t.Helper()
	return must[core.GitProvider](t)(s.UpsertProvider(ctx, core.GitProvider{
		Kind: core.ProviderGitHub, BaseURL: "https://github.com", OAuthClientID: "cid", OAuthClientSecret: "client-secret-xyz",
	}))
}

func seedUser(t *testing.T, s *store.Store, p core.GitProvider, login string) core.User {
	t.Helper()
	return must[core.User](t)(s.UpsertUserFromProvider(ctx, p.ID, login, "Name "+login, login+"@example.com", "https://a/"+login))
}

// rawContains reports whether any bytea/text in the query result contains needle.
func rawContains(t *testing.T, pool *pgxpool.Pool, query, needle string) bool {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(ctx, query).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return bytes.Contains(raw, []byte(needle))
}

func TestProvidersEncryptClientSecret(t *testing.T) {
	s, pool := newStore(t)
	p := seedProvider(t, s)
	if p.ID == 0 {
		t.Fatal("no id")
	}
	if rawContains(t, pool, `SELECT oauth_client_secret FROM git_providers`, "client-secret-xyz") {
		t.Fatal("client secret stored in plaintext")
	}
	got := must[core.GitProvider](t)(s.ProviderByID(ctx, p.ID))
	if got.OAuthClientSecret != "client-secret-xyz" || got.Kind != core.ProviderGitHub {
		t.Fatalf("got %+v", got.Kind)
	}
	// Upsert again on (kind, base_url) updates in place.
	p2 := must[core.GitProvider](t)(s.UpsertProvider(ctx, core.GitProvider{
		Kind: core.ProviderGitHub, BaseURL: "https://github.com", OAuthClientID: "cid2", OAuthClientSecret: "s2",
	}))
	if p2.ID != p.ID {
		t.Fatal("upsert created a second row")
	}
	list := must[[]core.GitProvider](t)(s.Providers(ctx))
	if len(list) != 1 || list[0].OAuthClientID != "cid2" || list[0].OAuthClientSecret != "s2" {
		t.Fatalf("providers = %d", len(list))
	}
	if _, err := s.ProviderByID(ctx, 999); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestFirstUserBecomesAdminAndUpsertIsStable(t *testing.T) {
	s, _ := newStore(t)
	p := seedProvider(t, s)
	a := seedUser(t, s, p, "alice")
	b := seedUser(t, s, p, "bob")
	if !a.IsAdmin || b.IsAdmin {
		t.Fatalf("admin flags: alice=%v bob=%v", a.IsAdmin, b.IsAdmin)
	}
	a2 := must[core.User](t)(s.UpsertUserFromProvider(ctx, p.ID, "alice", "Alice L", "new@example.com", "av2"))
	if a2.ID != a.ID || !a2.IsAdmin || a2.DisplayName != "Alice L" || a2.Email != "new@example.com" || a2.AvatarURL != "av2" {
		t.Fatalf("re-upsert = %+v", a2)
	}
	got := must[core.User](t)(s.UserByID(ctx, a.ID))
	if got.Email != "new@example.com" || got.CreatedAt.IsZero() {
		t.Fatalf("UserByID = %+v", got)
	}
	if _, err := s.UserByID(ctx, 12345); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestFirstAdminIsRaceSafe(t *testing.T) {
	s, pool := newStore(t)
	p := seedProvider(t, s)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Two goroutines per login also race on the identity row.
			_, err := s.UpsertUserFromProvider(ctx, p.ID, fmt.Sprintf("u%d", i/2), "n", "", "")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var admins, users int
	pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE is_admin), count(*) FROM users`).Scan(&admins, &users)
	if admins != 1 || users != 10 {
		t.Fatalf("admins=%d users=%d, want 1 and 10", admins, users)
	}
}

func TestConnectionsEncryptTokens(t *testing.T) {
	s, pool := newStore(t)
	p := seedProvider(t, s)
	u := seedUser(t, s, p, "alice")
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	c := core.GitConnection{UserID: u.ID, ProviderID: p.ID, ExternalLogin: "alice",
		AccessToken: "gho_access_abc", RefreshToken: "ghr_refresh_def", Scopes: []string{"repo", "read:org"}, ExpiresAt: exp}
	if err := s.SaveConnection(ctx, c); err != nil {
		t.Fatal(err)
	}
	if rawContains(t, pool, `SELECT access_token FROM git_connections`, "gho_access_abc") ||
		rawContains(t, pool, `SELECT refresh_token FROM git_connections`, "ghr_refresh_def") {
		t.Fatal("token stored in plaintext")
	}
	got := must[core.GitConnection](t)(s.Connection(ctx, u.ID, p.ID))
	if got.AccessToken != "gho_access_abc" || got.RefreshToken != "ghr_refresh_def" || len(got.Scopes) != 2 || !got.ExpiresAt.Equal(exp) || got.ID == 0 {
		t.Fatalf("connection mismatch: login=%s scopes=%v exp=%v", got.ExternalLogin, got.Scopes, got.ExpiresAt)
	}
	// Saving again replaces tokens; no refresh token and no expiry are allowed.
	c.AccessToken, c.RefreshToken, c.ExpiresAt = "gho_new", "", time.Time{}
	if err := s.SaveConnection(ctx, c); err != nil {
		t.Fatal(err)
	}
	all := must[[]core.GitConnection](t)(s.Connections(ctx, u.ID))
	if len(all) != 1 || all[0].AccessToken != "gho_new" || all[0].RefreshToken != "" || !all[0].ExpiresAt.IsZero() {
		t.Fatalf("after update: n=%d", len(all))
	}
	if _, err := s.Connection(ctx, u.ID+100, p.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}

func newWorkspace(t *testing.T, s *store.Store, owner core.User, p core.GitProvider, name string) core.Workspace {
	t.Helper()
	return must[core.Workspace](t)(s.CreateWorkspace(ctx, core.Workspace{
		Name: name, OwnerID: owner.ID, ProviderID: p.ID, RepoFullName: "acme/app", Branch: "main", MachineSize: "small",
	}))
}

func TestWorkspaceCRUD(t *testing.T) {
	s, _ := newStore(t)
	p := seedProvider(t, s)
	a, b := seedUser(t, s, p, "alice"), seedUser(t, s, p, "bob")
	w := newWorkspace(t, s, a, p, "acme-app")
	if w.ID == 0 || w.State != core.StatePending || w.CreatedAt.IsZero() || w.LastActiveAt.IsZero() {
		t.Fatalf("created = %+v", w)
	}
	newWorkspace(t, s, b, p, "bob-app")
	if _, err := s.CreateWorkspace(ctx, core.Workspace{Name: "acme-app", OwnerID: a.ID, ProviderID: p.ID, RepoFullName: "x/y"}); err == nil {
		t.Fatal("duplicate name accepted")
	}

	if got := must[core.Workspace](t)(s.WorkspaceByName(ctx, "acme-app")); got.ID != w.ID {
		t.Fatal("by name")
	}
	if _, err := s.WorkspaceByName(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if n := len(must[[]core.Workspace](t)(s.Workspaces(ctx, a.ID))); n != 1 {
		t.Fatalf("alice has %d", n)
	}
	if n := len(must[[]core.Workspace](t)(s.Workspaces(ctx, 0))); n != 2 {
		t.Fatalf("all = %d", n)
	}

	// UpdateWorkspace changes mutable fields but never the state.
	w.ContainerID, w.VolumeName, w.CommitSHA, w.State = "c1", "v1", "abc", core.StateRunning
	if err := s.UpdateWorkspace(ctx, w); err != nil {
		t.Fatal(err)
	}
	got := must[core.Workspace](t)(s.Workspace(ctx, w.ID))
	if got.ContainerID != "c1" || got.VolumeName != "v1" || got.CommitSHA != "abc" || got.State != core.StatePending {
		t.Fatalf("after update = %+v", got)
	}

	before := got.LastActiveAt
	time.Sleep(10 * time.Millisecond)
	if err := s.TouchActivity(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if got := must[core.Workspace](t)(s.Workspace(ctx, w.ID)); !got.LastActiveAt.After(before) {
		t.Fatal("TouchActivity did not advance last_active_at")
	}

	if err := s.DeleteWorkspace(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Workspace(ctx, w.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.DeleteWorkspace(ctx, w.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestSetStateIsGuardedCompareAndSet(t *testing.T) {
	s, _ := newStore(t)
	p := seedProvider(t, s)
	a := seedUser(t, s, p, "alice")
	w := newWorkspace(t, s, a, p, "ws1")

	if err := s.SetState(ctx, w.ID, core.StatePending, core.StateRunning); !errors.Is(err, core.ErrIllegalTransition) {
		t.Fatalf("illegal edge: %v", err)
	}
	if err := s.SetState(ctx, w.ID, core.StatePending, core.StateBuilding); err != nil {
		t.Fatal(err)
	}
	// Stale "from": legal edge, but the row is no longer pending.
	if err := s.SetState(ctx, w.ID, core.StatePending, core.StateBuilding); !errors.Is(err, core.ErrIllegalTransition) {
		t.Fatalf("stale from: %v", err)
	}
	if err := s.SetState(ctx, 999, core.StatePending, core.StateBuilding); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if got := must[core.Workspace](t)(s.Workspace(ctx, w.ID)); got.State != core.StateBuilding {
		t.Fatalf("state = %s", got.State)
	}

	// Concurrent callers racing the same edge: exactly one wins.
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.SetState(ctx, w.ID, core.StateBuilding, core.StateRunning) == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d winners", wins)
	}
}

func TestConfigBuildsPortsEvents(t *testing.T) {
	s, _ := newStore(t)
	p := seedProvider(t, s)
	a := seedUser(t, s, p, "alice")
	w := newWorkspace(t, s, a, p, "ws1")

	if _, _, _, err := s.Config(ctx, w.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	for _, img := range []string{"a", "b"} {
		if err := s.SaveConfig(ctx, w.ID, []byte(`{"image":"`+img+`"}`), []byte(`{"image":"repo"}`), ".devcontainer/devcontainer.json"); err != nil {
			t.Fatal(err)
		}
	}
	res, src, path, err := s.Config(ctx, w.ID)
	if err != nil || string(res) != `{"image": "b"}` && string(res) != `{"image":"b"}` || len(src) == 0 || path != ".devcontainer/devcontainer.json" {
		t.Fatalf("config = %s %s %s %v", res, src, path, err)
	}

	if _, err := s.LatestBuild(ctx, w.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	b1 := must[core.Build](t)(s.CreateBuild(ctx, core.Build{WorkspaceID: w.ID, Status: "running", Step: "clone"}))
	time.Sleep(5 * time.Millisecond)
	b2 := must[core.Build](t)(s.CreateBuild(ctx, core.Build{WorkspaceID: w.ID, Status: "running", Step: "clone"}))
	if b1.ID == 0 || b2.StartedAt.IsZero() {
		t.Fatal("build ids")
	}
	now := time.Now().Truncate(time.Microsecond)
	b2.Status, b2.Step, b2.FinishedAt, b2.LogRef = "succeeded", "ready", &now, "logs/2"
	if err := s.UpdateBuild(ctx, b2); err != nil {
		t.Fatal(err)
	}
	lb := must[core.Build](t)(s.LatestBuild(ctx, w.ID))
	if lb.ID != b2.ID || lb.Status != "succeeded" || lb.FinishedAt == nil || !lb.FinishedAt.Equal(now) || lb.LogRef != "logs/2" {
		t.Fatalf("latest = %+v", lb)
	}

	if err := s.UpsertPort(ctx, core.Port{WorkspaceID: w.ID, Port: 3000, Label: "web", Source: "forwardPorts"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPortVisibility(ctx, w.ID, 3000, core.VisOrg); err != nil {
		t.Fatal(err)
	}
	// The agent re-reporting the port must not reset the user's visibility.
	if err := s.UpsertPort(ctx, core.Port{WorkspaceID: w.ID, Port: 3000, Source: "agent"}); err != nil {
		t.Fatal(err)
	}
	s.UpsertPort(ctx, core.Port{WorkspaceID: w.ID, Port: 8080, Source: "agent"})
	ports := must[[]core.Port](t)(s.Ports(ctx, w.ID))
	if len(ports) != 2 || ports[0].Port != 3000 || ports[0].Visibility != core.VisOrg || ports[0].Label != "web" || ports[1].Visibility != core.VisPrivate {
		t.Fatalf("ports = %+v", ports)
	}
	if err := s.SetPortVisibility(ctx, w.ID, 9999, core.VisPublic); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}

	actor := a.ID
	for i := range 3 {
		if err := s.AddEvent(ctx, core.Event{WorkspaceID: w.ID, ActorID: &actor, Kind: "start", Message: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	s.AddEvent(ctx, core.Event{WorkspaceID: w.ID, Kind: "idle-stop", Message: "3"})
	ev := must[[]core.Event](t)(s.Events(ctx, w.ID, 2))
	if len(ev) != 2 || ev[0].Message != "3" || ev[0].ActorID != nil || ev[1].ActorID == nil || *ev[1].ActorID != a.ID {
		t.Fatalf("events = %+v", ev)
	}
}

func TestSettingsSecretsAdminConfig(t *testing.T) {
	s, pool := newStore(t)
	p := seedProvider(t, s)
	a, b := seedUser(t, s, p, "alice"), seedUser(t, s, p, "bob")

	st := must[core.UserSettings](t)(s.Settings(ctx, a.ID))
	if st.UserID != a.ID || st.DotfilesRepo != "" {
		t.Fatalf("default settings = %+v", st)
	}
	want := core.UserSettings{UserID: a.ID, DotfilesRepo: "alice/dotfiles", DotfilesInstall: "./install.sh", DefaultSize: "medium", IdleMinutes: 45}
	for range 2 {
		if err := s.SaveSettings(ctx, want); err != nil {
			t.Fatal(err)
		}
	}
	if got := must[core.UserSettings](t)(s.Settings(ctx, a.ID)); got != want {
		t.Fatalf("settings = %+v", got)
	}

	repo := "acme/app"
	if err := s.PutSecret(ctx, core.Secret{UserID: a.ID, Name: "NPM_TOKEN", Value: "npm_secret_1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSecret(ctx, core.Secret{UserID: a.ID, Name: "NPM_TOKEN", Value: "npm_secret_2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSecret(ctx, core.Secret{UserID: a.ID, Name: "NPM_TOKEN", Value: "scoped", ScopeRepo: &repo}); err != nil {
		t.Fatal(err)
	}
	if rawContains(t, pool, `SELECT string_agg(encode(value, 'escape'), ',') FROM secrets`, "npm_secret_2") {
		t.Fatal("secret stored in plaintext")
	}
	sec := must[[]core.Secret](t)(s.Secrets(ctx, a.ID))
	if len(sec) != 2 || sec[0].Value != "npm_secret_2" || sec[0].ScopeRepo != nil || sec[1].ScopeRepo == nil || *sec[1].ScopeRepo != repo {
		t.Fatalf("secrets n=%d", len(sec))
	}
	if err := s.DeleteSecret(ctx, b.ID, sec[0].ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("bob deleted alice's secret: %v", err)
	}
	if err := s.DeleteSecret(ctx, a.ID, sec[0].ID); err != nil {
		t.Fatal(err)
	}
	if n := len(must[[]core.Secret](t)(s.Secrets(ctx, a.ID))); n != 1 {
		t.Fatalf("after delete n=%d", n)
	}

	if _, err := s.AdminConfig(ctx); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	for _, y := range []string{"defaults: {}\n", "locked: {}\n"} {
		if err := s.SaveAdminConfig(ctx, y); err != nil {
			t.Fatal(err)
		}
	}
	if y := must[string](t)(s.AdminConfig(ctx)); y != "locked: {}\n" {
		t.Fatalf("yml = %q", y)
	}
}

func TestSessions(t *testing.T) {
	s, _ := newStore(t)
	p := seedProvider(t, s)
	a := seedUser(t, s, p, "alice")
	live := store.Session{IDHash: []byte("hash-live"), UserID: a.ID, CSRF: "csrf1", ExpiresAt: time.Now().Add(time.Hour)}
	dead := store.Session{IDHash: []byte("hash-dead"), UserID: a.ID, CSRF: "csrf2", ExpiresAt: time.Now().Add(-time.Minute)}
	for _, se := range []store.Session{live, dead} {
		if err := s.CreateSession(ctx, se); err != nil {
			t.Fatal(err)
		}
	}
	got, u, err := s.SessionByHash(ctx, live.IDHash)
	if err != nil || got.CSRF != "csrf1" || u.ID != a.ID || !u.IsAdmin {
		t.Fatalf("live session: %v", err)
	}
	if _, _, err := s.SessionByHash(ctx, dead.IDHash); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("expired session: %v", err)
	}
	if n := must[int64](t)(s.DeleteExpiredSessions(ctx)); n != 1 {
		t.Fatalf("purged %d", n)
	}
	if err := s.DeleteSession(ctx, live.IDHash); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionByHash(ctx, live.IDHash); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if fmt.Sprintf("%+v", live) == "" || bytes.Contains([]byte(fmt.Sprintf("%v %+v %#v", live, live, live)), []byte("csrf1")) {
		t.Fatal("Session formatting leaks the CSRF secret")
	}
}
