package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	pb "github.com/nekopass/nekopass/internal/protocol"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

func TestOfflineSnapshotScope(t *testing.T) {
	dir := t.TempDir()
	f := newForwardingCache(dir, "panel", "test-token")
	c := &pb.ControlMessage{Revision: 4, Node: defaultNodeConfig(), TrafficGeneration: 99, TerminalNonce: "terminal", UninstallTicket: "remove", Update: &pb.UpdateRequest{}, RuleDiagnostic: &pb.RuleDiagnosticTask{}, TunnelLinks: []*pb.TunnelLink{{Token: "fixture-private-link-token"}}}
	c.Node.Ddns = &pb.DDNSConfig{Enabled: true}
	c.Node.DdnsTasks = []*pb.DDNSConfig{{Enabled: true}}
	c.Node.IpRecovery = &pb.IPRecoveryConfig{Enabled: true}
	c.Node.Ipv6Recovery = c.Node.IpRecovery
	c.Node.Ipv6Slots = []*pb.IPRecoveryConfig{c.Node.IpRecovery}
	c.Node.AcmeHttp = []*pb.ACMEHTTPEndpoint{{Port: 1234}}
	c.Node.RefreshAddressesUnix = 1
	c.Node.Tls = &pb.TLSServerConfig{Challenges: []*pb.ACMEChallenge{{}}}
	if err := f.save(c); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(f.path)
	if err != nil || bytes.Contains(before, []byte(c.TunnelLinks[0].Token)) {
		t.Fatal("unsafe snapshot", err)
	}
	c.TerminalNonce = "another"
	if err = f.save(c); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(f.path)
	if !bytes.Equal(before, after) {
		t.Fatal("rewrote unchanged forwarding state")
	}
	got, err := f.load()
	if err != nil || got.Node.Ddns != nil || len(got.Node.DdnsTasks) != 0 || got.Node.IpRecovery != nil || got.Node.Ipv6Recovery != nil || len(got.Node.Ipv6Slots) != 0 || got.Node.RefreshAddressesUnix != 0 || len(got.Node.AcmeHttp) != 0 || len(got.Node.Tls.Challenges) != 0 || got.Update != nil || got.UninstallTicket != "" || got.TerminalNonce != "" || got.RuleDiagnostic != nil || got.TrafficGeneration != 0 || !proto.Equal(got.TunnelLinks[0], c.TunnelLinks[0]) {
		t.Fatal("incorrect snapshot", err)
	}
	for _, other := range []*forwardingCache{newForwardingCache(dir, "panel", "different"), newForwardingCache(dir, "other", "test-token")} {
		if _, err = other.load(); err == nil {
			t.Fatal("accepted wrong identity")
		}
	}
	after[len(after)-1] ^= 1
	if err = os.WriteFile(f.path, after, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = f.load(); err == nil {
		t.Fatal("accepted damaged snapshot")
	}
}

func TestOfflineTLSRestartAndPolicy(t *testing.T) {
	target, root := inboundEcho(t, true)
	first, c, addr, tlsConfig := inboundFixture(t, root, target)
	first.Close()
	dir := t.TempDir()
	e := NewEngine(10)
	defer e.Close()
	e.cache = newForwardingCache(dir, "host", "token")
	if err := e.cache.save(c); err != nil {
		t.Fatal(err)
	}
	e.restoreOffline()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addr, tlsConfig)
	if err != nil {
		t.Fatal(err)
	}
	inboundExchange(t, conn, "cached sni")
	conn.Close()
	c.Users[0].ExpiresUnix = time.Now().Add(-time.Hour).Unix()
	if err = e.applyLive(c); err != nil {
		t.Fatal(err)
	}
	e.Close()
	next := NewEngine(10)
	defer next.Close()
	next.cache = newForwardingCache(dir, "host", "token")
	next.restoreOffline()
	if next.users[1] == nil || next.users[1].valid() {
		t.Fatal("expired user accepted")
	}
	c.Node.Enabled = false
	if err = next.applyLive(c); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(next.cache.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("disabled node kept snapshot")
	}
}

