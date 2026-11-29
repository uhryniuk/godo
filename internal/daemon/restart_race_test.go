package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestRestartHammerNoDoubleSpawn is the #6 stress test: hammer restarts on
// a short-lived job with a restart policy while a sampler continuously
// checks the invariant "at most one live proc per job". Asserts the procs
// map never holds two entries for the same job (the old delete-before-
// update teardown could transiently violate this and let handleRestart
// spawn a second process), that the final registry state is consistent,
// and that total spawns stay within the theoretical bound (no policy
// double-spawn burst). Runs under -race in CI.
func TestRestartHammerNoDoubleSpawn(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test")
	}
	dir := t.TempDir()
	pidLog := filepath.Join(dir, "pids")
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	// Daemon held directly so the test can inspect runner.procs (#6).
	// HOME pinned to a short temp dir (job log dirs must not land in the
	// real ~/.godo/state), socket in a separate short path — long test
	// names overflow macOS sun_path (see startDaemon).
	home, err := os.MkdirTemp("", "gdh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	d := New(filepath.Join(sockDir, "godo.sock"))
	_ = d // placeholder
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitForSocket(t, d.socketPath, 2*time.Second)
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop within 5s of cancel")
		}
	}()

	c := proto.NewClient(d.socketPath)

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		// trap TERM during the write so a restart racing the spawn can't
		// kill the child pre-write (they spawn faster than sh starts);
		// every spawn therefore lands in the pid log.
		Args: []string{"-c", "trap '' TERM; echo $$ >> " + pidLog + "; trap - TERM; sleep 0.02; exit 1"},
		Name: "hammer",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	hash := resp.Job.Hash

	// Continuous invariant sampler: procs map must never hold two entries
	// for this single job.
	var maxProcs int32
	stopSampler := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopSampler:
				return
			default:
			}
			d.runner.mu.Lock()
			n := len(d.runner.procs)
			d.runner.mu.Unlock()
			for {
				old := atomic.LoadInt32(&maxProcs)
				if int32(n) <= old || atomic.CompareAndSwapInt32(&maxProcs, old, int32(n)) {
					break
				}
			}
			time.Sleep(time.Millisecond)
		}
	}()

	const iterations = 60
	for i := 0; i < iterations; i++ {
		if _, err := c.Restart(ctx, "hammer"); err != nil {
			close(stopSampler)
			t.Fatalf("iteration %d: restart: %v", i, err)
		}
		// 5ms beat: without it, restarts arrive faster than fork+exec and
		// children are TERM'd before sh starts (verified: <1.6ms/iter kills
		// every child pre-exec). 200 restarts/sec is still far beyond any
		// real use, and the sampler watches the invariant continuously.
		time.Sleep(5 * time.Millisecond)
	}
	close(stopSampler)

	// Settle to a terminal state.
	_, _ = c.Stop(ctx, "hammer")
	deadline := time.Now().Add(3 * time.Second)
	var final *job.Job
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		final = findJob(list.Jobs, hash)
		if final != nil && final.State != job.Running && final.State != job.Pending {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final == nil {
		t.Fatal("job vanished from registry")
	}

	if m := atomic.LoadInt32(&maxProcs); m > 1 {
		t.Errorf("procs map held %d entries for a single job (want ≤1) — restart race", m)
	}

	// Final state consistency: Running implies PID set; terminal implies
	// the recorded PID is dead eventually (jobs keep their last PID by
	// design — the watcher never zeroes it).
	if final.State == job.Running && final.PID == 0 {
		t.Errorf("running state with PID 0")
	}
	if final.State != job.Running && final.PID != 0 {
		dead := false
		for now := time.Now(); time.Now().Before(now.Add(2 * time.Second)); {
			if err := syscall.Kill(final.PID, 0); err != nil {
				dead = true
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !dead {
			t.Errorf("terminal state %s but PID %d still alive", final.State, final.PID)
		}
	}

	// Spawn bound: per iteration at most initial + policy respawn + restart.
	raw, err := os.ReadFile(pidLog)
	if err != nil {
		t.Fatalf("read pid log: %v (children were killed before writing — sampling still validated)", err)
	}
	pids := strings.Fields(strings.TrimSpace(string(raw)))
	unique := map[string]bool{}
	for _, p := range pids {
		unique[p] = true
	}
	bound := 3 * (iterations + 1)
	if len(unique) > bound {
		t.Errorf("spawn burst: %d unique PIDs > bound %d (double-spawn?)", len(unique), bound)
	}
	t.Logf("iterations=%d observed spawns=%d max_concurrent_procs=%d final=%s/%d",
		iterations, len(unique), atomic.LoadInt32(&maxProcs), final.State, final.ExitCode)
}

func findJob(jobs []job.Job, hash string) *job.Job {
	for i := range jobs {
		if jobs[i].Hash == hash {
			return &jobs[i]
		}
	}
	return nil
}
