CREATE TABLE IF NOT EXISTS users (
    id         BIGSERIAL PRIMARY KEY,
    slug       TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT users_slug_format CHECK (slug ~ '^[a-z0-9][a-z0-9_-]{0,63}$')
);

CREATE TABLE IF NOT EXISTS workspace_locks (
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    lock_name   TEXT NOT NULL,
    holder_id   TEXT NOT NULL,
    acquired_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (user_id, lock_name)
);

CREATE INDEX IF NOT EXISTS idx_workspace_locks_expires_at
    ON workspace_locks (expires_at);
