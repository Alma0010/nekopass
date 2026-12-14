package control

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
)

func (s *Server) saveTunnelGrants(w http.ResponseWriter, ctx context.Context, tx pgx.Tx, exit int64, v NodeInput, rotate bool) bool {
	// Older clients omit this field. Only an explicit empty list clears group grants.
	if groups := v.AllowedIngressGroupIDs; groups != nil {
		var count int
		if len(groups) > 1000 {
			fail(w, 400, "最多选择 1000 个入口组")
			return false
		}
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM node_groups WHERE id=ANY($1::bigint[])", groups).Scan(&count); err != nil {
			s.dbError(w, err)
			return false
		}
		if count != len(groups) {
			fail(w, 400, "入口组不存在或重复")
			return false
		}
		if _, err := tx.Exec(ctx, "DELETE FROM tunnel_ingress_groups WHERE egress_node_id=$1 AND NOT(group_id=ANY($2::bigint[]))", exit, groups); err != nil {
			s.dbError(w, err)
			return false
		}
		if _, err := tx.Exec(ctx, "INSERT INTO tunnel_ingress_groups SELECT $1,unnest($2::bigint[]) ON CONFLICT DO NOTHING", exit, groups); err != nil {
			s.dbError(w, err)
			return false
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE node_tunnel_links SET explicit_grant=false
 WHERE egress_node_id=$1 AND explicit_grant AND NOT(ingress_node_id=ANY($2::bigint[]))`, exit, v.AllowedIngressIDs); err != nil {
		s.dbError(w, err)
		return false
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_tunnel_links(ingress_node_id,egress_node_id,token)
 SELECT id,$1,token FROM unnest($2::bigint[],$3::text[]) AS input(id,token)
 ON CONFLICT(ingress_node_id,egress_node_id) DO UPDATE SET explicit_grant=true WHERE NOT node_tunnel_links.explicit_grant`, exit, v.AllowedIngressIDs, linkSecrets(len(v.AllowedIngressIDs))); err != nil {
		s.dbError(w, err)
		return false
	}
	return s.syncTunnelGrants(w, ctx, tx, exit, rotate)
}

func linkSecrets(n int) []string {
	tokens := make([]string, n)
	for i := range tokens {
		tokens[i] = Secret()
	}
	return tokens
}

// The rule transaction serializes membership and grant edits. Keep credentials
// stable when another group or an explicit grant still covers the same pair.
func (s *Server) syncTunnelGrants(w http.ResponseWriter, ctx context.Context, tx pgx.Tx, exit int64, rotate bool) bool {
	var conflict bool
	err := tx.QueryRow(ctx, `WITH removed AS (
 DELETE FROM node_tunnel_links l WHERE NOT explicit_grant AND NOT EXISTS
 (SELECT 1 FROM group_tunnel_links g WHERE g.ingress_node_id=l.ingress_node_id AND g.egress_node_id=l.egress_node_id)
 RETURNING ingress_node_id,egress_node_id)
 SELECT EXISTS(SELECT 1 FROM removed d JOIN rules r ON r.egress_node_id=d.egress_node_id
 JOIN rule_ingress_nodes ri ON ri.rule_id=r.id AND ri.node_id=d.ingress_node_id)`).Scan(&conflict)
	if err != nil {
		s.dbError(w, err)
		return false
	}
	if conflict {
		fail(w, 409, "已有规则使用即将移除的入口关联，请先修改规则")
		return false
	}
	rows, err := tx.Query(ctx, `SELECT g.ingress_node_id,g.egress_node_id FROM group_tunnel_links g
 LEFT JOIN node_tunnel_links l USING(ingress_node_id,egress_node_id) WHERE l.ingress_node_id IS NULL
 UNION ALL SELECT ingress_node_id,egress_node_id FROM node_tunnel_links WHERE $1 AND egress_node_id=$2`, rotate, exit)
	if err != nil {
		s.dbError(w, err)
		return false
	}
	defer rows.Close()
	var entries, exits []int64
	for rows.Next() {
		var a, b int64
		if err = rows.Scan(&a, &b); err != nil {
			s.dbError(w, err)
			return false
		}
		entries = append(entries, a)
		exits = append(exits, b)
	}
	if err = rows.Err(); err != nil {
		s.dbError(w, err)
		return false
	}
	if len(entries) > 0 {
		// Protocol changes must invalidate any credentials previously exposed in plaintext.
		_, err = tx.Exec(ctx, `INSERT INTO node_tunnel_links(ingress_node_id,egress_node_id,token,explicit_grant)
 SELECT a,b,t,false FROM unnest($1::bigint[],$2::bigint[],$3::text[]) AS input(a,b,t)
 ON CONFLICT(ingress_node_id,egress_node_id) DO UPDATE SET token=excluded.token`, entries, exits, linkSecrets(len(entries)))
		if err != nil {
			s.dbError(w, err)
			return false
		}
	}
	return true
}
