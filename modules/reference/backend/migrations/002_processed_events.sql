CREATE TABLE IF NOT EXISTS reference.processed_events (
    event_id TEXT PRIMARY KEY,
    subject TEXT NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
