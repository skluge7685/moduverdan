CREATE TABLE node_manager.host_keys (
    node_id TEXT NOT NULL REFERENCES node_manager.nodes(id),
    address_type TEXT NOT NULL CHECK (address_type IN ('internal', 'external')),
    fingerprint TEXT NOT NULL,
    confirmed_by TEXT NOT NULL,
    confirmed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (node_id, address_type)
);

ALTER TABLE node_manager.audit_log
    ADD COLUMN details JSONB NOT NULL DEFAULT '{}'::jsonb;
