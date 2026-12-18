// Package store implements core.Store on Postgres with pgx/v5. OAuth tokens,
// client secrets and user secret values are sealed with secretbox before they
// are written and opened only on read.
package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"webforge/internal/core"
	"webforge/internal/secretbox"
)

type Store struct {
	pool *pgxpool.Pool
	box  *secretbox.Box
}

var _ core.Store = (*Store)(nil)

func New(pool *pgxpool.Pool, box *secretbox.Box) *Store { return &Store{pool: pool, box: box} }

// notFound maps pgx's no-rows error to core.ErrNotFound.
func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return core.ErrNotFound
	}
	return err
}

func (s *Store) seal(v string) ([]byte, error) { return s.box.SealString(v) }

func (s *Store) open(b []byte) (string, error) {
	if b == nil {
		return "", nil
	}
	return s.box.OpenString(b)
}

// ---- Users ----

const userCols = `u.id, u.display_name, u.email, u.avatar_url, u.is_admin, u.created_at`

func scanUser(row pgx.Row) (core.User, error) {
	var u core.User
	err := row.Scan(&u.ID, &u.DisplayName, &u.Email, &u.AvatarURL, &u.IsAdmin, &u.CreatedAt)
	return u, notFound(err)
}

func (s *Store) UserByID(ctx context.Context, id int64) (core.User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users u WHERE u.id = $1`, id))
}

// usersLock serializes sign-up so "first user is admin" and the identity
// insert cannot race. It is an arbitrary constant advisory-lock key.
const usersLock = 0x5765_6246_7573

// UpsertUserFromProvider finds the user signed in as login on providerID,
// refreshing their profile, or creates one. The first user ever is admin.
func (s *Store) UpsertUserFromProvider(ctx context.Context, providerID int64, login, displayName, email, avatar string) (core.User, error) {
	var u core.User
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, usersLock); err != nil {
			return err
		}
		var id int64
		err := tx.QueryRow(ctx, `SELECT user_id FROM user_identities WHERE provider_id = $1 AND external_login = $2`,
			providerID, login).Scan(&id)
		switch {
		case err == nil:
			u, err = scanUser(tx.QueryRow(ctx, `UPDATE users u SET display_name = $2, email = $3, avatar_url = $4
				WHERE u.id = $1 RETURNING `+userCols, id, displayName, email, avatar))
			return err
		case errors.Is(err, pgx.ErrNoRows):
			u, err = scanUser(tx.QueryRow(ctx, `INSERT INTO users AS u (display_name, email, avatar_url, is_admin)
				VALUES ($1, $2, $3, NOT EXISTS (SELECT 1 FROM users)) RETURNING `+userCols, displayName, email, avatar))
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO user_identities (provider_id, external_login, user_id) VALUES ($1, $2, $3)`,
				providerID, login, u.ID)
			return err
		default:
			return err
		}
	})
	if err != nil {
		return core.User{}, fmt.Errorf("store: upsert user: %w", err)
	}
	return u, nil
}

// ---- Providers ----

const providerCols = `id, kind, base_url, oauth_client_id, oauth_client_secret`

func (s *Store) scanProvider(row pgx.Row) (core.GitProvider, error) {
	var p core.GitProvider
	var secret []byte
	if err := row.Scan(&p.ID, &p.Kind, &p.BaseURL, &p.OAuthClientID, &secret); err != nil {
		return p, notFound(err)
	}
	var err error
	p.OAuthClientSecret, err = s.open(secret)
	return p, err
}

// UpsertProvider creates or updates a provider keyed by (kind, base_url).
// Integration seeds providers from env with it; not part of core.Store.
func (s *Store) UpsertProvider(ctx context.Context, p core.GitProvider) (core.GitProvider, error) {
	sealed, err := s.seal(p.OAuthClientSecret)
	if err != nil {
		return p, err
	}
	return s.scanProvider(s.pool.QueryRow(ctx, `INSERT INTO git_providers (kind, base_url, oauth_client_id, oauth_client_secret)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (kind, base_url) DO UPDATE SET oauth_client_id = EXCLUDED.oauth_client_id, oauth_client_secret = EXCLUDED.oauth_client_secret
		RETURNING `+providerCols, p.Kind, p.BaseURL, p.OAuthClientID, sealed))
}

