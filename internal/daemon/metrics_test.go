package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestPsSample pins the macOS backend parser (#17): field mapping,
// garbage/dead-line tolerance.
func TestPsSample(t *testing.T) {
	out := "  123  12.5  86016\n 456 0.0 4096\n\ngarbage line\n999 notanumber 100\n"
	got, err := psSample(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("parsed %d entries, want 2 (garbage skipped): %+v", len(got), got)
	}
	if m := got[123]; m.CPUPercent != 12.5 || m.RSSKB != 86016 {
		t.Errorf("pid 123: %+v", m)
	}
	if m := got[456]; m.CPUPercent != 0.0 || m.RSSKB != 4096 {
		t.Errorf("pid 456: %+v", m)
	}
}

// TestProcSampleLinuxMath pins the Linux CPU% delta math on synthetic
// /proc content (works cross-platform: pure function).
func TestProcSampleLinuxMath(t *testing.T) {
	mk := func(ticks int) string {
		// fields after ')': state(3) ... utime(14) stime(15)
		// after[] indexes: after[0]=state → utime=after[11], stime=after[12]
		return "1234 (cat) S 1 1 1 0 -1 4194560 0 0 0 0 " +
			itoa(ticks) + " " + itoa(ticks) + " 0 0 0 0 0 0 0 0 0"
	}
	prev := map[int]float64{}
	// First sample: baseline, CPU 0.
	bodies := map[int]struct {
		statBody   string
		statusBody string
	}{100: {statBody: mk(200), statusBody: "VmRSS:\t512 kB\n"}, 101: {statBody: mk(50), statusBody: "VmRSS:\t64 kB\n"}}
	got, next := procSampleLinux(prev, 100, bodies)
	if got[100].CPUPercent != 0 {
		t.Errorf("first sample should have CPU 0, got %v", got[100].CPUPercent)
	}
	if got[100].RSSKB != 512 || got[101].RSSKB != 64 {
		t.Errorf("RSS parse wrong: %+v", got)
	}
	// Second sample after 100 ticks total per proc (200→300): Δ=100 ticks
	// over the real elapsed window — the function divides by ticks/s only,
	// so the delta-based value here is (400-200)/100*100 = 200 for pid 100
	// (it had 200+200=400 total after mk(300)... wait: mk writes ticks
	// twice (utime+stime): mk(300) totals 600.
	bodies2 := map[int]struct {
		statBody   string
		statusBody string
	}{100: {statBody: mk(300), statusBody: "VmRSS:\t512 kB\n"}}
	got2, _ := procSampleLinux(next, 100, bodies2)
	// prev[100]=400 (200 utime + 200 stime), now=300+300=600 → Δ200/100*100=200%
	if got2[100].CPUPercent != 200 {
		t.Errorf("delta CPU = %v, want 200 (Δ200 ticks over 100 tps)", got2[100].CPUPercent)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// TestMetricsAppearInList: after a sample tick, a running job's metrics
// show up in List and terminal jobs have none (#17).
func TestMetricsAppearInList(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "sleep 8"},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Running, 2*time.Second)

	// Sampler ticks every 2s; allow up to 5s for the first sample.
	var met map[string]proto.JobMetric
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		met = list.Metrics
		if len(met) > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	m, ok := met[resp.Job.Hash]
	if !ok {
		t.Fatal("running job has no metrics after 5s")
	}
	if m.RSSKB <= 0 {
		t.Errorf("RSS should be positive, got %d", m.RSSKB)
	}
	if m.CPUPercent < 0 || m.CPUPercent > 1600 {
		t.Errorf("CPU%% out of sane range: %v", m.CPUPercent)
	}

	// Terminal jobs have no metrics. There is a brief teardown window
	// (state flips before the watcher removes the proc), so poll for
	// absence within one sample tick.
	_, _ = c.Stop(ctx, resp.Job.Hash)
	waitForJobState(t, c, resp.Job.Hash, job.Cancelled, 3*time.Second)
	deadline = time.Now().Add(3 * time.Second)
	gone := false
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		if _, live := list.Metrics[resp.Job.Hash]; !live {
			gone = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !gone {
		t.Error("terminal job still carrying metrics after 3s")
	}
}
