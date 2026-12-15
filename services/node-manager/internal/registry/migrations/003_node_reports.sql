-- moduverdan:allow-breaking: widens nodes_state_check; the previous version never writes the added states, so it keeps working.
ALTER TABLE node_manager.nodes DROP CONSTRAINT nodes_state_check;
ALTER TABLE node_manager.nodes ADD CONSTRAINT nodes_state_check CHECK (state IN ('registered', 'approved'));

CREATE TABLE node_manager.node_reports (
    node_id TEXT PRIMARY KEY REFERENCES node_manager.nodes(id),
    report JSONB NOT NULL CHECK (jsonb_typeof(report) = 'object'),
    hostname TEXT NOT NULL DEFAULT '' CHECK (length(hostname) <= 253 AND hostname ~ '^[A-Za-z0-9.-]*$'),
    machine_id_digest TEXT NOT NULL DEFAULT '' CHECK (machine_id_digest ~ '^([0-9a-f]{64})?$'),
    observed_by TEXT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX node_reports_hostname_idx ON node_manager.node_reports(hostname) WHERE hostname <> '';
CREATE INDEX node_reports_machine_id_idx ON node_manager.node_reports(machine_id_digest) WHERE machine_id_digest <> '';

CREATE TABLE node_manager.node_approvals (
    node_id TEXT PRIMARY KEY REFERENCES node_manager.nodes(id),
    approved_by TEXT NOT NULL,
    approved_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    report_observed_at TIMESTAMPTZ NOT NULL
);
