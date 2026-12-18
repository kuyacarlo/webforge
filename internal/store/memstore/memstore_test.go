package memstore

import (
	"context"
	"errors"
	"testing"

	"webforge/internal/core"
)

var _ core.Store = (*Store)(nil)

func TestFirstUserBecomesAdmin(t *testing.T) {
	ctx := context.Background()
	s := New()
	p := s.AddProvider(core.GitProvider{Kind: core.ProviderGitHub, BaseURL: "https://github.com"})
	a, err := s.UpsertUserFromProvider(ctx, p.ID, "kuya-carlo", "kuya-carlo", "k@example.com", "")
	if err != nil || !a.IsAdmin {
		t.Fatalf("first user: %+v %v, want admin", a, err)
	}
	b, _ := s.UpsertUserFromProvider(ctx, p.ID, "mara", "mara", "m@example.com", "")
	if b.IsAdmin {
		t.Fatal("second user must not be admin")
	}
	again, _ := s.UpsertUserFromProvider(ctx, p.ID, "kuya-carlo", "Kuya Carlo", "k@example.com", "")
	if again.ID != a.ID || again.DisplayName != "Kuya Carlo" {
		t.Fatalf("upsert should update the same user, got %+v", again)
	}
	if conns, _ := s.Connections(ctx, a.ID); len(conns) != 1 || conns[0].ExternalLogin != "kuya-carlo" {
		t.Fatalf("connection not recorded: %+v", conns)
	}
}

