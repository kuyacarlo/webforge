package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"webforge/internal/core"
)

const wsCols = `id, name, owner_id, provider_id, repo_full_name, branch, commit_sha, machine_size,
	state, container_id, volume_name, last_active_at, created_at`

func scanWorkspace(row pgx.Row) (core.Workspace, error) {
	var w core.Workspace
	err := row.Scan(&w.ID, &w.Name, &w.OwnerID, &w.ProviderID, &w.RepoFullName, &w.Branch, &w.CommitSHA,
		&w.MachineSize, &w.State, &w.ContainerID, &w.VolumeName, &w.LastActiveAt, &w.CreatedAt)
	return w, notFound(err)
}

// CreateWorkspace inserts a workspace; an empty State starts it at pending.
func (s *Store) CreateWorkspace(ctx context.Context, w core.Workspace) (core.Workspace, error) {
	if w.State == "" {
		w.State = core.StatePending
	}
	return scanWorkspace(s.pool.QueryRow(ctx, `INSERT INTO workspaces
		(name, owner_id, provider_id, repo_full_name, branch, commit_sha, machine_size, state, container_id, volume_name)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+wsCols,
		w.Name, w.OwnerID, w.ProviderID, w.RepoFullName, w.Branch, w.CommitSHA, w.MachineSize, w.State, w.ContainerID, w.VolumeName))
}

func (s *Store) Workspace(ctx context.Context, id int64) (core.Workspace, error) {
	return scanWorkspace(s.pool.QueryRow(ctx, `SELECT `+wsCols+` FROM workspaces WHERE id = $1`, id))
}

func (s *Store) WorkspaceByName(ctx context.Context, name string) (core.Workspace, error) {
	return scanWorkspace(s.pool.QueryRow(ctx, `SELECT `+wsCols+` FROM workspaces WHERE name = $1`, name))
}

// Workspaces lists newest first; ownerID 0 lists every workspace (admin).
func (s *Store) Workspaces(ctx context.Context, ownerID int64) ([]core.Workspace, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+wsCols+` FROM workspaces WHERE $1 = 0 OR owner_id = $1 ORDER BY created_at DESC, id DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// SetState is an atomic compare-and-set: it moves from -> to only if the edge
// is legal and the row is still in from. Otherwise ErrIllegalTransition.
func (s *Store) SetState(ctx context.Context, id int64, from, to core.State) error {
	if !core.CanTransition(from, to) {
		return fmt.Errorf("%w: %s -> %s", core.ErrIllegalTransition, from, to)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE workspaces SET state = $3 WHERE id = $1 AND state = $2`, id, from, to)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var cur core.State
	if err := s.pool.QueryRow(ctx, `SELECT state FROM workspaces WHERE id = $1`, id).Scan(&cur); err != nil {
		return notFound(err)
	}
	return fmt.Errorf("%w: workspace is %s, not %s", core.ErrIllegalTransition, cur, from)
}

// UpdateWorkspace writes the mutable fields. State is deliberately excluded:
// it only changes through SetState so the transition guard cannot be skipped.
func (s *Store) UpdateWorkspace(ctx context.Context, w core.Workspace) error {
	tag, err := s.pool.Exec(ctx, `UPDATE workspaces SET name = $2, branch = $3, commit_sha = $4, machine_size = $5,
		container_id = $6, volume_name = $7 WHERE id = $1`,
		w.ID, w.Name, w.Branch, w.CommitSHA, w.MachineSize, w.ContainerID, w.VolumeName)
	return affected(tag.RowsAffected(), err)
}

func (s *Store) TouchActivity(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `UPDATE workspaces SET last_active_at = now() WHERE id = $1`, id)
	return affected(tag.RowsAffected(), err)
}

// DeleteWorkspace removes the row; configs, builds, ports and events cascade.
func (s *Store) DeleteWorkspace(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspaces WHERE id = $1`, id)
	return affected(tag.RowsAffected(), err)
}

func affected(n int64, err error) error {
	if err != nil {
		return err
	}
	if n == 0 {
		return core.ErrNotFound
	}
	return nil
}

// ---- Resolved config ----

func (s *Store) SaveConfig(ctx context.Context, workspaceID int64, resolvedJSON, sourcesJSON []byte, devcontainerPath string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO workspace_configs (workspace_id, resolved_json, sources_json, devcontainer_path)
		VALUES ($1, $2, $3, $4) ON CONFLICT (workspace_id) DO UPDATE SET
		resolved_json = EXCLUDED.resolved_json, sources_json = EXCLUDED.sources_json, devcontainer_path = EXCLUDED.devcontainer_path`,
		workspaceID, string(resolvedJSON), string(sourcesJSON), devcontainerPath)
	return err
}

func (s *Store) Config(ctx context.Context, workspaceID int64) ([]byte, []byte, string, error) {
	var res, src, path string
	err := s.pool.QueryRow(ctx, `SELECT resolved_json::text, sources_json::text, devcontainer_path
		FROM workspace_configs WHERE workspace_id = $1`, workspaceID).Scan(&res, &src, &path)
	if err != nil {
		return nil, nil, "", notFound(err)
	}
	return []byte(res), []byte(src), path, nil
}

// ---- Builds ----

const buildCols = `id, workspace_id, status, step, started_at, finished_at, log_ref`

func scanBuild(row pgx.Row) (core.Build, error) {
	var b core.Build
	err := row.Scan(&b.ID, &b.WorkspaceID, &b.Status, &b.Step, &b.StartedAt, &b.FinishedAt, &b.LogRef)
	return b, notFound(err)
}

func (s *Store) CreateBuild(ctx context.Context, b core.Build) (core.Build, error) {
	if b.StartedAt.IsZero() {
		b.StartedAt = time.Now()
	}
	return scanBuild(s.pool.QueryRow(ctx, `INSERT INTO builds (workspace_id, status, step, started_at, finished_at, log_ref)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+buildCols,
		b.WorkspaceID, b.Status, b.Step, b.StartedAt, b.FinishedAt, b.LogRef))
}

func (s *Store) UpdateBuild(ctx context.Context, b core.Build) error {
	tag, err := s.pool.Exec(ctx, `UPDATE builds SET status = $2, step = $3, finished_at = $4, log_ref = $5 WHERE id = $1`,
		b.ID, b.Status, b.Step, b.FinishedAt, b.LogRef)
	return affected(tag.RowsAffected(), err)
}

func (s *Store) LatestBuild(ctx context.Context, workspaceID int64) (core.Build, error) {
	return scanBuild(s.pool.QueryRow(ctx, `SELECT `+buildCols+` FROM builds WHERE workspace_id = $1
		ORDER BY started_at DESC, id DESC LIMIT 1`, workspaceID))
}

// ---- Ports ----

func (s *Store) Ports(ctx context.Context, workspaceID int64) ([]core.Port, error) {
	rows, err := s.pool.Query(ctx, `SELECT workspace_id, port, label, visibility, source FROM ports
		WHERE workspace_id = $1 ORDER BY port`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Port
	for rows.Next() {
		var p core.Port
		if err := rows.Scan(&p.WorkspaceID, &p.Port, &p.Label, &p.Visibility, &p.Source); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpsertPort records a port. Re-reporting an existing port keeps its
// visibility (changed only via SetPortVisibility) and keeps a non-empty label.
func (s *Store) UpsertPort(ctx context.Context, p core.Port) error {
	if p.Visibility == "" {
		p.Visibility = core.VisPrivate
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO ports (workspace_id, port, label, visibility, source) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (workspace_id, port) DO UPDATE SET
		label = COALESCE(NULLIF(EXCLUDED.label, ''), ports.label), source = EXCLUDED.source`,
		p.WorkspaceID, p.Port, p.Label, p.Visibility, p.Source)
	return err
}

func (s *Store) SetPortVisibility(ctx context.Context, workspaceID int64, port int, v core.Visibility) error {
	tag, err := s.pool.Exec(ctx, `UPDATE ports SET visibility = $3 WHERE workspace_id = $1 AND port = $2`, workspaceID, port, v)
	return affected(tag.RowsAffected(), err)
}

// ---- Events ----

func (s *Store) AddEvent(ctx context.Context, e core.Event) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO events (workspace_id, actor_id, kind, message) VALUES ($1, $2, $3, $4)`,
		e.WorkspaceID, e.ActorID, e.Kind, e.Message)
	return err
}

// Events returns the newest events first; limit <= 0 means 50.
func (s *Store) Events(ctx context.Context, workspaceID int64, limit int) ([]core.Event, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT id, workspace_id, actor_id, kind, message, created_at FROM events
		WHERE workspace_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Event
	for rows.Next() {
		var e core.Event
		if err := rows.Scan(&e.ID, &e.WorkspaceID, &e.ActorID, &e.Kind, &e.Message, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
