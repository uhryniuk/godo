package daemon

import (
	"strconv"
	"strings"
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

// procSampleLinux converts raw /proc content into metrics: prev holds
// each pid's last cumulative tick count; CPU% is the delta over the
// sampling window divided by CLK_TCK. Pure string math — unit-testable
// on every OS (#17).
func procSampleLinux(prev map[int]float64, ticksPerSecond float64, bodies map[int]struct {
	statBody   string
	statusBody string
}) (map[int]proto.JobMetric, map[int]float64) {
	res := map[int]proto.JobMetric{}
	next := map[int]float64{}
	for pid, b := range bodies {
		idx := strings.LastIndex(b.statBody, ")")
		if idx < 0 {
			continue
		}
		after := strings.Fields(b.statBody[idx+1:])
		if len(after) < 13 {
			continue
		}
		utime, err1 := strconv.ParseFloat(after[11], 64)
		stime, err2 := strconv.ParseFloat(after[12], 64)
		if err1 != nil || err2 != nil {
			continue
		}
		total := utime + stime
		last, seen := prev[pid]
		cpu := 0.0
		if seen && ticksPerSecond > 0 {
			cpu = (total - last) / ticksPerSecond * 100
		}
		next[pid] = total

		rss := int64(0)
		for _, line := range strings.Split(b.statusBody, "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				if fields := strings.Fields(line); len(fields) >= 2 {
					rss, _ = strconv.ParseInt(fields[1], 10, 64)
				}
				break
			}
		}
		res[pid] = proto.JobMetric{CPUPercent: cpu, RSSKB: rss}
	}
	return res, next
}

// psSample parses `ps -o pid=,%cpu=,rss=` output.
func psSample(out string) (map[int]proto.JobMetric, error) {
	res := map[int]proto.JobMetric{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		cpu, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			continue
		}
		rss, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			continue
		}
		res[pid] = proto.JobMetric{CPUPercent: cpu, RSSKB: rss}
	}
	return res, nil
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
