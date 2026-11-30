package daemon

import (
	"sync"
	"time"

	"github.com/uhryniuk/godo/internal/proto"
)

// Metric sampling (#17): one goroutine per daemon samples ALL running
// jobs every 2s. The platform sampler (newOSSampler, defined per-OS)
// is called from this single goroutine only, so backend state needs no
// locking; results are published under the store's mutex.

type procSampler func(pids []int) (map[int]proto.JobMetric, error)

type metricsStore struct {
	mu     sync.Mutex
	byHash map[string]proto.JobMetric
}

func newMetricsStore() *metricsStore {
	return &metricsStore{byHash: map[string]proto.JobMetric{}}
}

func (m *metricsStore) publish(sample map[string]proto.JobMetric) {
	m.mu.Lock()
	m.byHash = sample
	m.mu.Unlock()
}

func (m *metricsStore) MetricsSnapshot() map[string]proto.JobMetric {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]proto.JobMetric, len(m.byHash))
	for k, v := range m.byHash {
		out[k] = v
	}
	return out
}

// startMetricsLoop samples every 2s until stop closes (#17). Overhead:
// one batched exec per tick on macOS, a handful of /proc reads on Linux.
func (d *Daemon) startMetricsLoop(stop <-chan struct{}) {
	sampler := newOSSampler()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			pidToHash := d.runner.LivePIDs()
			if len(pidToHash) == 0 {
				d.metrics.publish(map[string]proto.JobMetric{})
				continue
			}
			pids := make([]int, 0, len(pidToHash))
			for pid := range pidToHash {
				pids = append(pids, pid)
			}
			if sample, err := sampler(pids); err == nil {
				// Key by hash, not pid.
				byHash := map[string]proto.JobMetric{}
				for pid, met := range sample {
					if hash, ok := pidToHash[pid]; ok {
						byHash[hash] = met
					}
				}
				d.metrics.publish(byHash)
			}
		}
	}
}
