//go:build linux

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
)

// TestParseStatTree pins the /proc stat field math: comm with spaces and
// parens must not shift ppid/utime/stime.
func TestParseStatTree(t *testing.T) {
	mk := func(ticks int) string {
		// after ')': state after[0], ppid after[1], ..., utime after[11], stime after[12]
		return "1234 (go run ma-in) S 1 1 1 0 -1 4194560 0 0 0 0 " +
			strconv.Itoa(ticks) + " " + strconv.Itoa(ticks) + " 0 0 0 0 0 0 0 0 0"
	}
	st, ok := parseStatTree(mk(200))
	if !ok {
		t.Fatal("parse failed")
	}
	if st.ppid != 1 {
		t.Errorf("ppid=%d, want 1", st.ppid)
	}
	if st.ticks != 400 { // utime 200 + stime 200
		t.Errorf("ticks=%v, want 400", st.ticks)
	}
	if _, ok := parseStatTree("garbage (no fields"); ok {
		t.Error("truncated stat must not parse")
	}
}

// TestTreeJobE2ELinux: a job spawning a real child tree samples
// cleanly — the /proc walk tolerates children appearing/disappearing
// between ticks.
func TestTreeJobE2ELinux(t *testing.T) {
	r, reg := newTestRunner(t)
	j := job.New("/bin/sh", []string{"-c", "dd if=/dev/zero of=/dev/null bs=1M count=100000 & sleep 8; kill %1 2>/dev/null; wait"},
		job.WithLogDir(filepath.Join(t.TempDir(), "log")))
	if err := reg.Add(j); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(j); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop(j.Hash) })

	// Two ticks 1.2s apart (direct sampler calls, not the 2s loop).
	leaders := []int{}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if snap, err := reg.GetCopy(j.Hash); err == nil && snap.PID > 0 {
			leaders = []int{snap.PID}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(leaders) == 0 {
		t.Fatal("job never started")
	}

	parentOf := map[int]int{}
	stats := map[int]treeStat{}
	rss := map[int]int64{}
	collectProcTree(leaders, parentOf, stats, rss)
	res, _ := linuxTreeSample(map[int]float64{}, clockTicksPerSecond, leaders, stats, rss)
	m := res[leaders[0]]
	if m.RSSKB <= 0 {
		t.Fatalf("tree RSS should be positive (leader+child), got %d", m.RSSKB)
	}
}

// collectProcTree gathers stats for the leaders' trees in one /proc pass.
func collectProcTree(leaders []int, parentOf map[int]int, stats map[int]treeStat, rss map[int]int64) {
	entries, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range entries {
		pid, err := strconv.Atoi(filepath.Base(dir))
		if err != nil {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue
		}
		st, ok := parseStatTree(string(body))
		if !ok {
			continue
		}
		parentOf[pid] = st.ppid
		stats[pid] = st
		if b, err := os.ReadFile(filepath.Join(dir, "status")); err == nil {
			rss[pid] = parseVmRSS(string(b))
		}
	}
}

// TestLinuxTreeSampleDelta pins the tree CPU delta math (cross-platform:
// pure function) and the RSS sum.
func TestLinuxTreeSampleDelta(t *testing.T) {
	mk := func(ppid, ticks int) treeStat {
		return treeStat{ppid: ppid, ticks: float64(ticks)}
	}
	stats := map[int]treeStat{
		100: mk(1, 200), 101: mk(100, 50), // leader + child
		102: mk(999, 999), // unrelated
	}
	rss := map[int]int64{100: 512, 101: 256, 102: 999}
	prev := map[int]float64{}

	// Baseline: CPU 0, RSS = tree sum.
	got, next := linuxTreeSample(prev, 100, []int{100}, stats, rss)
	m := got[100]
	if m.CPUPercent != 0 {
		t.Errorf("baseline CPU = %v, want 0", m.CPUPercent)
	}
	if m.RSSKB != 768 { // 512 + 256
		t.Errorf("tree RSS = %d, want 768 (shared pages double-count by design)", m.RSSKB)
	}

	// Advance BOTH members 100 ticks each: tree total Δ=200 → 200%.
	stats[100] = mk(1, 300)
	stats[101] = mk(100, 150)
	got2, _ := linuxTreeSample(next, 100, []int{100}, stats, rss)
	if got2[100].CPUPercent != 200 {
		t.Errorf("tree delta CPU = %v, want 200", got2[100].CPUPercent)
	}
}
