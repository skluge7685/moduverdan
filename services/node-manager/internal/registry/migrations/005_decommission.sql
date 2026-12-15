-- moduverdan:allow-breaking: widens nodes_state_check; the previous version never writes the added states, so it keeps working.
ALTER TABLE node_manager.nodes DROP CONSTRAINT nodes_state_check;
ALTER TABLE node_manager.nodes ADD CONSTRAINT nodes_state_check CHECK (state IN ('registered', 'approved', 'enrolling', 'ready', 'failed', 'decommissioning', 'decommissioned'));
