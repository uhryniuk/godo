package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// startQueuedDaemon: startDaemon + SetQueues wired exactly like
// cmd/daemon.go does from [queues] config (defs passed explicitly since
// New() doesn't read config — the cmd layer owns that).
func startQueuedDaemon(t *testing.T, defs map[string]int) (string, func()) {
	t.Helper()
	return startDaemonWithQueues(t, defs)
}

// waitForQueueState polls until the job reaches the given state.
func waitForQueueState(t *testing.T, c *proto.Client, hash string, want job.State, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		list, err := c.List(context.Background())
		if err == nil {
			for _, j := range list.Jobs {
				if j.Hash == hash && j.State == want {
					return
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("job %s did not reach %s in %s", hash[:8], want, timeout)
}

// TestQueueE2EParity: without --queue nothing changes (v1.7 parity).
func TestQueueE2EParity(t *testing.T) {
	sock, stop := startQueuedDaemon(t, nil)
	defer stop()
	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 3"}})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, resp.Job.Hash, job.Running, 2*time.Second)
}

// TestQueueE2ESubmitWaitsThenDrains: cap 1; first runs, second queues;
// first exits, second starts. queue ls reports the shape.
func TestQueueE2ESubmitWaitsThenDrains(t *testing.T) {
	sock, stop := startQueuedDaemon(t, map[string]int{"builds": 1})
	defer stop()
	c := proto.NewClient(sock)
	ctx := context.Background()

	first, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh", Args: []string{"-c", "sleep 2"},
		Queue: "builds",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, first.Job.Hash, job.Running, 2*time.Second)

	second, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh", Args: []string{"-c", "sleep 0.2"},
		Queue: "builds",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, second.Job.Hash, job.Queued, 2*time.Second)

	ql, err := c.QueueList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ql.Queues) != 1 || ql.Queues[0].Name != "builds" ||
		ql.Queues[0].Running != 1 || ql.Queues[0].Waiting != 1 {
		t.Fatalf("queue ls: %+v", ql.Queues)
	}

	// First exits; second must start (drain).
	waitForQueueState(t, c, second.Job.Hash, job.Running, 4*time.Second)

	// Unknown queue rejected at submit.
	if _, err := c.Run(ctx, proto.RunRequest{Command: "/bin/true", Queue: "nope"}); err == nil {
		t.Error("submitting to an undefined queue must fail")
	}
}

// TestQueueE2EPauseBlocksResumeDrains: a paused queue parks new submits;
// resume drains exactly to capacity.
func TestQueueE2EPauseBlocksResumeDrains(t *testing.T) {
	sock, stop := startQueuedDaemon(t, map[string]int{"deploys": 1})
	defer stop()
	c := proto.NewClient(sock)
	ctx := context.Background()

	if _, err := c.QueuePause(ctx, "deploys"); err != nil {
		t.Fatal(err)
	}

	a, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 5"}, Queue: "deploys"})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, a.Job.Hash, job.Queued, 2*time.Second)

	if _, err := c.QueueResume(ctx, "deploys"); err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, a.Job.Hash, job.Running, 2*time.Second)
}

// TestQueueE2EPersistenceAcrossRestart: a queued job survives a daemon
// restart and drains on the next boot.
func TestQueueE2EPersistenceAcrossRestart(t *testing.T) {
	dir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("HOME", dir)
	sock := filepath.Join(dir, "godo.sock")

	runDaemon := func() (context.CancelFunc, chan error) {
		d := New(sock)
		defs, _ := config.ResolveQueues(config.QueuesConfig{"builds": {MaxParallel: 1}})
		d.SetQueues(defs)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		waitForSocket(t, sock, 2*time.Second)
		return cancel, done
	}

	cancel1, done1 := runDaemon()
	c := proto.NewClient(sock)
	ctx := context.Background()

	// Fill the slot with a longer job, then queue a second.
	first, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}, Queue: "builds"})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, first.Job.Hash, job.Running, 2*time.Second)
	second, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 0.2"}, Queue: "builds"})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, second.Job.Hash, job.Queued, 2*time.Second)

	// Restart the daemon: the queued job's line must survive.
	cancel1()
	select {
	case <-done1:
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not stop")
	}
	cancel2, done2 := runDaemon()
	defer func() {
		cancel2()
		select {
		case <-done2:
		case <-time.After(3 * time.Second):
		}
	}()

	c2 := proto.NewClient(sock)
	// Still queued after restart (slot still occupied by the persisted
	// running job? No — plain restart reaps running jobs to Failed,
	// freeing the slot, so the queued job DRAINS on boot).
	waitForQueueState(t, c2, second.Job.Hash, job.Running, 4*time.Second)
	_ = c2
}

// TestQueueE2EStopQueued: stopping a queued job cancels it without a
// process ever existing.
func TestQueueE2EStopQueued(t *testing.T) {
	sock, stop := startQueuedDaemon(t, map[string]int{"builds": 1})
	defer stop()
	c := proto.NewClient(sock)
	ctx := context.Background()

	first, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 4"}, Queue: "builds"})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, first.Job.Hash, job.Running, 2*time.Second)
	second, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 1"}, Queue: "builds"})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, second.Job.Hash, job.Queued, 2*time.Second)

	if _, err := c.Stop(ctx, second.Job.Hash); err != nil {
		t.Fatalf("stop queued: %v", err)
	}
	waitForQueueState(t, c, second.Job.Hash, job.Cancelled, 2*time.Second)

	// First exits; nothing else to admit.
	time.Sleep(300 * time.Millisecond)
	_ = config.InitConfig
}
