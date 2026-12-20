package agent

import (
	"bytes"
	"testing"

	pb "github.com/nekopass/nekopass/internal/protocol"
	"google.golang.org/protobuf/proto"
)

func TestUsageQueueRetriesIdenticalBatchAndReleasesAcknowledgedTraffic(t *testing.T) {
	var queue usageQueue
	queue.bind(1)
	queue.finish(10, 30, false)
	queue.finish(20, 40, false)
	batch := queue.next()
	queue.finish(10, 50, false)
	if len(batch.ReportId) != 16 || !proto.Equal(batch, queue.next()) {
		t.Fatal("unacknowledged traffic changed on retry")
	}
	if queue.acknowledge(&pb.TrafficReceipt{ReportId: bytes.Repeat([]byte{1}, 16)}) {
		t.Fatal("unexpected acknowledgement discarded traffic")
	}
	if !queue.acknowledge(&pb.TrafficReceipt{ReportId: batch.ReportId}) {
		t.Fatal("known report was not acknowledged")
	}
	next := queue.next()
	if bytes.Equal(batch.ReportId, next.ReportId) || len(next.Deltas) != 1 || next.Deltas[0].Bytes != 50 {
		t.Fatal("new traffic was lost or reused an identifier", next)
	}
	if !queue.acknowledge(&pb.TrafficReceipt{ReportId: next.ReportId}) || queue.next() != nil {
		t.Fatal("acknowledged counters were reported again")
	}
}

func TestUsageQueueLeaseScheduleAndDrain(t *testing.T) {
	var q usageQueue
	if q.bind(0) || !q.bind(5) || !q.bind(5) || q.bind(6) {
		t.Fatal("invalid lease transition")
	}
	q.finish(1, 4, false)
	if q.batchCount(false) != 0 || q.batchCount(true) != 1 {
		t.Fatal("flush timing")
	}
	batch := q.next()
	if batch.Generation != 5 || batch.Sequence != 1 || q.batchCount(false) != 1 {
		t.Fatal("retry")
	}
	if !q.acknowledge(&pb.TrafficReceipt{ReportId: batch.ReportId}) {
		t.Fatal("ack")
	}
	for i := range maxQueuedDeltas {
		q.finish(int64(i+1), 1, i == 0)
		if i == 0 && q.batchCount(false) != 1 {
			t.Fatal("urgent batch delayed")
		}
	}
	if len(q.deltas) != maxQueuedDeltas {
		t.Fatal("missing routes")
	}
	for i := range maxQueuedDeltas / pb.MaxTrafficDeltas {
		b := q.next()
		if b.Sequence != int64(i+2) || len(b.Deltas) != pb.MaxTrafficDeltas || !q.acknowledge(&pb.TrafficReceipt{ReportId: b.ReportId}) {
			t.Fatal("drain", i)
		}
	}
	if q.batchCount(true) != 0 {
		t.Fatal("queue did not recover")
	}
	q.finish(1, 0, false)
	if q.next() != nil {
		t.Fatal("failed write leaked a slot")
	}
}

const fixtureRouteScale = 1 << 20

func fixturePeerRoute(rule, peer int64) int64 {
	return rule*fixtureRouteScale + peer
}

func (e *Engine) applyFixture(config *pb.ControlMessage) error {
	config = proto.Clone(config).(*pb.ControlMessage)
	for _, rule := range config.Rules {
		rule.BillingRouteId = rule.Id
		for _, peer := range rule.EgressPeers {
			peer.BillingRouteId = fixturePeerRoute(rule.Id, peer.NodeId)
		}
	}
	return e.Apply(config)
}

func (e *Engine) fixtureBytes(rule int64) int64 {
	return fixtureRouteBytes(&e.usage, rule, true)
}

func fixtureRouteBytes(queue *usageQueue, id int64, includeGroup bool) int64 {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	match := func(route int64) bool { return route == id || includeGroup && route/fixtureRouteScale == id }
	var n int64
	for key, count := range queue.deltas {
		if match(key.route) {
			n += count
		}
	}
	for _, delta := range queue.pending.GetDeltas() {
		if match(delta.RouteId) {
			n += delta.Bytes
		}
	}
	return n
}
