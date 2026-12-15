CREATE TABLE node_manager.nodes (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    internal_address TEXT NOT NULL,
    external_address TEXT NOT NULL,
    ssh_port INTEGER NOT NULL CHECK (ssh_port BETWEEN 1 AND 65535),
    role TEXT NOT NULL CHECK (role IN ('agent', 'server')),
    zone TEXT NOT NULL,
    labels JSONB NOT NULL CHECK (jsonb_typeof(labels) = 'object'),
    state TEXT NOT NULL CHECK (state = 'registered'),
    created_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE node_manager.consumed_delegations (
    nonce TEXT PRIMARY KEY,
    consumed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE node_manager.audit_log (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    target TEXT NOT NULL,
    outcome TEXT NOT NULL
);

CREATE FUNCTION node_manager.audit_log_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'node audit log is append-only';
END
$$;

CREATE TRIGGER audit_log_no_update_delete
    BEFORE UPDATE OR DELETE ON node_manager.audit_log
    FOR EACH ROW EXECUTE FUNCTION node_manager.audit_log_append_only();
CREATE TRIGGER audit_log_no_truncate
    BEFORE TRUNCATE ON node_manager.audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION node_manager.audit_log_append_only();
