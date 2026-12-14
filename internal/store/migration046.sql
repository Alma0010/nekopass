ALTER TABLE node_tunnel_links ADD COLUMN explicit_grant boolean NOT NULL DEFAULT true;
CREATE TABLE tunnel_ingress_groups (
 egress_node_id bigint NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
 group_id bigint NOT NULL REFERENCES node_groups(id) ON DELETE CASCADE,
 PRIMARY KEY (egress_node_id,group_id)
);
CREATE INDEX tunnel_ingress_groups_group ON tunnel_ingress_groups(group_id);
CREATE VIEW group_tunnel_links AS
 SELECT DISTINCT m.node_id AS ingress_node_id, a.egress_node_id
 FROM tunnel_ingress_groups a
 JOIN node_groups g ON g.id=a.group_id AND g.enabled
 JOIN node_group_members m ON m.group_id=g.id AND m.role<>'disabled'
 JOIN nodes n ON n.id=m.node_id AND n.ingress_enabled
 WHERE m.node_id<>a.egress_node_id;
INSERT INTO schema_version VALUES(46);
