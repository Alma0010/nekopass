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
	generation, sequence      int64
	bucketSeconds, collapseAt int64
	urgent                    bool
	mu                        sync.Mutex
	deltas                    map[trafficKey]int64
	pending                   *pb.TrafficBatch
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

// 正常按秒记账。长时间断线时逐级合并，最后每条计费线路只留一个计数器。
// 只合并尚未发送的记录，等待回执的批次必须原样重试。
func (q *usageQueue) compact() {
	switch q.bucketSeconds {
	case 0:
		q.bucketSeconds = 60
	case 60:
		q.bucketSeconds = 3600
	case 3600:
		q.bucketSeconds = 86400
	default:
		q.bucketSeconds = -1
	}
	merged := make(map[trafficKey]int64)
	for k, n := range q.deltas {
		merged[q.bucket(k)] += n
	}
	q.deltas = merged
}

func (q *usageQueue) bucket(k trafficKey) trafficKey {
	if q.bucketSeconds > 0 {
		k.second -= k.second % q.bucketSeconds
	}
	if q.bucketSeconds < 0 {
		k.second = q.collapseAt
	}
	return k
}

func (q *usageQueue) finish(route int64, n int, urgent bool) {
	if route <= 0 || n <= 0 {
		return
	}
	q.record(trafficKey{route, time.Now().Unix()}, int64(n), urgent)
}

func (q *usageQueue) record(key trafficKey, n int64, urgent bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.urgent = q.urgent || urgent
	if q.deltas == nil {
		q.deltas = make(map[trafficKey]int64)
	}
	for len(q.deltas) >= maxQueuedDeltas && q.bucketSeconds >= 0 {
		if _, ok := q.deltas[q.bucket(key)]; ok {
			break
		}
		q.collapseAt = key.second
		q.compact()
	}
	q.deltas[q.bucket(key)] += n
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
		q.bucketSeconds = 0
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
