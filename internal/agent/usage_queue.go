package agent

import (
	"bytes"
	"crypto/rand"
	"sync"
	"time"

	pb "github.com/nekopass/nekopass/internal/protocol"
)

type trafficKey struct{ route, second int64 }

const maxQueuedDeltas = 16 * pb.MaxTrafficDeltas

type usageQueue struct {
	generation, sequence int64
	reserved             int
	urgent               bool
	mu                   sync.Mutex
	deltas               map[trafficKey]int64
	pending              *pb.TrafficBatch
}

func (q *usageQueue) batchCount(flush bool) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.generation == 0 || !flush && !q.urgent && q.pending == nil && len(q.deltas) < pb.MaxTrafficDeltas {
		return 0
	}
	count := (len(q.deltas) + pb.MaxTrafficDeltas - 1) / pb.MaxTrafficDeltas
	if q.pending != nil {
		count++
	}
	return count
}

func (q *usageQueue) lease() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.generation
}

func (q *usageQueue) bind(generation int64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if generation <= 0 || q.generation != 0 && generation != q.generation {
		return false
	}
	q.generation = generation
	return true
}

// Reserve before forwarding. A slow write can finish after a batch drains.
func (q *usageQueue) reserve(route int64) bool {
	if route <= 0 {
		return true
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.deltas)+q.reserved >= maxQueuedDeltas {
		return false
	}
	q.reserved++
	return true
}

func (q *usageQueue) finish(route int64, n int, urgent bool) {
	if route <= 0 {
		return
	}
	key := trafficKey{route, time.Now().Unix()}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.reserved--
	if n <= 0 {
		return
	}
	q.urgent = q.urgent || urgent
	if q.deltas == nil {
		q.deltas = make(map[trafficKey]int64)
	}
	q.deltas[key] += int64(n)
}

func (q *usageQueue) next() *pb.TrafficBatch {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending != nil || len(q.deltas) == 0 {
		return q.pending
	}
	batch := &pb.TrafficBatch{
		Generation: q.generation, Sequence: q.sequence + 1,
		ReportId: make([]byte, 16),
		Deltas:   make([]*pb.TrafficDelta, 0, min(len(q.deltas), pb.MaxTrafficDeltas)),
	}
	rand.Read(batch.ReportId)
	for key, count := range q.deltas {
		batch.Deltas = append(batch.Deltas, &pb.TrafficDelta{RouteId: key.route, OccurredUnix: key.second, Bytes: count})
		delete(q.deltas, key)
		if len(batch.Deltas) == pb.MaxTrafficDeltas {
			break
		}
	}
	if len(q.deltas) == 0 {
		q.deltas = nil
		q.urgent = false
	}
	q.pending = batch
	return batch
}

func (q *usageQueue) acknowledge(receipt *pb.TrafficReceipt) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil || !bytes.Equal(receipt.GetReportId(), q.pending.ReportId) {
		return false
	}
	q.sequence = q.pending.Sequence
	q.pending = nil
	return true
}
