package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nekopass/nekopass/internal/ddns"
)

type groupDDNSMember struct {
	id              int64
	enabled, online bool
	fresh4, fresh6  bool
	role            string
	protocol        int32
	ipv4, ipv6      string
	checked         int64
}

type groupDDNSBindingKey struct {
	node   int64
	family string
}

type groupDDNSResult struct {
	NodeID int64  `json:"node_id"`
	Family string `json:"family"`
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
}

func (s *Server) RunGroupDDNS(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case node := <-s.groupDDNSWake:
			// Wake is only an optimization. Persisted observations and the normal
			// interval remain sufficient after restart or a full wake queue.
			schedule, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := s.Pool.Exec(schedule, `UPDATE node_group_ddns SET next_run_at=LEAST(next_run_at,now())
 WHERE config->>'enabled'='true' AND group_id IN
 (SELECT m.group_id FROM node_group_members m JOIN node_groups g ON g.id=m.group_id AND g.enabled WHERE m.node_id=$1)`, node)
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Warn("group DDNS wake", "error", err)
			}
		}
		rows, err := s.Pool.Query(ctx, `SELECT d.group_id FROM node_group_ddns d JOIN node_groups g ON g.id=d.group_id
 WHERE d.config->>'enabled'='true' AND g.enabled AND d.next_run_at<=now() ORDER BY d.next_run_at,d.group_id LIMIT 20`)
		var ids []int64
		if err == nil {
			for rows.Next() {
				var id int64
				if err = rows.Scan(&id); err != nil {
					break
				}
				ids = append(ids, id)
			}
			if err == nil {
				err = rows.Err()
			}
			rows.Close()
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("group DDNS queue", "error", err)
		}
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			run, cancel := context.WithTimeout(ctx, 50*time.Second)
			client := ddns.NewClient()
			err = s.syncGroupDDNS(run, id, client)
			client.Close()
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Warn("group DDNS reconciliation", "group_id", id, "error", err)
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(10 * time.Second)
	}
}

