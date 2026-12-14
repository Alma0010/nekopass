package control

import (
	"context"
	"fmt"
	"testing"
)

func TestTunnelIngressGroupGrants(t *testing.T) {
	f, group, ids := groupRuleFixture(t, 3)
	ctx := context.Background()
	entry, other, exit := ids[0], ids[1], ids[2]
	path := fmt.Sprintf("admin/nodes/%d/protocols", exit)
	cfg := NodeProtocolsInput{IngressEnabled: true, AllowDirect: true, TunnelExitEnabled: true, TunnelProtocol: "plain_tcp", TunnelListenHost: "0.0.0.0", TunnelListenPort: 32133, TunnelPublicHost: "127.0.0.1", AllowedIngressIDs: []int64{entry}, AllowedIngressGroupIDs: []int64{group}}
	save := func(code int) { t.Helper(); securityStatus(t, f.request(f.admin, path, "PUT", cfg), code) }
	save(200)
	loaded, _, err := loadNodeInput(ctx, f.p, exit)
	if err != nil || len(loaded.AllowedIngressIDs) != 1 || loaded.AllowedIngressIDs[0] != entry || len(loaded.AllowedIngressGroupIDs) != 1 || loaded.AllowedIngressGroupIDs[0] != group {
		t.Fatal("group members became explicit grants", err)
	}
	token := func(id int64) string {
		t.Helper()
		var key string
		if err := f.p.QueryRow(ctx, "SELECT COALESCE((SELECT token FROM node_tunnel_links WHERE ingress_node_id=$1 AND egress_node_id=$2),'')", id, exit).Scan(&key); err != nil {
			t.Fatal(err)
		}
		return key
	}
	initial := token(entry)
	if initial == "" || token(other) == "" || token(exit) != "" {
		t.Fatal("invalid effective grants")
	}
	update := func(nodes []int64, code int) {
		t.Helper()
		securityStatus(t, f.request(f.admin, fmt.Sprintf("admin/node-groups/%d", group), "PUT", map[string]any{"name": fmt.Sprintf("grant-%d", group), "enabled": true, "node_ids": nodes}), code)
	}
	update([]int64{exit}, 200)
	if token(entry) != initial || token(other) != "" {
		t.Fatal("removal lost explicit grant or retained group grant")
	}
	update(ids, 200)
	if token(other) == "" {
		t.Fatal("new member missing")
	}
	cfg.AllowedIngressIDs = []int64{}
	save(200)
	if token(entry) != initial {
		t.Fatal("overlap rotated credential")
	}
	cfg.AllowedIngressGroupIDs = []int64{group, group}
	save(400)
	cfg.AllowedIngressGroupIDs = nil
	save(200)
	if token(entry) != initial {
		t.Fatal("legacy save erased group")
	}
	ruleResultID(t, f, RuleInput{NodeID: entry, EgressNodeID: exit, Targets: []string{"127.0.0.1:80"}, Enabled: true, Protocol: "tcp"})
	update([]int64{other, exit}, 409)
	if token(entry) != initial {
		t.Fatal("failed edit did not roll back")
	}
	cfg.AllowedIngressGroupIDs = []int64{}
	save(409)
}
