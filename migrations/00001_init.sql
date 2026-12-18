-- +goose Up
-- Core schema for the WebForge PoC. org_id columns are nullable placeholders
-- so multi-tenancy can be added later without rewriting tables.

CREATE TABLE users (
    id           BIGSERIAL PRIMARY KEY,
    org_id       BIGINT,
    display_name TEXT NOT NULL DEFAULT '',
    email        TEXT NOT NULL DEFAULT '',
    avatar_url   TEXT NOT NULL DEFAULT '',
    is_admin     BOOLEAN NOT NULL DEFAULT false,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE git_providers (
    id                  BIGSERIAL PRIMARY KEY,
    org_id              BIGINT,
    kind                TEXT NOT NULL CHECK (kind IN ('github', 'gitlab', 'forgejo', 'gitea')),
    base_url            TEXT NOT NULL,
    oauth_client_id     TEXT NOT NULL,
    oauth_client_secret BYTEA NOT NULL, -- secretbox sealed
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (kind, base_url)
);

-- Which provider account signs in as which user. Separate from git_connections
-- so a user row exists before any token is stored.
CREATE TABLE user_identities (
    provider_id    BIGINT NOT NULL REFERENCES git_providers(id) ON DELETE CASCADE,
    external_login TEXT NOT NULL,
    user_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (provider_id, external_login)
);

CREATE TABLE git_connections (
    id             BIGSERIAL PRIMARY KEY,
    user_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider_id    BIGINT NOT NULL REFERENCES git_providers(id) ON DELETE CASCADE,
    external_login TEXT NOT NULL,
    access_token   BYTEA NOT NULL, -- secretbox sealed
    refresh_token  BYTEA,          -- secretbox sealed, null when the host issues none
    scopes         TEXT[] NOT NULL DEFAULT '{}',
    expires_at     TIMESTAMPTZ,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, provider_id)
);

CREATE TABLE workspaces (
    id             BIGSERIAL PRIMARY KEY,
    org_id         BIGINT,
    owner_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name           TEXT NOT NULL UNIQUE,
    provider_id    BIGINT NOT NULL REFERENCES git_providers(id),
    repo_full_name TEXT NOT NULL,
    branch         TEXT NOT NULL DEFAULT '',
    commit_sha     TEXT NOT NULL DEFAULT '',
    machine_size   TEXT NOT NULL DEFAULT '',
    state          TEXT NOT NULL CHECK (state IN ('pending', 'building', 'running', 'stopping', 'stopped',
                                                  'starting', 'failed', 'deleting', 'deleted')),
    container_id   TEXT NOT NULL DEFAULT '',
    volume_name    TEXT NOT NULL DEFAULT '',
    last_active_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX workspaces_owner_idx ON workspaces (owner_id);

CREATE TABLE workspace_configs (
    workspace_id      BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    resolved_json     JSONB NOT NULL,
    sources_json      JSONB NOT NULL, -- field -> layer
    devcontainer_path TEXT NOT NULL DEFAULT ''
);

CREATE TABLE builds (
    id           BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    status       TEXT NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'canceled')),
    step         TEXT NOT NULL DEFAULT '',
    started_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at  TIMESTAMPTZ,
    log_ref      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX builds_workspace_idx ON builds (workspace_id, started_at DESC);

CREATE TABLE ports (
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    port         INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    label        TEXT NOT NULL DEFAULT '',
    visibility   TEXT NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'org', 'public')),
    source       TEXT NOT NULL CHECK (source IN ('forwardPorts', 'agent')),
    PRIMARY KEY (workspace_id, port)
);

CREATE TABLE secrets (
    id         BIGSERIAL PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    value      BYTEA NOT NULL, -- secretbox sealed
    scope_repo TEXT,           -- null = all repos
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX secrets_user_name_scope_idx ON secrets (user_id, name, (COALESCE(scope_repo, '')));

CREATE TABLE user_settings (
    user_id          BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    dotfiles_repo    TEXT NOT NULL DEFAULT '',
    dotfiles_install TEXT NOT NULL DEFAULT '',
    default_size     TEXT NOT NULL DEFAULT '',
    idle_minutes     INTEGER NOT NULL DEFAULT 0 -- 0 = platform default
);

CREATE TABLE events (
    id           BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    actor_id     BIGINT REFERENCES users(id) ON DELETE SET NULL,
    kind         TEXT NOT NULL,
    message      TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX events_workspace_idx ON events (workspace_id, created_at DESC, id DESC);

-- Dashboard sessions. Only the SHA-256 of the cookie value is stored.
CREATE TABLE sessions (
    id_hash    BYTEA PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    csrf       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX sessions_user_idx ON sessions (user_id);
CREATE INDEX sessions_expires_idx ON sessions (expires_at);

-- The admin's webforge.yml text. Exactly one row (id = 1) once saved.
CREATE TABLE admin_config (
    id         SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    yml        TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE admin_config;
DROP TABLE sessions;
DROP TABLE events;
DROP TABLE user_settings;
DROP TABLE secrets;
DROP TABLE ports;
DROP TABLE builds;
DROP TABLE workspace_configs;
DROP TABLE workspaces;
DROP TABLE git_connections;
DROP TABLE user_identities;
DROP TABLE git_providers;
DROP TABLE users;
