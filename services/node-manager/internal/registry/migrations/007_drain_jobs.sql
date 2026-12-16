CREATE TABLE node_manager.drain_jobs (
    id TEXT PRIMARY KEY CHECK (id ~ '^[0-9a-f]{32}$'),
    node_id TEXT NOT NULL REFERENCES node_manager.nodes(id),
    state TEXT NOT NULL CHECK (state IN ('running', 'completed', 'failed')),
    started_by TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);

CREATE INDEX drain_jobs_node_started_idx ON node_manager.drain_jobs(node_id, started_at DESC);
