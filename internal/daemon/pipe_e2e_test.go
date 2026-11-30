package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestPipeE2EEndToEnd: A's stdout flows into B's stdin live. A echoes
// stdin with a prefix; B copies stdin to stdout. send into A -> A
// writes "A:hello" -> pipe -> B writes "A:hello" into its log.
func TestPipeE2EEndToEnd(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()
	c := proto.NewClient(sock)
	ctx := context.Background()

	a, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", `while IFS= read -r line; do echo "A:$line"; done`},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, a.Job.Hash, job.Running, 2*time.Second)

	b, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", `while IFS= read -r line; do echo "B-got:$line"; done`},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, b.Job.Hash, job.Running, 2*time.Second)

	if _, err := c.Pipe(ctx, a.Job.Hash, b.Job.Hash); err != nil {
		t.Fatalf("pipe: %v", err)
	}

	// Inject into A; A echoes through the pipe into B.
	if _, err := c.Send(ctx, a.Job.Hash, []byte("hello\n")); err != nil {
		t.Fatalf("send: %v", err)
	}

	// Poll B's log for the piped line.
	logPath := filepath.Join(b.Job.LogDir, "output.log")
	deadline := time.Now().Add(3 * time.Second)
	found := ""
	for time.Now().Before(deadline) {
		body, _ := os.ReadFile(logPath)
		if strings.Contains(string(body), "B-got:A:hello") {
			found = string(body)
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if found == "" {
		body, _ := os.ReadFile(logPath)
		t.Fatalf("piped data never reached B: log=%q", body)
	}

	// List carries the edges (PIPES column data).
	list, _ := c.List(ctx)
	sawFrom, sawTo := false, false
	for _, j := range list.Jobs {
		if j.Hash == a.Job.Hash && len(j.PipedTo) == 1 && j.PipedTo[0] == b.Job.Hash {
			sawFrom = true
		}
		if j.Hash == b.Job.Hash && len(j.PipedFrom) == 1 && j.PipedFrom[0] == a.Job.Hash {
			sawTo = true
		}
	}
	if !sawFrom || !sawTo {
		t.Fatalf("pipe edges missing from list: sawFrom=%v sawTo=%v", sawFrom, sawTo)
	}

	// Unpipe: further sends must NOT reach B.
	if _, err := c.Unpipe(ctx, a.Job.Hash, b.Job.Hash); err != nil {
		t.Fatalf("unpipe: %v", err)
	}
	before := logLen(t, logPath)
	if _, err := c.Send(ctx, a.Job.Hash, []byte("after-unpipe\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if after := logLen(t, logPath); after != before {
		t.Fatalf("data flowed after unpipe (%d -> %d bytes)", before, after)
	}
}

func logLen(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// TestPipeE2ECycleAndSelfRefusal via the API.
func TestPipeE2ECycleAndSelfRefusal(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()
	c := proto.NewClient(sock)
	ctx := context.Background()

	a, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 5"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 5"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Pipe(ctx, a.Job.Hash, a.Job.Hash); err == nil {
		t.Error("self-pipe must be refused")
	}
	if _, err := c.Pipe(ctx, a.Job.Hash, b.Job.Hash); err != nil {
		t.Fatalf("first pipe: %v", err)
	}
	if _, err := c.Pipe(ctx, b.Job.Hash, a.Job.Hash); err == nil {
		t.Error("cycle must be refused")
	}
	if _, err := c.Pipe(ctx, a.Job.Hash, b.Job.Hash); err == nil {
		t.Error("duplicate pipe must be refused")
	}
}
