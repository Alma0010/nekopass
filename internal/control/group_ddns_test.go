package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nekopass/nekopass/internal/ddns"
	pb "github.com/nekopass/nekopass/internal/protocol"
)

type groupCF struct {
	mu      sync.Mutex
	records []ddns.GroupRecord
	calls   []string
	fail    bool
}

func (f *groupCF) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if f.fail {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"success":false}`)
		return
	}
	switch r.Method {
	case "GET":
		records := []ddns.GroupRecord{}
		for _, rec := range f.records {
			if rec.Type == r.URL.Query().Get("type") {
				records = append(records, rec)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": records})
	case "PATCH":
		var body struct {
			Content string `json:"content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		for i := range f.records {
			if f.records[i].ID == id {
				f.records[i].Content = body.Content
				f.calls = append(f.calls, "PATCH "+id)
				fmt.Fprint(w, `{"success":true,"result":{}}`)
				return
			}
		}
		http.Error(w, "not found", 404)
	case "DELETE":
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		for i := range f.records {
			if f.records[i].ID == id {
				f.records = append(f.records[:i], f.records[i+1:]...)
				f.calls = append(f.calls, "DELETE "+id)
				fmt.Fprint(w, `{"success":true,"result":{}}`)
				return
			}
		}
		http.Error(w, "not found", 404)
	case "POST":
		var rec ddns.GroupRecord
		if json.NewDecoder(r.Body).Decode(&rec) != nil {
			http.Error(w, "bad json", 400)
			return
		}
		rec.ID = fmt.Sprintf("%032x", 100+len(f.calls))
		f.records = append(f.records, rec)
		f.calls = append(f.calls, "POST "+rec.ID)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": rec})
	default:
		http.Error(w, "bad method", 405)
	}
}

