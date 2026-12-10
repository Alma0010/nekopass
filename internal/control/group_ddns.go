package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nekopass/nekopass/internal/ddns"
	pb "github.com/nekopass/nekopass/internal/protocol"
)

const groupDDNSProtocolVersion int32 = 39

func (s *Server) groupLockError(w http.ResponseWriter, err error) {
	var dbErr *pgconn.PgError
	if errors.As(err, &dbErr) && dbErr.Code == "55P03" {
		fail(w, http.StatusConflict, "节点组正在同步 DDNS，请稍后重试")
		return
	}
	s.dbError(w, err)
}

// groupDDNS returns credentials only through this administrator-only endpoint.
func (s *Server) groupDDNS(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	var name string
	if err := s.Pool.QueryRow(r.Context(), "SELECT name FROM node_groups WHERE id=$1", id).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, 404, "节点组不存在")
		} else {
			s.dbError(w, err)
		}
		return
	}
	cfg := ddns.DefaultConfig()
	cfg.UseForIngress, cfg.UseForEgress = false, false
	var raw, status []byte
	var generation int64
	var received *time.Time
	err := s.Pool.QueryRow(r.Context(), "SELECT config,generation,status,status_received_at FROM node_group_ddns WHERE group_id=$1", id).Scan(&raw, &generation, &status, &received)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.dbError(w, err)
		return
	}
	if len(raw) > 0 && json.Unmarshal(raw, &cfg) != nil {
		fail(w, 500, "节点组 DDNS 配置无法读取")
		return
	}
	var report map[string]any
	if len(status) > 0 && json.Unmarshal(status, &report) != nil {
		fail(w, 500, "节点组 DDNS 状态无法读取")
		return
	}
	if report == nil {
		report = map[string]any{}
	}
	rows, err := s.Pool.Query(r.Context(), `SELECT n.id,n.name,n.enabled,m.role,n.protocol_version,
 COALESCE(n.last_seen>now()-interval '12 seconds',false),COALESCE(o.ipv4,''),COALESCE(o.ipv6,''),COALESCE(o.checked_unix,0),
 COALESCE(b4.address,''),COALESCE(b6.address,'')
 FROM node_group_members m JOIN nodes n ON n.id=m.node_id
 LEFT JOIN node_group_ddns_ip o ON o.node_id=n.id
 LEFT JOIN node_group_ddns_binding b4 ON b4.group_id=m.group_id AND b4.node_id=n.id AND b4.family='A'
 LEFT JOIN node_group_ddns_binding b6 ON b6.group_id=m.group_id AND b6.node_id=n.id AND b6.family='AAAA'
 WHERE m.group_id=$1 ORDER BY n.id`, id)
	if err != nil {
		s.dbError(w, err)
		return
	}
	defer rows.Close()
	type member struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Enabled  bool   `json:"enabled"`
		Role     string `json:"role"`
		Protocol int32  `json:"protocol_version"`
		Online   bool   `json:"online"`
		IPv4     string `json:"ipv4"`
		IPv6     string `json:"ipv6"`
		Checked  int64  `json:"checked_unix"`
		Synced4  string `json:"synced_ipv4"`
		Synced6  string `json:"synced_ipv6"`
	}
	members := []member{}
	for rows.Next() {
		var m member
		if err = rows.Scan(&m.ID, &m.Name, &m.Enabled, &m.Role, &m.Protocol, &m.Online, &m.IPv4, &m.IPv6, &m.Checked, &m.Synced4, &m.Synced6); err != nil {
			s.dbError(w, err)
			return
		}
		members = append(members, m)
	}
	if err = rows.Err(); err != nil {
		s.dbError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"group_id": id, "group_name": name, "config": cfg, "generation": generation, "status": report, "status_received_at": received, "members": members, "minimum_protocol": groupDDNSProtocolVersion})
}

