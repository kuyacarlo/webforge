-- +goose Up
-- An instance admin can disable a user; sign-in and existing sessions are refused.
ALTER TABLE users ADD COLUMN disabled_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE users DROP COLUMN disabled_at;
