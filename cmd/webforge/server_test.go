package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webforge/internal/config"
	"webforge/internal/core"
)

type memAdmin struct {
	yml   string
	saves int
}

func (m *memAdmin) AdminConfig(context.Context) (string, error) {
	if m.yml == "" {
		return "", core.ErrNotFound
	}
	return m.yml, nil
}

func (m *memAdmin) SaveAdminConfig(_ context.Context, y string) error {
	m.yml = y
	m.saves++
	return nil
}

func TestSeedAdminConfig(t *testing.T) {
	ctx := context.Background()
	custom := filepath.Join(t.TempDir(), "webforge.yml")
	os.WriteFile(custom, []byte(testBase), 0o600)
	bad := filepath.Join(t.TempDir(), "bad.yml")
	os.WriteFile(bad, []byte("locked: {runArgs: maybe}\n"), 0o600)

	cases := []struct {
		name    string
		have    string
		path    string
		want    string // substring of the stored yml
		saves   int
		wantErr bool
	}{
		{"first boot uses the built-in default", "", "", "webforge/base:bookworm", 1, false},
		{"first boot uses WEBFORGE_CONFIG", "", custom, "example/base:1", 1, false},
		{"later boots keep the admin's edit", "edited: true", custom, "edited: true", 0, false},
		{"invalid file is refused", "", bad, "", 0, true},
		{"missing file is refused", "", filepath.Join(t.TempDir(), "nope.yml"), "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &memAdmin{yml: tc.have}
			err := seedAdminConfig(ctx, m, tc.path)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if m.saves != tc.saves || !strings.Contains(m.yml, tc.want) {
				t.Fatalf("saves=%d yml=%q", m.saves, m.yml)
			}
		})
	}
	if _, err := config.ParseBase(defaultWebforgeYML); err != nil {
		t.Fatalf("built-in default does not parse: %v", err)
	}
}

func TestPortPolicy(t *testing.T) {
	ctx := context.Background()
	pol := portPolicy(staticBase(t)) // max: org
	for v, ok := range map[core.Visibility]bool{core.VisPrivate: true, core.VisOrg: true, core.VisPublic: false} {
		err := pol(ctx, core.Workspace{}, v)
		if (err == nil) != ok || (err != nil && !errors.Is(err, core.ErrForbidden)) {
			t.Fatalf("%s: %v", v, err)
		}
	}
	broken := func(context.Context) (*config.Base, error) { return nil, errors.New("no config") }
	if maxVisibility(ctx, broken) != core.VisPrivate {
		t.Fatal("unreadable config must fall back to private")
	}
}