func (s *Server) saveGroupDDNS(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	cfg := ddns.DefaultConfig()
	cfg.UseForIngress, cfg.UseForEgress = false, false
	if !decode(w, r, &cfg) {
		return
	}
	if err := cfg.Normalize(); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if cfg.IPSource != ddns.IPSourceAPI {
		fail(w, 400, "节点组 DDNS 使用节点公网 IP 检测")
		return
	}
	// A group hostname must never be installed as each member's tunnel or public address.
	cfg.UseForIngress, cfg.UseForEgress = false, false
	ctx := r.Context()
	tx, err := s.ruleTx(ctx)
	if err != nil {
		s.dbError(w, err)
		return
	}
	defer tx.Rollback(ctx)
	var exists int64
	if err = tx.QueryRow(ctx, "SELECT id FROM node_groups WHERE id=$1 FOR UPDATE NOWAIT", id).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, 404, "节点组不存在")
		} else {
			s.groupLockError(w, err)
		}
		return
	}
	if cfg.Enabled {
		var conflict bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM node_ddns WHERE config->>'enabled'='true' AND lower(config->>'record_name')=$2
 UNION ALL SELECT 1 FROM node_group_ddns WHERE group_id<>$1 AND config->>'enabled'='true' AND lower(config->>'record_name')=$2)`, id, cfg.RecordName).Scan(&conflict)
		if err != nil {
			s.dbError(w, err)
			return
		}
		if conflict {
			fail(w, 409, "此域名已被其他启用的 DDNS 使用，请先关闭原配置")
			return
		}
	}
	var previous []byte
	err = tx.QueryRow(ctx, "SELECT config FROM node_group_ddns WHERE group_id=$1 FOR UPDATE", id).Scan(&previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.dbError(w, err)
		return
	}
	if len(previous) > 0 {
		old := ddns.DefaultConfig()
		if json.Unmarshal(previous, &old) != nil {
			fail(w, 500, "节点组 DDNS 配置无法读取")
			return
		}
		if old.RecordName != cfg.RecordName || old.ZoneID != cfg.ZoneID {
			if _, err = tx.Exec(ctx, "DELETE FROM node_group_ddns_binding WHERE group_id=$1", id); err != nil {
				s.dbError(w, err)
				return
			}
		}
	}
	data, _ := json.Marshal(cfg)
	state := "disabled"
	if cfg.Enabled {
		state = "pending"
	}
	var generation int64
	err = tx.QueryRow(ctx, `INSERT INTO node_group_ddns(group_id,config,generation,status,next_run_at)
 VALUES($1,$2,1,jsonb_build_object('state',$3::text),now())
 ON CONFLICT(group_id) DO UPDATE SET config=$2,generation=node_group_ddns.generation+1,
 status=jsonb_build_object('state',$3::text),status_received_at=NULL,next_run_at=now()
 RETURNING generation`, id, data, state).Scan(&generation)
	if err != nil {
		s.dbError(w, err)
		return
	}
	if err = finishRules(ctx, tx); err != nil {
		s.dbError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"generation": generation})
}

func (s *Server) runGroupDDNSNow(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	tag, err := s.Pool.Exec(r.Context(), `UPDATE node_group_ddns SET next_run_at=now()
 WHERE group_id=$1 AND config->>'enabled'='true'`, id)
	if err != nil {
		s.dbError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		fail(w, 409, "请先保存并启用节点组 DDNS")
		return
	}
	writeJSON(w, 200, map[string]bool{"queued": true})
}

func groupDDNSEnabled(ctx context.Context, tx pgx.Tx, node int64) (bool, error) {
	var enabled bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM node_group_members m
 JOIN node_groups g ON g.id=m.group_id AND g.enabled
 JOIN node_group_ddns d ON d.group_id=g.id AND d.config->>'enabled'='true'
 WHERE m.node_id=$1)`, node).Scan(&enabled)
	return enabled, err
}

// Accept observations independently of Telegram and of any single-node DDNS.
func acceptGroupDDNSIP(ctx context.Context, tx pgx.Tx, node int64, report *pb.PublicIPStatus, version int32) (bool, error) {
	if report == nil || version < groupDDNSProtocolVersion {
		return false, nil
	}
	enabled, err := groupDDNSEnabled(ctx, tx, node)
	if err != nil || !enabled {
		return false, err
	}
	if report.CheckedUnix <= 0 || report.CheckedUnix > time.Now().Add(5*time.Minute).Unix() {
		return false, nil // Ignore a bad observation without disconnecting the agent.
	}
	cfg := ddns.DefaultConfig()
	v4, v6 := report.Ipv4, report.Ipv6
	for _, v := range []struct {
		value *string
		v6    bool
	}{{&v4, false}, {&v6, true}} {
		if *v.value == "" {
			continue
		}
		a, e := netip.ParseAddr(*v.value)
		if e != nil || !cfg.AllowsAddress(a, v.v6) {
			return false, nil // Preserve the last valid binding.
		}
		*v.value = a.String()
	}
	if report.Ipv4 == "" && report.Ipv6 == "" {
		return false, nil
	}
	var old4, old6 string
	var checked int64
	err = tx.QueryRow(ctx, "SELECT ipv4,ipv6,checked_unix FROM node_group_ddns_ip WHERE node_id=$1 FOR UPDATE", node).Scan(&old4, &old6, &checked)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if checked >= report.CheckedUnix {
		return false, nil
	}
	if v4 == "" {
		v4 = old4
	}
	if v6 == "" {
		v6 = old6
	}
	_, err = tx.Exec(ctx, `INSERT INTO node_group_ddns_ip(node_id,ipv4,ipv6,checked_unix,ipv4_seen_at,ipv6_seen_at)
 VALUES($1,$2,$3,$4,CASE WHEN $5::boolean THEN now() END,CASE WHEN $6::boolean THEN now() END)
 ON CONFLICT(node_id) DO UPDATE SET ipv4=$2,ipv6=$3,checked_unix=$4,
 ipv4_seen_at=CASE WHEN $5::boolean THEN now() ELSE node_group_ddns_ip.ipv4_seen_at END,
 ipv6_seen_at=CASE WHEN $6::boolean THEN now() ELSE node_group_ddns_ip.ipv6_seen_at END`, node, v4, v6, report.CheckedUnix, report.Ipv4 != "", report.Ipv6 != "")
	if err != nil {
		return false, err
	}
	return old4 != v4 || old6 != v6, nil
}
