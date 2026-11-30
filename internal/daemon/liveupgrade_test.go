package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudflare/tableflip"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestLiveUpgradeE2E: the money path — a running job survives a daemon
// upgrade with the SAME pid, I/O intact, registry consistent (#67).
//
// Parent daemon (in-process, tableflip-wired) runs `sleep 30` via PTY;
// triggering OpUpgradeLive re-execs THIS TEST BINARY as the child
// daemon (TestMain short-circuits into runUpgradeChildMain). The child
// inherits the unix listener + PTY master, adopts the job, and serves;
// the parent daemon exits without touching the child process.
func TestLiveUpgradeE2E(t *testing.T) {
	if os.Getenv(upgradeChildEnv) == "1" {
		t.Skip("child mode")
	}
	dir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("HOME", dir)
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(state, "godo.sock")
	t.Setenv(upgradeChildSockEnv, sock)

	upg, err := tableflip.New(tableflip.Options{
		PIDFile:        sock + ".pid",
		UpgradeTimeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("tableflip.New: %v", err)
	}
	defer upg.Stop()

	d := New(sock)
	d.SetUpgrader(upg)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()
	waitForSocket(t, sock, 2*time.Second)

	c := proto.NewClient(sock)
	ctx2 := context.Background()
	resp, err := c.Run(ctx2, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	waitForQueueState(t, c, resp.Job.Hash, job.Running, 2*time.Second)
	pidBefore := resp.Job.PID
	if pidBefore <= 0 {
		t.Fatalf("no pid: %d", pidBefore)
	}

	// THE UPGRADE: blocks until the child daemon is Ready.
	if err := c.UpgradeLive(ctx2); err != nil {
		t.Fatalf("live upgrade: %v", err)
	}

	// Parent daemon has exited; child serves the same socket.
	waitForSocket(t, sock, 2*time.Second)
	c2 := proto.NewClient(sock)
	deadline := time.Now().Add(5 * time.Second)
	still := false
	var pidAfter int
	for time.Now().Before(deadline) {
		list, lerr := c2.List(ctx2)
		if lerr == nil {
			for _, j := range list.Jobs {
				if j.Hash == resp.Job.Hash {
					if j.State == job.Running && j.PID == pidBefore {
						still = true
						pidAfter = j.PID
					}
				}
			}
			if still {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !still {
		t.Fatalf("job did not survive upgrade (pid before=%d after=%d)", pidBefore, pidAfter)
	}

	// I/O flows: send a line into the adopted job's PTY; it echoes via
	// the PTY into the log (the mux durable sink is wired on adopt).
	if _, err := c2.Send(ctx2, resp.Job.Hash, []byte("post-upgrade\n")); err != nil {
		t.Fatalf("send to adopted job: %v", err)
	}
	// Read the log for the PTY echo (input is echoed by the kernel pty).
	logPath := filepath.Join(resp.Job.LogDir, "output.log")
	deadline = time.Now().Add(3 * time.Second)
	echoed := false
	for time.Now().Before(deadline) {
		body, _ := os.ReadFile(logPath)
		if len(body) > 0 && containsStr2(string(body), "post-upgrade") {
			echoed = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !echoed {
		t.Fatal("adopted job PTY not writable/readable after upgrade")
	}

	// Clean shutdown of the CHILD daemon via RPC (stops the job too).
	shCtx, shCancel := context.WithTimeout(ctx2, 5*time.Second)
	defer shCancel()
	_ = c2.Shutdown(shCtx)

	// Parent Run must have returned (live-upgrade exit path).
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("parent daemon Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("parent daemon did not exit after handoff")
	}
	cancel()
}

func containsStr2(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