// The group and configuration rows are locked for the whole reconciliation.
// Group edits take the same group-row lock, so no DNS operation races a
// membership/configuration change. Remote successes are retry-safe if a
// transaction fails before committing their bindings.
func (s *Server) syncGroupDDNS(ctx context.Context, groupID int64, client *ddns.Client) error {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var raw []byte
	var cursor int64
	started := time.Now()
	err = tx.QueryRow(ctx, `SELECT d.config,d.next_node_id FROM node_groups g JOIN node_group_ddns d ON d.group_id=g.id
 WHERE g.id=$1 AND g.enabled AND d.config->>'enabled'='true' AND d.next_run_at<=now()
 FOR UPDATE OF g,d SKIP LOCKED`, groupID).Scan(&raw, &cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	cfg := ddns.DefaultConfig()
	if err = json.Unmarshal(raw, &cfg); err != nil {
		return errors.New("节点组 DDNS 配置无效")
	}
	if err = cfg.Normalize(); err != nil {
		return errors.New("节点组 DDNS 配置无效")
	}
	if _, err = tx.Exec(ctx, "UPDATE node_group_ddns SET next_run_at=now()+make_interval(secs=>$2) WHERE group_id=$1", groupID, cfg.IntervalSeconds); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT n.id,n.enabled,m.role,n.protocol_version,
 COALESCE(n.last_seen>now()-interval '12 seconds',false),COALESCE(o.ipv4,''),COALESCE(o.ipv6,''),COALESCE(o.checked_unix,0),
 COALESCE(o.ipv4_seen_at>now()-interval '3 minutes',false),COALESCE(o.ipv6_seen_at>now()-interval '3 minutes',false)
 FROM node_group_members m JOIN nodes n ON n.id=m.node_id
 LEFT JOIN node_group_ddns_ip o ON o.node_id=n.id WHERE m.group_id=$1
 ORDER BY CASE WHEN n.id>$2 THEN 0 ELSE 1 END,n.id`, groupID, cursor)
	if err != nil {
		return err
	}
	var members []groupDDNSMember
	for rows.Next() {
		var m groupDDNSMember
		if err = rows.Scan(&m.id, &m.enabled, &m.role, &m.protocol, &m.online, &m.ipv4, &m.ipv6, &m.checked, &m.fresh4, &m.fresh6); err != nil {
			rows.Close()
			return err
		}
		members = append(members, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = tx.Query(ctx, "SELECT node_id,family,record_id,address FROM node_group_ddns_binding WHERE group_id=$1", groupID)
	if err != nil {
		return err
	}
	bindings := map[groupDDNSBindingKey]ddns.GroupBinding{}
	for rows.Next() {
		var k groupDDNSBindingKey
		var b ddns.GroupBinding
		if err = rows.Scan(&k.node, &k.family, &b.RecordID, &b.Address); err != nil {
			rows.Close()
			return err
		}
		bindings[k] = b
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}

	results := make([]groupDDNSResult, 0, len(members)*2)
	successes, waiting, failures := 0, 0, 0
	attempts := 0
	more := false
	lastAttempt := cursor
	zone := ""
	for _, family := range []struct {
		kind    string
		enabled bool
	}{{"A", cfg.IPv4}, {"AAAA", cfg.IPv6}} {
		if !family.enabled {
			continue
		}
		eligible := false
		for _, m := range members {
			if m.enabled && m.online && m.protocol >= groupDDNSProtocolVersion && ((family.kind == "A" && m.ipv4 != "" && m.fresh4) || (family.kind == "AAAA" && m.ipv6 != "" && m.fresh6)) {
				eligible = true
				break
			}
		}
		var records []ddns.GroupRecord
		var lookupErr error
		if eligible {
			if zone == "" {
				lookup, cancel := context.WithTimeout(ctx, 8*time.Second)
				zone, lookupErr = client.Zone(lookup, cfg)
				cancel()
			}
			if lookupErr == nil {
				lookup, cancel := context.WithTimeout(ctx, 8*time.Second)
				records, lookupErr = client.GroupRecords(lookup, cfg, zone, family.kind)
				cancel()
			}
		}
		for _, m := range members {
			if !m.enabled {
				continue
			}
			res := groupDDNSResult{NodeID: m.id, Family: family.kind}
			address, fresh := m.ipv4, m.fresh4
			if family.kind == "AAAA" {
				address, fresh = m.ipv6, m.fresh6
			}
			switch {
			case m.protocol < groupDDNSProtocolVersion:
				res.State = "waiting"
				res.Error = "节点端需要升级"
				waiting++
			case !m.online:
				res.State = "waiting"
				res.Error = "节点离线"
				waiting++
			case m.checked <= 0 || address == "" || !fresh:
				res.State = "waiting"
				res.Error = "等待节点上报 IP"
				waiting++
			case lookupErr != nil:
				res.State = "error"
				res.Error = lookupErr.Error()
				failures++
			default:
				key := groupDDNSBindingKey{m.id, family.kind}
				old := bindings[key]
				settled, matching := false, 0
				for _, record := range records {
					if record.Content == address {
						matching++
						if record.ID == old.RecordID && old.Address == address && !record.Proxied {
							settled = true
						}
					}
				}
				if !settled || matching != 1 {
					if attempts >= 4 || time.Since(started) >= 25*time.Second {
						res.State, res.Error = "waiting", "等待下一轮同步"
						waiting++
						more = true
						results = append(results, res)
						continue
					}
					attempts++
					lastAttempt = m.id
				}
				protectedIDs := map[string]bool{}
				protectedIPs := map[string]bool{}
				for key, b := range bindings {
					if key.family == family.kind && key.node != m.id {
						if b.RecordID != "" {
							protectedIDs[b.RecordID] = true
						}
						if b.Address != "" {
							protectedIPs[b.Address] = true
						}
					}
				}
				for _, other := range members {
					if other.id == m.id {
						continue
					}
					ip := other.ipv4
					if family.kind == "AAAA" {
						ip = other.ipv6
					}
					if ip != "" {
						protectedIPs[ip] = true
					}
				}
				var next ddns.GroupBinding
				operation, cancel := context.WithTimeout(ctx, 5*time.Second)
				next, records, _, err = client.SyncGroupMember(operation, cfg, zone, family.kind, address, old, records, protectedIDs, protectedIPs)
				cancel()
				if err != nil {
					res.State = "error"
					res.Error = err.Error()
					failures++
				} else {
					if next != old {
						_, err = tx.Exec(ctx, `INSERT INTO node_group_ddns_binding(group_id,node_id,family,address,record_id)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT(group_id,node_id,family) DO UPDATE SET address=$4,record_id=$5`, groupID, m.id, family.kind, next.Address, next.RecordID)
						if err != nil {
							return err
						}
						bindings[key] = next
					}
					res.State = "ok"
					successes++
				}
			}
			results = append(results, res)
		}
	}
	state := "ok"
	if failures > 0 {
		state = "error"
		if successes > 0 {
			state = "partial"
		}
	} else if waiting > 0 || len(results) == 0 {
		state = "pending"
		if successes > 0 {
			state = "partial"
		}
	}
	if more {
		if _, err = tx.Exec(ctx, "UPDATE node_group_ddns SET next_run_at=now()+interval '5 seconds',next_node_id=$2 WHERE group_id=$1", groupID, lastAttempt); err != nil {
			return err
		}
	}
	report, _ := json.Marshal(map[string]any{"state": state, "checked_unix": time.Now().Unix(), "results": results})
	if _, err = tx.Exec(ctx, "UPDATE node_group_ddns SET status=$2,status_received_at=now() WHERE group_id=$1", groupID, report); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("保存节点组 DDNS 状态失败: %w", err)
	}
	return nil
}
