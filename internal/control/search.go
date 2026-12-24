package control

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

type searchHit struct {
	Kind   string `json:"kind"`
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Owner  int64  `json:"owner,omitempty"`
	Detail string `json:"detail,omitempty"`
}

const ownSearch = `SELECT 'rule', r.id, r.name, r.user_id, COALESCE(t.port,NULLIF(r.tls_inbound_port,0),r.listen_port)::text
 FROM rules r LEFT JOIN node_tls_inbounds t ON t.id=r.tls_inbound_id
 WHERE r.user_id=$2 AND strpos(lower(concat_ws(' ',r.name,COALESCE(t.port,NULLIF(r.tls_inbound_port,0),r.listen_port),r.targets,r.sni_names)),lower($1::text))>0
 ORDER BY r.id DESC LIMIT 20`

const adminSearch = `
 (SELECT 'node', id, name, 0::bigint, public_address FROM nodes
 WHERE strpos(lower(concat_ws(' ',name,public_address)),lower($1::text))>0 ORDER BY id LIMIT 10)
 UNION ALL
 (SELECT 'user', id, username, 0::bigint, '' FROM users
 WHERE strpos(lower(username),lower($1::text))>0 ORDER BY id LIMIT 10)
 UNION ALL
 (SELECT 'rule', r.id, r.name, r.user_id, u.username FROM rules r JOIN users u ON u.id=r.user_id
 LEFT JOIN node_tls_inbounds t ON t.id=r.tls_inbound_id
 WHERE strpos(lower(concat_ws(' ',r.name,COALESCE(t.port,NULLIF(r.tls_inbound_port,0),r.listen_port),r.targets,r.sni_names)),lower($1::text))>0
 ORDER BY r.id DESC LIMIT 15)`

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query string `json:"query"`
		Admin bool   `json:"admin"`
	}
	if !decode(w, r, &in) {
		return
	}
	q := strings.TrimSpace(in.Query)
	if n := utf8.RuneCountInString(q); n < 2 || n > 100 || strings.ContainsRune(q, 0) {
		fail(w, 400, "请输入 2 到 100 个字符")
		return
	}
	sql, args := ownSearch, []any{q, current(r).ID}
	if in.Admin {
		if !admin(w, r) {
			return
		}
		sql, args = adminSearch, []any{q}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	rows, err := s.Pool.Query(ctx, sql, args...)
	if err != nil {
		s.dbError(w, err)
		return
	}
	defer rows.Close()
	hits := make([]searchHit, 0, 16)
	for rows.Next() {
		var h searchHit
		if err := rows.Scan(&h.Kind, &h.ID, &h.Name, &h.Owner, &h.Detail); err != nil {
			s.dbError(w, err)
			return
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		s.dbError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, hits)
}
