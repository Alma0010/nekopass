package agent

import (
	"context"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/nekopass/nekopass/internal/protocol"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type agentFixturePanel struct {
	pb.UnimplementedControlServer
	snapshot *pb.ControlMessage
	online   atomic.Bool
	revoked  atomic.Bool
	dropRule atomic.Bool
	outages  atomic.Int32
	reports  atomic.Int32
	probes   chan *pb.Probe
	batches  chan *pb.TrafficBatch
}

func (p *agentFixturePanel) Connect(stream pb.Control_ConnectServer) error {
	for {
		report, err := stream.Recv()
		if err != nil {
			return err
		}
		if p.probes != nil {
			select {
			case p.probes <- report.Probe:
			case <-stream.Context().Done():
				return stream.Context().Err()
			}
		}
		if p.revoked.Load() {
			return status.Error(codes.Unauthenticated, "fixture revoked key")
		}
		if !p.online.Load() {
			p.outages.Add(1)
			return status.Error(codes.Unavailable, "fixture offline")
		}
		if report.InstanceId != "" || report.RestoreState || len(report.Usage) != 0 {
			return status.Error(codes.InvalidArgument, "node reported legacy state")
		}
		config := proto.Clone(p.snapshot).(*pb.ControlMessage)
		config.TrafficGeneration = 7
		if p.dropRule.Load() {
			config.Rules = nil
			config.Revision++
		}
		if err := stream.Send(config); err != nil {
			return err
		}
	}
}

func (p *agentFixturePanel) ReportTraffic(ctx context.Context, report *pb.TrafficBatch) (*pb.TrafficReceipt, error) {
	if !p.online.Load() {
		return nil, status.Error(codes.Unavailable, "fixture offline")
	}
	attempt := p.reports.Add(1)
	select {
	case p.batches <- report:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if attempt == 1 {
		return nil, status.Error(codes.Unavailable, "fixture lost receipt")
	}
	return &pb.TrafficReceipt{ReportId: report.ReportId}, nil
}

func TestProbeSentOncePerSampleAndAgainOnReconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	panel := &agentFixturePanel{probes: make(chan *pb.Probe, 4), snapshot: &pb.ControlMessage{Revision: 1, Node: defaultNodeConfig()}}
	panel.online.Store(true)
	server := grpc.NewServer()
	pb.RegisterControlServer(server, panel)
	go server.Serve(ln)
	defer server.Stop()
	addr, transport, err := controlEndpoint("http://" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(transport))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	e := NewEngine(10)
	defer e.Close()
	e.probe.Store(&pb.Probe{SampledAt: 1})
	for _, expected := range [][]int64{{1, 0, 2}, {2}} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- runSession(ctx, e, pb.NewControlClient(conn), addr) }()
		for _, want := range expected {
			select {
			case got := <-panel.probes:
				if got.GetSampledAt() != want || want == 0 && got != nil {
					t.Fatal("unexpected sample", got, want)
				}
				if want == 0 {
					e.probe.Store(&pb.Probe{SampledAt: 2})
				}
			case err := <-done:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		cancel()
		<-done
	}
}

func TestAgentShutdownFlush(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	panel := &agentFixturePanel{batches: make(chan *pb.TrafficBatch, 2), snapshot: &pb.ControlMessage{Revision: 1, Node: defaultNodeConfig()}}
	panel.online.Store(true)
	panel.reports.Store(1)
	server := grpc.NewServer()
	pb.RegisterControlServer(server, panel)
	go server.Serve(ln)
	defer server.Stop()
	e := NewEngine(10)
	defer e.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, e, "http://"+ln.Addr().String(), "fixture-token") }()
	for e.usage.lease() == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("missing generation")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !e.usage.reserve(42) {
		t.Fatal("reserve")
	}
	e.usage.finish(42, 123, false)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case batch := <-panel.batches:
		if batch.Generation != 7 || batch.Sequence != 1 || batch.Deltas[0].Bytes != 123 || e.usage.next() != nil {
			t.Fatal("incomplete shutdown flush", batch)
		}
	default:
		t.Fatal("no shutdown flush")
	}
}

func TestAgentContinuesOfflineAndRevocationStopsForwarding(t *testing.T) {
	origin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	go func() {
		for {
			conn, err := origin.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	panel := &agentFixturePanel{batches: make(chan *pb.TrafficBatch, 8), snapshot: &pb.ControlMessage{
		Revision: 1, ControlEndpoint: "http://127.0.0.1:1", Node: defaultNodeConfig(),
		Users: []*pb.UserPolicy{{Id: 1, Enabled: true}},
		Rules: []*pb.Rule{
			{Id: 1, UserId: 1, Enabled: true, ListenHost: "127.0.0.1", Targets: []string{origin.Addr().String()}, BillingRouteId: 81},
			{Id: 2, UserId: 1, Enabled: true, ListenHost: "127.0.0.1", Targets: []string{origin.Addr().String()}, BillingRouteId: 82},
		},
	}}
	panel.online.Store(true)
	server := grpc.NewServer()
	pb.RegisterControlServer(server, panel)
	go server.Serve(ln)
	defer server.Stop()
	e := NewEngine(100)
	defer e.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, e, "http://"+ln.Addr().String(), "fixture-token") }()
	wait := func(condition func() bool) {
		t.Helper()
		for !condition() {
			select {
			case <-ctx.Done():
				t.Fatal("Agent did not reach expected state")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait(func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return len(e.listeners) == 2
	})
	e.mu.Lock()
	address := e.listeners[1].ln.Addr().String()
	e.mu.Unlock()
	panel.online.Store(false)
	wait(func() bool { return panel.outages.Load() != 0 })
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	if _, err = conn.Write([]byte("offline")); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 7)
	if _, err = io.ReadFull(conn, reply); err != nil || string(reply) != "offline" {
		t.Fatal("offline forwarding failed", err)
	}
	panel.online.Store(true)
	var first *pb.TrafficBatch
	select {
	case first = <-panel.batches:
		if first.Generation != 7 || first.Sequence != 1 {
			t.Fatal("incorrect first batch", first)
		}
	case <-ctx.Done():
		t.Fatal("offline usage was not sent")
	}
	panel.dropRule.Store(true)
	select {
	case retry := <-panel.batches:
		if !proto.Equal(first, retry) {
			t.Fatal("Agent changed the report when retrying", first, retry)
		}
	case <-ctx.Done():
		t.Fatal("unacknowledged report was lost")
	}
	wait(func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return len(e.listeners) == 0 && e.usage.next() == nil
	})
	if _, err = conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("deleted rule kept an existing connection open")
	}
	panel.dropRule.Store(false)
	wait(func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.listeners[1] != nil
	})
	e.mu.Lock()
	address = e.listeners[1].ln.Addr().String()
	e.mu.Unlock()
	live, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	panel.revoked.Store(true)
	select {
	case err = <-done:
		if err == nil || !strings.Contains(err.Error(), "token rejected") {
			t.Fatal("revocation was treated as an outage", err)
		}
	case <-ctx.Done():
		t.Fatal("revoked Agent did not stop")
	}
	live.SetReadDeadline(time.Now().Add(time.Second))
	if _, err = live.Read(make([]byte, 1)); err == nil {
		t.Fatal("revoked Agent kept its forwarding connection")
	}
	if accepted, err := net.DialTimeout("tcp", address, time.Second); err == nil {
		accepted.Close()
		t.Fatal("revoked Agent left a listener open")
	}
}
