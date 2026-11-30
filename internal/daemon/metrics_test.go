package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestDescendants pins the DFS: chains, branches, orphan parents, and a
// missing root (root still returned; its children attach by ppid).
func TestDescendants(t *testing.T) {
	parentOf := map[int]int{
		101: 100, 102: 100, // direct children
		201: 101,  // grandchild
		301: 9999, // orphan: parent outside the map
	}
	got := descendants(parentOf, 100)
	set := map[int]bool{}
	for _, pid := range got {
		set[pid] = true
	}
	for _, want := range []int{100, 101, 102, 201} {
		if !set[want] {
			t.Errorf("descendants(100) missing %d: %v", want, got)
		}
	}
	if set[301] {
		t.Errorf("orphan 301 must not attach to tree: %v", got)
	}
	// Missing root: still returns root so a tree with only-live-children
	// reports a sum.
	got = descendants(parentOf, 500)
	if len(got) != 1 || got[0] != 500 {
		t.Errorf("missing root handling: %v", got)
	}
}

// TestAggregateTree pins sum-with-zero semantics: leaders whose members
// are all missing still report a zero entry.
func TestAggregateTree(t *testing.T) {
	sample := map[int]proto.JobMetric{
		100: {CPUPercent: 1, RSSKB: 10},
		101: {CPUPercent: 2, RSSKB: 20},
	}
	trees := map[int][]int{
		100: {100, 101},
		200: {200}, // leader invisible this tick
	}
	got := aggregateTree(sample, trees)
	if got[100].CPUPercent != 3 || got[100].RSSKB != 30 {
		t.Errorf("sum: %+v", got[100])
	}
	if got[200] != (proto.JobMetric{}) {
		t.Errorf("invisible leader should be a zero entry: %+v", got[200])
	}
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
