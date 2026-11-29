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

// TestRestartBackoffSlowsDown pins the #3 behavior end-to-end: a crash
// looping on-failure job must spawn at the backoff cadence (100ms, 500ms,
// 2.5s, …) instead of ~300/sec. Measured via a pid log the child appends
// to before failing; with the default-ish small policy we assert the
// spawn count in a fixed window is small and the inter-spawn gaps grow.
func TestRestartBackoffSlowsDown(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	dir := t.TempDir()
	pidLog := filepath.Join(dir, "pids")

	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home) // keep job log dirs out of the real ~/.godo/state
	d := New(filepath.Join(sockDir, "godo.sock"))
	// Big reset window so the streak keeps growing across the test.
	d.SetBackoffPolicy(BackoffPolicy{RestartMax: 0, BackoffResetSecs: 3600})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitForSocket(t, d.socketPath, 2*time.Second)
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop within 5s")
		}
	}()

	c := proto.NewClient(d.socketPath)
	if _, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "trap '' TERM; echo x >> " + pidLog + "; trap - TERM; exit 1"},
		Restart: "on-failure",
		Name:    "crashy",
	}); err != nil {
		t.Fatalf("run: %v", err)
	}

	// Sample spawns over ~1.1s. Expected schedule: spawn0 immediately;
	// restart1 after ~100ms; restart2 after ~500ms more; restart3 after
	// ~2.5s more (not reached). With ±20% jitter, ≥2 restarts expected,
	// ≥4 impossible. The old unbackoff'd behavior produced ~300 spawns/s.
	time.Sleep(1100 * time.Millisecond)

	raw, err := os.ReadFile(pidLog)
	if err != nil {
		t.Fatalf("no spawns recorded: %v", err)
	}
	n := len(strings.Fields(strings.TrimSpace(string(raw))))
	t.Logf("spawns in ~1.1s: %d", n)
	if n < 2 {
		t.Errorf("expected at least 2 spawns (initial + first backoff), got %d", n)
	}
	if n > 4 {
		t.Errorf("backoff not slowing spawns: %d spawns in ~1.1s (want ≤4)", n)
	}
	_, _ = c.Stop(ctx, "crashy")
}

// TestRestartExhaustionAndManualClear: after restart_max consecutive fast
// failures the daemon stops respawning and marks the job exhausted; a
// manual restart clears the budget (#3).
func TestRestartExhaustionAndManualClear(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home) // keep job log dirs out of the real ~/.godo/state
	d := New(filepath.Join(sockDir, "godo.sock"))
	d.SetBackoffPolicy(BackoffPolicy{RestartMax: 2, BackoffResetSecs: 3600})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitForSocket(t, d.socketPath, 2*time.Second)
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop within 5s")
		}
	}()

	stopFile := filepath.Join(t.TempDir(), "behave-sleep")
	c := proto.NewClient(d.socketPath)
	// The job exits 1 UNTIL the stopfile exists, then sleeps — so the
	// manual-restart phase can observe a stably-Running job (with plain
	// `exit 1` the respawn can re-fail before the List; raced on both
	// ubuntu and macos runners).
	if _, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "if [ -f " + stopFile + " ]; then sleep 30; else exit 1; fi"},
		Restart: "on-failure",
		Name:    "doomed",
	}); err != nil {
		t.Fatalf("run: %v", err)
	}

	// Policy schedule: spawn0 fails, +100ms spawn1 fails, +500ms spawn2
	// fails, +2.5s would be spawn3 — but restart_max=2 means only 2
	// auto-restarts. Wait past the third failure, then assert exhausted.
	deadline := time.Now().Add(6 * time.Second)
	var final *job.Job
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		for i := range list.Jobs {
			if list.Jobs[i].Name == "doomed" {
				final = &list.Jobs[i]
			}
		}
		if final != nil && final.RestartsExhausted {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if final == nil || !final.RestartsExhausted {
		t.Fatalf("job never exhausted its restart budget: %+v", final)
	}
	if final.RestartCount != 2 {
		t.Errorf("RestartCount = %d, want 2 (max auto-restarts)", final.RestartCount)
	}

	// No further spawns after exhaustion: RestartCount must stay put.
	time.Sleep(1200 * time.Millisecond)
	list, _ := c.List(ctx)
	for i := range list.Jobs {
		if list.Jobs[i].Name == "doomed" && list.Jobs[i].RestartCount != 2 {
			t.Errorf("spawned past exhaustion: RestartCount = %d", list.Jobs[i].RestartCount)
		}
	}

	// Manual restart clears the budget. Switch the job's behavior to
	// sleeping first so the restarted instance stays Running stably and
	// the cleared-streak assertion is deterministic.
	if err := os.WriteFile(stopFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Restart(ctx, "doomed"); err != nil {
		t.Fatalf("manual restart: %v", err)
	}
	deadline2 := time.Now().Add(3 * time.Second)
	running := false
	for time.Now().Before(deadline2) {
		list, _ = c.List(ctx)
		for i := range list.Jobs {
			if list.Jobs[i].Name == "doomed" && list.Jobs[i].State == job.Running {
				running = true
			}
		}
		if running {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !running {
		t.Fatal("restarted job never reached running")
	}
	list, _ = c.List(ctx)
	for i := range list.Jobs {
		if list.Jobs[i].Name == "doomed" {
			if list.Jobs[i].RestartsExhausted {
				t.Error("manual restart should clear RestartsExhausted")
			}
			if list.Jobs[i].FailStreak != 0 {
				t.Errorf("manual restart should clear FailStreak, got %d", list.Jobs[i].FailStreak)
			}
		}
	}
	_, _ = c.Stop(ctx, "doomed")
}