func TestWorkspaceLifecycle(t *testing.T) {
	ctx := context.Background()
	s := New()
	w, err := s.CreateWorkspace(ctx, core.Workspace{Name: "para-po", OwnerID: 1, State: core.StatePending})
	if err != nil || w.ID == 0 {
		t.Fatalf("create: %+v %v", w, err)
	}
	if _, err := s.CreateWorkspace(ctx, core.Workspace{Name: "para-po", OwnerID: 2}); err == nil {
		t.Fatal("duplicate name should fail")
	}
	if err := s.SetState(ctx, w.ID, core.StatePending, core.StateRunning); !errors.Is(err, core.ErrIllegalTransition) {
		t.Fatalf("pending->running = %v, want ErrIllegalTransition", err)
	}
	if err := s.SetState(ctx, w.ID, core.StateRunning, core.StateStopping); !errors.Is(err, core.ErrIllegalTransition) {
		t.Fatalf("stale from-state = %v, want ErrIllegalTransition", err)
	}
	if err := s.SetState(ctx, w.ID, core.StatePending, core.StateBuilding); err != nil {
		t.Fatal(err)
	}
	got, _ := s.WorkspaceByName(ctx, "para-po")
	if got.State != core.StateBuilding {
		t.Fatalf("state = %s", got.State)
	}
	s.CreateWorkspace(ctx, core.Workspace{Name: "other", OwnerID: 2})
	if mine, _ := s.Workspaces(ctx, 1); len(mine) != 1 {
		t.Fatalf("owner filter: %d", len(mine))
	}
	if all, _ := s.Workspaces(ctx, 0); len(all) != 2 {
		t.Fatalf("all: %d", len(all))
	}
	if err := s.DeleteWorkspace(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Workspace(ctx, w.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestPortsEventsSecretsSettings(t *testing.T) {
	ctx := context.Background()
	s := New()
	s.UpsertPort(ctx, core.Port{WorkspaceID: 1, Port: 8080, Visibility: core.VisPrivate})
	s.UpsertPort(ctx, core.Port{WorkspaceID: 1, Port: 3000, Label: "Web app", Visibility: core.VisPrivate})
	s.UpsertPort(ctx, core.Port{WorkspaceID: 1, Port: 3000, Label: "Web", Visibility: core.VisPrivate})
	if err := s.SetPortVisibility(ctx, 1, 3000, core.VisOrg); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPortVisibility(ctx, 1, 9999, core.VisOrg); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown port: %v", err)
	}
	ports, _ := s.Ports(ctx, 1)
	if len(ports) != 2 || ports[0].Port != 3000 || ports[0].Visibility != core.VisOrg || ports[0].Label != "Web" {
		t.Fatalf("ports: %+v", ports)
	}

	for _, m := range []string{"a", "b", "c"} {
		s.AddEvent(ctx, core.Event{WorkspaceID: 1, Message: m})
	}
	ev, _ := s.Events(ctx, 1, 2)
	if len(ev) != 2 || ev[0].Message != "c" {
		t.Fatalf("events newest first, limited: %+v", ev)
	}

	s.PutSecret(ctx, core.Secret{UserID: 1, Name: "NPM_TOKEN", Value: "x"})
	sec, _ := s.Secrets(ctx, 1)
	if len(sec) != 1 || sec[0].ID == 0 {
		t.Fatalf("secrets: %+v", sec)
	}
	sec[0].Value = "y"
	s.PutSecret(ctx, sec[0])
	if again, _ := s.Secrets(ctx, 1); len(again) != 1 || again[0].Value != "y" {
		t.Fatalf("replace: %+v", again)
	}
	if err := s.DeleteSecret(ctx, 2, sec[0].ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("other user's secret: %v", err)
	}
	s.DeleteSecret(ctx, 1, sec[0].ID)
	if again, _ := s.Secrets(ctx, 1); len(again) != 0 {
		t.Fatal("secret not deleted")
	}

	if st, _ := s.Settings(ctx, 7); st.UserID != 7 || st.IdleMinutes != 30 {
		t.Fatalf("default settings: %+v", st)
	}
	s.SaveSettings(ctx, core.UserSettings{UserID: 7, DotfilesRepo: "x/dotfiles", IdleMinutes: 15})
	if st, _ := s.Settings(ctx, 7); st.DotfilesRepo != "x/dotfiles" {
		t.Fatalf("settings: %+v", st)
	}
}

func TestBuildsConfigAdmin(t *testing.T) {
	ctx := context.Background()
	s := New()
	if _, err := s.LatestBuild(ctx, 1); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("no builds: %v", err)
	}
	b1, _ := s.CreateBuild(ctx, core.Build{WorkspaceID: 1, Status: "succeeded"})
	b2, _ := s.CreateBuild(ctx, core.Build{WorkspaceID: 1, Status: "running"})
	b2.Step = "build image"
	s.UpdateBuild(ctx, b2)
	if got, _ := s.LatestBuild(ctx, 1); got.ID != b2.ID || got.Step != "build image" || b1.ID == b2.ID {
		t.Fatalf("latest: %+v", got)
	}

	s.SaveConfig(ctx, 1, []byte(`{"image":"x"}`), []byte(`{"image":"repo"}`), ".devcontainer/devcontainer.json")
	r, src, path, err := s.Config(ctx, 1)
	if err != nil || string(r) != `{"image":"x"}` || string(src) != `{"image":"repo"}` || path == "" {
		t.Fatalf("config: %s %s %s %v", r, src, path, err)
	}

	s.SaveAdminConfig(ctx, "defaults: {}\n")
	if y, _ := s.AdminConfig(ctx); y != "defaults: {}\n" {
		t.Fatalf("admin config: %q", y)
	}
}

func TestUserAdminExtras(t *testing.T) {
	ctx := context.Background()
	s := New()
	p := s.AddProvider(core.GitProvider{Kind: core.ProviderForgejo, BaseURL: "https://codeberg.org"})
	u, _ := s.UpsertUserFromProvider(ctx, p.ID, "aya", "aya.m", "", "")
	if err := s.SetUserDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	users, _ := s.Users(ctx)
	if len(users) != 1 || !users[0].Disabled {
		t.Fatalf("users: %+v", users)
	}
	if err := s.SetUserDisabled(ctx, 99, true); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
}
