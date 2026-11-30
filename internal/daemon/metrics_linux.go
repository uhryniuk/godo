//go:build linux

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/uhryniuk/godo/internal/proto"
)

// treeStat is the per-pid raw data the Linux pass collects.
// treeStat is the per-pid raw data the Linux pass collects.
type treeStat struct {
	ppid  int
	ticks float64 // utime + stime, cumulative
	rssKB int64
}

const clockTicksPerSecond = 100 // standard Linux CLK_TCK

// newOSSampler returns the /proc backend with TREE aggregation (#62):
// one pass over all /proc/[0-9]*/stat builds pid→{ppid,ticks,rss}, then
// each leader's tree is summed. CPU% is the tree's tick DELTA over the
// window (same math as #17, applied to the sum). Called only from the
// single sampling goroutine, so prev needs no locking.
func newOSSampler() procSampler {
	prev := map[int]float64{}
	return func(leaders []int) (map[int]proto.JobMetric, error) {
		// Single /proc pass.
		parentOf := map[int]int{}
		stats := map[int]treeStat{}
		entries, _ := filepath.Glob("/proc/[0-9]*")
		for _, dir := range entries {
			pid, err := strconv.Atoi(filepath.Base(dir))
			if err != nil {
				continue
			}
			body, err := os.ReadFile(filepath.Join(dir, "stat"))
			if err != nil {
				continue // raced exit
			}
			st, ok := parseStatTree(string(body))
			if !ok {
				continue
			}
			parentOf[pid] = st.ppid
			stats[pid] = st
		}

		// VmRSS per pid from status (cheap second read per tree member;
		// the tree is small relative to the whole system).
		rss := map[int]int64{}
		for pid := range stats {
			if body, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status"); err == nil {
				rss[pid] = parseVmRSS(string(body))
			}
		}
		res, next := linuxTreeSample(prev, clockTicksPerSecond, leaders, stats, rss)
		for pid, t := range next {
			prev[pid] = t
		}
		return res, nil
	}
}

// linuxTreeSample computes per-leader TREE metrics from one /proc pass
// (pure function, unit-testable on every OS). CPU% is the tree's tick
// delta over the window divided by CLK_TCK (#17 math applied to the
// tree sum); RSS is the tree sum (shared pages double-count, htop-tree
// semantics).
func linuxTreeSample(prev map[int]float64, clk float64, leaders []int, stats map[int]treeStat, rss map[int]int64) (map[int]proto.JobMetric, map[int]float64) {
	parentOf := map[int]int{}
	for pid, st := range stats {
		parentOf[pid] = st.ppid
	}
	res := map[int]proto.JobMetric{}
	next := map[int]float64{}
	for _, leader := range leaders {
		pids := descendants(parentOf, leader)
		var total float64
		var rssSum int64
		for _, pid := range pids {
			total += stats[pid].ticks
			rssSum += rss[pid]
		}
		last, seen := prev[leader]
		cpu := 0.0
		if seen && clk > 0 {
			cpu = (total - last) / clk * 100
		}
		next[leader] = total
		res[leader] = proto.JobMetric{CPUPercent: cpu, RSSKB: rssSum}
	}
	return res, next
}

// parseStatTree extracts ppid and cumulative ticks from one /proc stat
// body. comm may contain spaces/parens — cut at the LAST ')'.
func parseStatTree(body string) (treeStat, bool) {
	idx := strings.LastIndex(body, ")")
	if idx < 0 {
		return treeStat{}, false
	}
	after := strings.Fields(body[idx+1:])
	// after[0]=state, after[1]=ppid, utime=after[11], stime=after[12]
	if len(after) < 13 {
		return treeStat{}, false
	}
	ppid, err := strconv.Atoi(after[1])
	if err != nil {
		return treeStat{}, false
	}
	utime, err1 := strconv.ParseFloat(after[11], 64)
	stime, err2 := strconv.ParseFloat(after[12], 64)
	if err1 != nil || err2 != nil {
		return treeStat{}, false
	}
	return treeStat{ppid: ppid, ticks: utime + stime}, true
}

// parseVmRSS pulls VmRSS (kB) from a status body.
func parseVmRSS(body string) int64 {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			if fields := strings.Fields(line); len(fields) >= 2 {
				rss, _ := strconv.ParseInt(fields[1], 10, 64)
				return rss
			}
		}
	}
	return 0
}
