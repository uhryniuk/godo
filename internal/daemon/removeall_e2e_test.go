package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestRemoveAll: --all (no force) removes terminal + queued, keeps
// running; --force removes everything. Pipe edges cleaned off survivors.
func TestRemoveAll(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()
	c := proto.NewClient(sock)
	ctx := context.Background()

	// running (stays without force), completed, failed-ish (cancelled), queued.
	run, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, run.Job.Hash, job.Running, 2*time.Second)
	done, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "exit 0"}})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, done.Job.Hash, job.Completed, 2*time.Second)
	cancelled, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Stop(ctx, cancelled.Job.Hash)
	waitForQueueState(t, c, cancelled.Job.Hash, job.Cancelled, 2*time.Second)

	// Pipe between running job and done job: survivor must lose the edge.
	if _, err := c.Pipe(ctx, run.Job.Hash, done.Job.Hash); err != nil {
		t.Fatal(err)
	}

	n, err := c.RemoveAll(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 { // completed + cancelled; running kept
		t.Fatalf("removed %d, want 2 (terminal only)", n)
	}
	list, _ := c.List(ctx)
	if len(list.Jobs) != 1 || list.Jobs[0].Hash != run.Job.Hash {
		t.Fatalf("running job must survive: %+v", list.Jobs)
	}
	if len(list.Jobs[0].PipedTo) != 0 {
		t.Errorf("survivor keeps stale pipe edge: %+v", list.Jobs[0].PipedTo)
	}

	// Force: everything goes.
	n, err = c.RemoveAll(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("force removed %d, want 1", n)
	}
	list, _ = c.List(ctx)
	if len(list.Jobs) != 0 {
		t.Fatalf("registry not empty: %+v", list.Jobs)
	}
}
