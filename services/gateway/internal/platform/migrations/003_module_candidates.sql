-- Verified bundles wait here for the administrator's approval. The stored
-- bytes are exactly what was verified; installation uses them, never a new download.
CREATE TABLE IF NOT EXISTS platform.module_candidates (
    id TEXT PRIMARY KEY,
    created_by TEXT NOT NULL,
    source TEXT NOT NULL,
    module_id TEXT NOT NULL,
    version TEXT NOT NULL,
    bundle_digest TEXT NOT NULL,
    bundle BYTEA NOT NULL,
    report JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS module_candidates_expires_idx ON platform.module_candidates (expires_at);

ALTER TABLE platform.modules ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT '';
ALTER TABLE platform.modules ADD COLUMN IF NOT EXISTS bundle_digest TEXT NOT NULL DEFAULT '';