func TestOfflineColdStartAndResync(t *testing.T) {
	origin, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	go func() {
		b := make([]byte, 64)
		for {
			n, a, e := origin.ReadFromUDP(b)
			if e != nil {
				return
			}
			origin.WriteToUDP(b[:n], a)
		}
	}()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "http://" + ln.Addr().String()
	dir := t.TempDir()
	config := &pb.ControlMessage{Revision: 1, Node: defaultNodeConfig(), Users: []*pb.UserPolicy{{Id: 1, Enabled: true}}, Rules: []*pb.Rule{{Id: 1, Enabled: true, UserId: 1, Protocol: "udp", ListenHost: "127.0.0.1", Targets: []string{origin.LocalAddr().String()}, BillingRouteId: 123}}}
	panel := &agentFixturePanel{snapshot: config, batches: make(chan *pb.TrafficBatch, 4)}
	panel.reports.Store(1)
	server := grpc.NewServer()
	pb.RegisterControlServer(server, panel)
	go server.Serve(ln)
	defer server.Stop()
	cache := newForwardingCache(dir, endpoint, "fixture")
	if err = cache.save(config); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(10)
	e.SetForwardingDirectory(dir)
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	done := make(chan error, 1)
	go func() { done <- Run(ctx, e, endpoint, "fixture") }()
	defer func() { cancel(); <-done }()
	wait := func(ok func() bool) {
		t.Helper()
		for !ok() {
			select {
			case <-ctx.Done():
				t.Fatal("timeout")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	var addr string
	wait(func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		if l := e.udpListeners[1]; l != nil {
			addr = l.conn.LocalAddr().String()
			return true
		}
		return false
	})
	if e.usage.lease() != 0 {
		t.Fatal("restored old lease")
	}
	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	inboundExchange(t, conn, "udp before panel")
	panel.dropRule.Store(true)
	panel.online.Store(true)
	wait(func() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.revision == 2 && len(e.udpListeners) == 0 })
	select {
	case batch := <-panel.batches:
		if batch.Generation != 7 || batch.Sequence != 1 || batch.Deltas[0].RouteId != 123 {
			t.Fatal("bad replay", batch)
		}
	case <-ctx.Done():
		t.Fatal("missing usage")
	}
	if saved, err := cache.load(); err != nil || len(saved.Rules) != 0 {
		t.Fatal("deleted rule still cached", err)
	}
	panel.revoked.Store(true)
	wait(func() bool { _, err := os.Stat(cache.path); return errors.Is(err, os.ErrNotExist) })
}

func TestOfflineQueueLongOutage(t *testing.T) {
	var q usageQueue
	q.bind(7)
	q.finish(1, 5, false)
	pending := proto.Clone(q.next()).(*pb.TrafficBatch)
	for i := range 3 * maxQueuedDeltas {
		q.record(trafficKey{int64(i%40 + 1), 1700000000 + int64(i/40)}, 3, false)
	}
	if len(q.deltas) > maxQueuedDeltas || !proto.Equal(q.next(), pending) {
		t.Fatal("unbounded queue or modified retry")
	}
	q.acknowledge(&pb.TrafficReceipt{ReportId: pending.ReportId})
	var total int64
	for b := q.next(); b != nil; b = q.next() {
		for _, d := range b.Deltas {
			total += d.Bytes
		}
		q.acknowledge(&pb.TrafficReceipt{ReportId: b.ReportId})
	}
	if total != 9*maxQueuedDeltas || q.bucketSeconds != 0 {
		t.Fatal("lost traffic or failed to reset", total)
	}
}

func TestOfflineTCPAtQueueLimit(t *testing.T) {
	target, _ := inboundEcho(t, false)
	dir := t.TempDir()
	first := NewEngine(10)
	first.cache = newForwardingCache(dir, "host", "token")
	c := &pb.ControlMessage{Revision: 1, Node: defaultNodeConfig(), Users: []*pb.UserPolicy{{Id: 1, Enabled: true}}, Rules: []*pb.Rule{{Id: 1, Enabled: true, UserId: 1, Protocol: "tcp", ListenHost: "127.0.0.1", ListenPort: inboundPort(t), Targets: []string{target}, BillingRouteId: 1}}}
	if err := first.applyLive(c); err != nil {
		first.Close()
		t.Fatal(err)
	}
	first.Close()
	e := NewEngine(10)
	defer e.Close()
	e.cache = newForwardingCache(dir, "host", "token")
	e.restoreOffline()
	for i := range maxQueuedDeltas {
		e.usage.record(trafficKey{1, 1700000000 + int64(i)}, 1, false)
	}
	addr := net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(c.Rules[0].ListenPort)}
	conn, err := net.DialTimeout("tcp", addr.String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	inboundExchange(t, conn, "offline with full queue")
}
