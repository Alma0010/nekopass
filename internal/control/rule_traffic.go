package control

import (
	"context"
	"log/slog"
	"time"
)

const ruleTrafficPruneLimit = 10000

func (s *Server) RunRuleTrafficMaintenance(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		batch, cancel := context.WithTimeout(ctx, 5*time.Second)
		deleted, err := s.pruneRuleTraffic(batch)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("rule traffic retention", "error", err)
		}

		batch, cancel = context.WithTimeout(ctx, 5*time.Second)
		retired, err := s.retireLegacyRuleTraffic(batch)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("legacy rule traffic cleanup will retry", "error", err)
		} else if retired {
			slog.Info("legacy rule traffic storage reclaimed")
		}
		batch, cancel = context.WithTimeout(ctx, 5*time.Second)
		_, err = s.Pool.Exec(batch, `DELETE FROM tunnel_handshake_claims WHERE (node_id,digest) IN (
 SELECT node_id,digest FROM tunnel_handshake_claims WHERE expires_unix<=extract(epoch FROM now())
 ORDER BY expires_unix LIMIT 10000 FOR UPDATE SKIP LOCKED)`)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("expired tunnel handshake claims", "error", err)
		}

		batch, cancel = context.WithTimeout(ctx, 5*time.Second)
		cleaned, err := s.pruneTrafficReceipts(batch)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("legacy traffic receipts", "error", err)
		}
		delay := time.Minute
		batch, cancel = context.WithTimeout(ctx, 5*time.Second)
		daily, err := s.pruneDaily(batch)
		cancel()
		if err != nil {
			slog.Warn("daily traffic retention", "error", err)
		}
		if deleted == ruleTrafficPruneLimit || daily == ruleTrafficPruneLimit || cleaned == ruleTrafficPruneLimit {
			delay = time.Second
		}
		timer.Reset(delay)
	}
}

// A generation permanently fences UUID reports. Never age out receipts
// for a legacy Agent: a disconnected sender can retry indefinitely.
func (s *Server) pruneTrafficReceipts(ctx context.Context) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `WITH expired AS (
 SELECT old.ctid FROM incremental_nodes n CROSS JOIN LATERAL (
 SELECT r.ctid FROM traffic_reports r WHERE r.node_id=n.node_id LIMIT $1 FOR UPDATE SKIP LOCKED
 ) old WHERE n.generation>0 LIMIT $1
 ) DELETE FROM traffic_reports t USING expired WHERE t.ctid=expired.ctid`, ruleTrafficPruneLimit)
	return tag.RowsAffected(), err
}

func (s *Server) pruneRuleTraffic(ctx context.Context) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `WITH expired AS (
 SELECT bucket_at,node_id,rule_id FROM rule_traffic_minute
 WHERE bucket_at<now()-interval '48 hours' ORDER BY bucket_at,node_id,rule_id
 LIMIT $1 FOR UPDATE SKIP LOCKED
 ) DELETE FROM rule_traffic_minute t USING expired
 WHERE (t.bucket_at,t.node_id,t.rule_id)=(expired.bucket_at,expired.node_id,expired.rule_id)`, ruleTrafficPruneLimit)
	return tag.RowsAffected(), err
}

func (s *Server) retireLegacyRuleTraffic(ctx context.Context) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SET LOCAL lock_timeout = '500ms'"); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, "DELETE FROM rule_traffic_retirement WHERE id AND drop_after<=now()")
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	// Switch readers and drop the old heap and indexes in the same transaction.
	// A lock timeout rolls back the cutoff marker so the worker can retry.
	if _, err = tx.Exec(ctx, `CREATE OR REPLACE VIEW rule_traffic_chart AS
 SELECT bucket_at AS observed_at,rule_id,user_id,traffic_bytes FROM rule_traffic_minute;
 DROP TABLE rule_events_legacy;`); err != nil {
		return false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
