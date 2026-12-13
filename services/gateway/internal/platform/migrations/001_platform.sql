CREATE TABLE IF NOT EXISTS platform.sessions (
    token_hash BYTEA PRIMARY KEY,
    subject TEXT NOT NULL,
    email TEXT NOT NULL,
    display_name TEXT NOT NULL,
    roles TEXT[] NOT NULL DEFAULT '{}',
    permissions TEXT[] NOT NULL DEFAULT '{}',
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS sessions_expiry_idx
    ON platform.sessions (expires_at);

CREATE TABLE IF NOT EXISTS platform.modules (
    module_id TEXT PRIMARY KEY,
    version TEXT NOT NULL,
    status TEXT NOT NULL,
    manifest JSONB NOT NULL,
    granted_permissions TEXT[] NOT NULL DEFAULT '{}',
    frontend_url TEXT NOT NULL,
    installed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS platform.outbox (
    event_id TEXT PRIMARY KEY,
    subject TEXT NOT NULL,
    payload JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS outbox_pending_idx
    ON platform.outbox (created_at)
    WHERE published_at IS NULL;

