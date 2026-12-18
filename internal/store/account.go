package store

import (
	"context"

	"webforge/internal/core"
)

// Settings returns the user's settings, or zero-value defaults if never saved.
func (s *Store) Settings(ctx context.Context, userID int64) (core.UserSettings, error) {
	st := core.UserSettings{UserID: userID}
	err := s.pool.QueryRow(ctx, `SELECT dotfiles_repo, dotfiles_install, default_size, idle_minutes
		FROM user_settings WHERE user_id = $1`, userID).
		Scan(&st.DotfilesRepo, &st.DotfilesInstall, &st.DefaultSize, &st.IdleMinutes)
	if err = notFound(err); err == core.ErrNotFound {
		return st, nil
	}
	return st, err
}

func (s *Store) SaveSettings(ctx context.Context, st core.UserSettings) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO user_settings (user_id, dotfiles_repo, dotfiles_install, default_size, idle_minutes)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (user_id) DO UPDATE SET dotfiles_repo = EXCLUDED.dotfiles_repo,
		dotfiles_install = EXCLUDED.dotfiles_install, default_size = EXCLUDED.default_size, idle_minutes = EXCLUDED.idle_minutes`,
		st.UserID, st.DotfilesRepo, st.DotfilesInstall, st.DefaultSize, st.IdleMinutes)
	return err
}

// Secrets returns the user's secrets with values decrypted, unscoped first.
func (s *Store) Secrets(ctx context.Context, userID int64) ([]core.Secret, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, user_id, name, value, scope_repo FROM secrets
		WHERE user_id = $1 ORDER BY name, scope_repo NULLS FIRST`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Secret
	for rows.Next() {
		var sec core.Secret
		var sealed []byte
		if err := rows.Scan(&sec.ID, &sec.UserID, &sec.Name, &sealed, &sec.ScopeRepo); err != nil {
			return nil, err
		}
		if sec.Value, err = s.open(sealed); err != nil {
			return nil, err
		}
		out = append(out, sec)
	}
	return out, rows.Err()
}

// PutSecret upserts by (user, name, scope repo).
func (s *Store) PutSecret(ctx context.Context, sec core.Secret) error {
	sealed, err := s.seal(sec.Value)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO secrets (user_id, name, value, scope_repo) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, name, (COALESCE(scope_repo, ''))) DO UPDATE SET value = EXCLUDED.value`,
		sec.UserID, sec.Name, sealed, sec.ScopeRepo)
	return err
}

// DeleteSecret only deletes the user's own secret; anything else is ErrNotFound.
func (s *Store) DeleteSecret(ctx context.Context, userID, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM secrets WHERE id = $1 AND user_id = $2`, id, userID)
	return affected(tag.RowsAffected(), err)
}

// AdminConfig returns the saved webforge.yml, or ErrNotFound if never saved
// (callers then fall back to the built-in defaults).
func (s *Store) AdminConfig(ctx context.Context) (string, error) {
	var y string
	err := s.pool.QueryRow(ctx, `SELECT yml FROM admin_config WHERE id = 1`).Scan(&y)
	return y, notFound(err)
}

func (s *Store) SaveAdminConfig(ctx context.Context, yml string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO admin_config (id, yml) VALUES (1, $1)
		ON CONFLICT (id) DO UPDATE SET yml = EXCLUDED.yml, updated_at = now()`, yml)
	return err
}
