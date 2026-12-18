package migrations_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"

	"webforge/internal/store/storetest"
	"webforge/migrations"
)

func TestUpCreatesEveryTableAndIsIdempotent(t *testing.T) {
	pool := storetest.Pool(t)
	ctx := context.Background()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()

	for range 2 {
		if err := migrations.Up(ctx, db); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := pool.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		got = append(got, n)
	}
	want := []string{"users", "git_providers", "user_identities", "git_connections", "workspaces",
		"workspace_configs", "builds", "ports", "secrets", "user_settings", "events", "sessions", "admin_config"}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("missing table %s (have %v)", w, got)
		}
	}
}

// Instance admins can disable a user (Admin → Users); auth refuses them.
func TestUsersHaveDisabledAt(t *testing.T) {
	pool := storetest.Migrated(t)
	var n int
	err := pool.QueryRow(context.Background(), `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'users' AND column_name = 'disabled_at'`).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("users.disabled_at: n=%d err=%v", n, err)
	}
}
