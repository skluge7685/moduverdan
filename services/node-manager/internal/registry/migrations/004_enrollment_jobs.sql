-- moduverdan:allow-breaking: widens nodes_state_check; the previous version never writes the added states, so it keeps working.
ALTER TABLE node_manager.nodes DROP CONSTRAINT nodes_state_check;
ALTER TABLE node_manager.nodes ADD CONSTRAINT nodes_state_check CHECK (state IN ('registered', 'approved', 'enrolling', 'ready', 'failed'));

CREATE TABLE node_manager.enrollment_jobs (
    id TEXT PRIMARY KEY CHECK (id ~ '^[0-9a-f]{32}$'),
    node_id TEXT NOT NULL REFERENCES node_manager.nodes(id),
    state TEXT NOT NULL CHECK (state IN ('pending', 'preflight', 'bootstrapping', 'verifying', 'canary', 'ready', 'failed')),
    step TEXT NOT NULL DEFAULT '' CHECK (length(step) <= 64),
    reason TEXT NOT NULL DEFAULT '' CHECK (length(reason) <= 512),
    started_by TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- At most one job per node may be running; finished jobs are kept for audit.
CREATE UNIQUE INDEX enrollment_jobs_one_active_idx ON node_manager.enrollment_jobs(node_id)
    WHERE state NOT IN ('ready', 'failed');