func (s *Store) Providers(ctx context.Context) ([]core.GitProvider, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+providerCols+` FROM git_providers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.GitProvider
	for rows.Next() {
		p, err := s.scanProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ProviderByID(ctx context.Context, id int64) (core.GitProvider, error) {
	return s.scanProvider(s.pool.QueryRow(ctx, `SELECT `+providerCols+` FROM git_providers WHERE id = $1`, id))
}

// ---- Connections ----

const connCols = `id, user_id, provider_id, external_login, access_token, refresh_token, scopes, expires_at`

func (s *Store) scanConn(row pgx.Row) (core.GitConnection, error) {
	var c core.GitConnection
	var access, refresh []byte
	var exp *time.Time
	if err := row.Scan(&c.ID, &c.UserID, &c.ProviderID, &c.ExternalLogin, &access, &refresh, &c.Scopes, &exp); err != nil {
		return c, notFound(err)
	}
	if exp != nil {
		c.ExpiresAt = *exp
	}
	var err error
	if c.AccessToken, err = s.open(access); err != nil {
		return c, err
	}
	c.RefreshToken, err = s.open(refresh)
	return c, err
}

// SaveConnection upserts the user's connection to a provider (one per pair).
func (s *Store) SaveConnection(ctx context.Context, c core.GitConnection) error {
	access, err := s.seal(c.AccessToken)
	if err != nil {
		return err
	}
	var refresh []byte
	if c.RefreshToken != "" {
		if refresh, err = s.seal(c.RefreshToken); err != nil {
			return err
		}
	}
	var exp *time.Time
	if !c.ExpiresAt.IsZero() {
		exp = &c.ExpiresAt
	}
	if c.Scopes == nil {
		c.Scopes = []string{}
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO git_connections (user_id, provider_id, external_login, access_token, refresh_token, scopes, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (user_id, provider_id) DO UPDATE SET external_login = EXCLUDED.external_login,
			access_token = EXCLUDED.access_token, refresh_token = EXCLUDED.refresh_token,
			scopes = EXCLUDED.scopes, expires_at = EXCLUDED.expires_at, updated_at = now()`,
		c.UserID, c.ProviderID, c.ExternalLogin, access, refresh, c.Scopes, exp)
	if err != nil {
		return fmt.Errorf("store: save connection: %w", err)
	}
	return nil
}

func (s *Store) Connection(ctx context.Context, userID, providerID int64) (core.GitConnection, error) {
	return s.scanConn(s.pool.QueryRow(ctx, `SELECT `+connCols+` FROM git_connections WHERE user_id = $1 AND provider_id = $2`, userID, providerID))
}

func (s *Store) Connections(ctx context.Context, userID int64) ([]core.GitConnection, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+connCols+` FROM git_connections WHERE user_id = $1 ORDER BY provider_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.GitConnection
	for rows.Next() {
		c, err := s.scanConn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- Sessions (used by internal/auth; not part of core.Store) ----

// Session is a dashboard session row. IDHash is SHA-256 of the cookie value.
type Session struct {
	IDHash    []byte
	UserID    int64
	CSRF      string
	ExpiresAt time.Time
}

// Format and LogValue keep the CSRF secret out of logs.
func (se Session) Format(f fmt.State, _ rune) {
	fmt.Fprintf(f, "store.Session{UserID:%d ExpiresAt:%s CSRF:REDACTED}", se.UserID, se.ExpiresAt.Format(time.RFC3339))
}

func (se Session) LogValue() slog.Value {
	return slog.GroupValue(slog.Int64("user_id", se.UserID), slog.Time("expires_at", se.ExpiresAt))
}

var _ fmt.Formatter = Session{}

func (s *Store) CreateSession(ctx context.Context, se Session) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO sessions (id_hash, user_id, csrf, expires_at) VALUES ($1, $2, $3, $4)`,
		se.IDHash, se.UserID, se.CSRF, se.ExpiresAt)
	return err
}

// SessionByHash returns a live session and its user, or core.ErrNotFound.
func (s *Store) SessionByHash(ctx context.Context, hash []byte) (Session, core.User, error) {
	se := Session{IDHash: hash}
	var u core.User
	err := s.pool.QueryRow(ctx, `SELECT s.user_id, s.csrf, s.expires_at, `+userCols+`
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.id_hash = $1 AND s.expires_at > now()`, hash).
		Scan(&se.UserID, &se.CSRF, &se.ExpiresAt, &u.ID, &u.DisplayName, &u.Email, &u.AvatarURL, &u.IsAdmin, &u.CreatedAt)
	return se, u, notFound(err)
}

func (s *Store) DeleteSession(ctx context.Context, hash []byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE id_hash = $1`, hash)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now()`)
	return tag.RowsAffected(), err
}
