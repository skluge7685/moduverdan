-- moduverdan:allow-breaking: only widens nodes_state_check; the previous version writes only values that stay allowed
ALTER TABLE node_manager.nodes DROP CONSTRAINT nodes_state_check;
ALTER TABLE node_manager.nodes ADD CONSTRAINT nodes_state_check CHECK (state IN ('registered', 'approved', 'enrolling', 'ready', 'failed', 'decommissioning', 'decommissioned'));
