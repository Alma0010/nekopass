CREATE TABLE node_group_ddns (
 group_id bigint PRIMARY KEY REFERENCES node_groups(id) ON DELETE CASCADE,
 config jsonb NOT NULL DEFAULT '{}',
 generation bigint NOT NULL DEFAULT 0,
 next_node_id bigint NOT NULL DEFAULT 0,
 status jsonb NOT NULL DEFAULT '{}',
 next_run_at timestamptz NOT NULL DEFAULT now(),
 status_received_at timestamptz
);
CREATE UNIQUE INDEX node_group_ddns_active_name ON node_group_ddns ((lower(config->>'record_name')))
 WHERE config->>'enabled'='true';
CREATE INDEX node_group_members_node_group ON node_group_members(node_id,group_id);
CREATE TABLE node_group_ddns_ip (
 node_id bigint PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
 ipv4 text NOT NULL DEFAULT '', ipv6 text NOT NULL DEFAULT '',
 checked_unix bigint NOT NULL DEFAULT 0,
 ipv4_seen_at timestamptz, ipv6_seen_at timestamptz
);
CREATE TABLE node_group_ddns_binding (
 group_id bigint NOT NULL REFERENCES node_group_ddns(group_id) ON DELETE CASCADE,
 node_id bigint NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
 family text NOT NULL CHECK(family IN ('A','AAAA')),
 address text NOT NULL, record_id text NOT NULL,
 PRIMARY KEY(group_id,node_id,family),
 FOREIGN KEY(group_id,node_id) REFERENCES node_group_members(group_id,node_id) ON DELETE CASCADE
);
INSERT INTO schema_version VALUES(45);