func TestGroupDDNSPersistenceAndSafeReconciliation(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	var group int64
	if err := f.p.QueryRow(ctx, "INSERT INTO node_groups(name) VALUES($1) RETURNING id", Secret()).Scan(&group); err != nil {
		t.Fatal(err)
	}
	nodes := make([]int64, 2)
	instances := []string{Secret(), Secret()}
	for i := range nodes {
		if err := f.p.QueryRow(ctx, "INSERT INTO nodes(name,token_hash,public_address) VALUES($1,$2,$3) RETURNING id", Secret(), Secret(), "untouched.example.com").Scan(&nodes[i]); err != nil {
			t.Fatal(err)
		}
		role := "active"
		if i == 1 {
			role = "disabled"
		} // exit-scheduling role must not suppress group DDNS
		if _, err := f.p.Exec(ctx, "INSERT INTO node_group_members(group_id,node_id,role) VALUES($1,$2,$3)", group, nodes[i], role); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = f.p.Exec(ctx, "DELETE FROM node_groups WHERE id=$1", group)
		_, _ = f.p.Exec(ctx, "DELETE FROM nodes WHERE id=ANY($1::bigint[])", nodes)
	})
	cfg := ddns.DefaultConfig()
	cfg.Enabled = true
	cfg.RecordName = fmt.Sprintf("group-%d.example.com", group)
	cfg.Token = "fixture-token"
	cfg.ZoneID = strings.Repeat("a", 32)
	path := fmt.Sprintf("admin/node-groups/%d/ddns", group)
	securityStatus(t, f.request(f.user, path, "GET", nil), 403)
	securityStatus(t, f.request(f.admin, path, "PUT", cfg), 200)
	securityStatus(t, f.request(f.admin, path, "GET", nil), 200)
	// A slow Cloudflare operation must not hold the global management lock.
	lock, err := f.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err = lock.Exec(ctx, "SELECT id FROM node_groups WHERE id=$1 FOR UPDATE", group); err != nil {
		t.Fatal(err)
	}
	securityStatus(t, f.request(f.admin, path, "PUT", cfg), 409)
	nodeInput, _, err := loadNodeInput(ctx, f.p, nodes[0])
	if err != nil {
		t.Fatal(err)
	}
	securityStatus(t, f.request(f.admin, fmt.Sprintf("admin/nodes/%d", nodes[0]), "PUT", nodeInput), 200)
	if err = lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var duplicate int64
	if err := f.p.QueryRow(ctx, "INSERT INTO node_groups(name) VALUES($1) RETURNING id", Secret()).Scan(&duplicate); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.p.Exec(ctx, "DELETE FROM node_groups WHERE id=$1", duplicate) })
	securityStatus(t, f.request(f.admin, fmt.Sprintf("admin/node-groups/%d/ddns", duplicate), "PUT", cfg), 409)

	id1, id2 := strings.Repeat("1", 32), strings.Repeat("2", 32)
	cloud := &groupCF{records: []ddns.GroupRecord{
		{ID: id1, Name: cfg.RecordName, Type: "A", Content: "203.0.113.1", TTL: 120},
		{ID: id2, Name: cfg.RecordName, Type: "A", Content: "203.0.113.2", TTL: 120},
	}}
	server := httptest.NewServer(http.HandlerFunc(cloud.handler))
	defer server.Close()
	client := &ddns.Client{APIBase: server.URL, API: server.Client()}
	stream := &StreamServer{Server: f.s}
	unix := time.Now().Unix()
	send := func(index int, ip string, version int32) *pb.ControlMessage {
		t.Helper()
		unix++
		out, err := stream.exchange(ctx, f.p, nodes[index], &pb.AgentMessage{InstanceId: instances[index], ProtocolVersion: version, PublicIp: &pb.PublicIPStatus{Ipv4: ip, CheckedUnix: unix}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := send(1, "203.0.113.2", 38); out.Node.ReportGroupPublicIp {
		t.Fatal("old protocol was asked for group reports")
	}
	for i, ip := range []string{"203.0.113.1", "203.0.113.2"} {
		if out := send(i, ip, 39); !out.Node.ReportGroupPublicIp {
			t.Fatalf("member %d not asked for group reports", i)
		}
	}
	run := func() {
		t.Helper()
		if _, err := f.p.Exec(ctx, "UPDATE node_group_ddns SET next_run_at=now() WHERE group_id=$1", group); err != nil {
			t.Fatal(err)
		}
		if err := f.s.syncGroupDDNS(ctx, group, client); err != nil {
			t.Fatal(err)
		}
	}
	bound := func(node int64) (string, string) {
		t.Helper()
		var id, ip string
		if err := f.p.QueryRow(ctx, "SELECT record_id,address FROM node_group_ddns_binding WHERE group_id=$1 AND node_id=$2 AND family='A'", group, node).Scan(&id, &ip); err != nil {
			t.Fatal(err)
		}
		return id, ip
	}
	run()
	if id, ip := bound(nodes[0]); id != id1 || ip != "203.0.113.1" {
		t.Fatal(id, ip)
	}
	if id, ip := bound(nodes[1]); id != id2 || ip != "203.0.113.2" {
		t.Fatal(id, ip)
	}
	if len(cloud.calls) != 0 {
		t.Fatal("matching records were changed", cloud.calls)
	}

	send(0, "203.0.113.3", 39)
	run()
	if id, ip := bound(nodes[0]); id != id1 || ip != "203.0.113.3" {
		t.Fatal(id, ip)
	}
	if id, ip := bound(nodes[1]); id != id2 || ip != "203.0.113.2" {
		t.Fatal("other node changed", id, ip)
	}
	if len(cloud.calls) != 1 || cloud.calls[0] != "PATCH "+id1 || cloud.records[1].Content != "203.0.113.2" {
		t.Fatal(cloud.calls, cloud.records)
	}

	// A provider failure must leave the persisted binding unchanged and allow retry.
	send(0, "203.0.113.4", 39)
	cloud.fail = true
	run()
	cloud.fail = false
	if id, ip := bound(nodes[0]); id != id1 || ip != "203.0.113.3" {
		t.Fatal("failure advanced binding", id, ip)
	}
	run()
	if id, ip := bound(nodes[0]); id != id1 || ip != "203.0.113.4" {
		t.Fatal("retry failed", id, ip)
	}

	// Stale observations are not used after a reconnect.
	send(0, "203.0.113.5", 39)
	if _, err := f.p.Exec(ctx, "UPDATE node_group_ddns_ip SET ipv4_seen_at=now()-interval '4 minutes' WHERE node_id=$1", nodes[0]); err != nil {
		t.Fatal(err)
	}
	run()
	if _, ip := bound(nodes[0]); ip != "203.0.113.4" {
		t.Fatal("stale IP changed DNS", ip)
	}
	send(0, "203.0.113.5", 39)
	run()
	if _, ip := bound(nodes[0]); ip != "203.0.113.5" {
		t.Fatal("fresh observation not applied", ip)
	}

	// Merge into a shared address, then move away without touching the shared record.
	send(0, "203.0.113.2", 39)
	run()
	if id, ip := bound(nodes[0]); id != id2 || ip != "203.0.113.2" {
		t.Fatal(id, ip)
	}
	send(0, "203.0.113.6", 39)
	run()
	if id, ip := bound(nodes[0]); id == id2 || ip != "203.0.113.6" {
		t.Fatal(id, ip)
	}
	if id, ip := bound(nodes[1]); id != id2 || ip != "203.0.113.2" {
		t.Fatal("shared record changed", id, ip)
	}
	var count int
	if err := f.p.QueryRow(ctx, "SELECT count(*) FROM nodes WHERE id=ANY($1::bigint[]) AND public_address='untouched.example.com'", nodes).Scan(&count); err != nil || count != 2 {
		t.Fatal("node addresses changed", count, err)
	}
	if err := f.p.QueryRow(ctx, "SELECT count(*) FROM node_group_ddns_ip WHERE node_id=ANY($1::bigint[])", nodes).Scan(&count); err != nil || count != 2 {
		t.Fatal("observations accumulated", count, err)
	}
}
