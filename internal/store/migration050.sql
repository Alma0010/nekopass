ALTER TABLE incremental_nodes
 ADD COLUMN generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
 ADD COLUMN last_sequence bigint NOT NULL DEFAULT 0 CHECK (last_sequence >= 0);
INSERT INTO schema_version VALUES(50);
