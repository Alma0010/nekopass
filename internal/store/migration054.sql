-- Keep the active lease and its last receipt across the panel upgrade.
CREATE TABLE machine_usage_cursors (
 node_id bigint NOT NULL REFERENCES incremental_nodes(node_id) ON DELETE CASCADE,
 instance_id text NOT NULL,
 generation bigint NOT NULL CHECK (generation > 0),
 last_sequence bigint NOT NULL DEFAULT 0 CHECK (last_sequence >= 0),
 PRIMARY KEY(node_id,instance_id),
 UNIQUE(node_id,generation)
);
INSERT INTO machine_usage_cursors(node_id,instance_id,generation,last_sequence)
 SELECT i.node_id,coalesce(n.instance_id,''),i.generation,i.last_sequence
 FROM incremental_nodes i JOIN nodes n ON n.id=i.node_id WHERE i.generation>0;
ALTER TABLE incremental_nodes DROP COLUMN last_sequence;
INSERT INTO schema_version VALUES(54);
