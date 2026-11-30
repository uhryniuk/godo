//go:build darwin

package daemon

import (
	"os/exec"
	"strconv"
	"strings"

	"github.com/uhryniuk/godo/internal/proto"
)

// newOSSampler returns the macOS backend with TREE aggregation (#62).
// Jobs run via Setsid, so each job's process GROUP is exactly its tree;
// one batched `ps -eo pid=,pgid=,%cpu=,rss=` covers all jobs per tick.
// Children that escape their group (setsid daemons spawned BY a job)
// drop out of the tree — documented approximation.
func newOSSampler() procSampler {
	return func(leaders []int) (map[int]proto.JobMetric, error) {
		out, _ := exec.Command("ps", "-eo", "pid=,pgid=,%cpu=,rss=").Output()
		return psTreeSampleDarwin(string(out), leaders)
	}
}

// psTreeSampleDarwin parses full-system ps output and sums per job
// group. Pure string math — testable everywhere. CPU% uses ps's decayed
// per-process %cpu summed across the group (htop-tree semantics).
func psTreeSampleDarwin(out string, leaders []int) (map[int]proto.JobMetric, error) {
	leaderPgid := map[int]int{}
	for _, pid := range leaders {
		leaderPgid[pid] = -1 // resolved from rows below
	}
	// First pass: resolve each leader's pgid.
	type row struct {
		pid, pgid int
		cpu       float64
		rss       int64
	}
	var rows []row
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		pgid, err2 := strconv.Atoi(fields[1])
		cpu, err3 := strconv.ParseFloat(fields[2], 64)
		rss, err4 := strconv.ParseInt(fields[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			continue
		}
		rows = append(rows, row{pid, pgid, cpu, rss})
		if _, isLeader := leaderPgid[pid]; isLeader {
			leaderPgid[pid] = pgid
		}
	}

	res := map[int]proto.JobMetric{}
	for _, leader := range leaders {
		pgid, known := leaderPgid[leader]
		if !known || pgid < 0 {
			continue // leader already dead; nothing to report this tick
		}
		var cpu float64
		var rss int64
		for _, r := range rows {
			if r.pgid == pgid {
				cpu += r.cpu
				rss += r.rss
			}
		}
		res[leader] = proto.JobMetric{CPUPercent: cpu, RSSKB: rss}
	}
	return res, nil
}
