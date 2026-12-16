-- moduverdan:allow-breaking: drops nodes.zone; the previous version reads and writes this column, so it must be upgraded together with this migration.
ALTER TABLE node_manager.nodes DROP COLUMN zone;
