package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

func mkFinished(hash, name string, exitedDaysAgo float64, cron bool, now time.Time) job.Job {
	j := job.New("/bin/true", nil)
	j.Hash = hash
	j.Name = name
	j.State = job.Completed
	j.ExitedAt = now.Add(time.Duration(-exitedDaysAgo * 24 * float64(time.Hour)))
	if cron {
		j.CronSchedule = "@daily"
	}
	return *j
}

// TestSweepCandidates pins the selection rules for #7: age/count caps,
// cron-specific limits, and the hard guard on live states.
func TestSweepCandidates(t *testing.T) {
	now := time.Now()

	t.Run("age_and_cron_rules", func(t *testing.T) {
		cfg := config.ResolveRetention(config.RetentionConfig{
			MaxAgeDays:     30,
			CronKeep:       2,
			CronMaxAgeDays: 7,
		})
		jobs := []job.Job{
			mkFinished("old1", "old-adhoc", 40, false, now), // >30d → sweep
			mkFinished("new1", "recent-1", 1, false, now),   // keep
			mkFinished("new2", "recent-2", 2, false, now),   // keep
			mkFinished("cron-old1", "t@1", 8, true, now),    // cron >7d → sweep
			mkFinished("cron-old2", "t@2", 2, true, now),    // cron recent, keep#1
			mkFinished("cron-old3", "t@3", 3, true, now),    // cron recent, keep#2
			mkFinished("cron-over", "t@4", 4, true, now),    // cron 3rd → sweep (cron_keep 2)
			{Hash: "live1", Name: "running", State: job.Running, ExitedAt: now.AddDate(0, 0, -100)},
			{Hash: "live2", Name: "paused", State: job.Paused, ExitedAt: now.AddDate(0, 0, -100)},
			{Hash: "live3", Name: "pending", State: job.Pending},
		}
		got := sweepCandidates(jobs, cfg, now)
		hashes := map[string]bool{}
		for _, j := range got {
			hashes[j.Hash] = true
		}
		want := []string{"old1", "cron-old1", "cron-over"}
		if len(got) != len(want) {
			t.Fatalf("selected %d candidates (%v), want %d", len(got), hashes, len(want))
		}
		for _, h := range want {
			if !hashes[h] {
				t.Errorf("expected %s in sweep set, got %v", h, hashes)
			}
		}
		for _, live := range []string{"live1", "live2", "live3", "new1", "new2", "cron-old2", "cron-old3"} {
			if hashes[live] {
				t.Errorf("%s must never be swept", live)
			}
		}
	})

	t.Run("max_jobs_count_cap", func(t *testing.T) {
		cfg := config.ResolveRetention(config.RetentionConfig{MaxJobs: 3})
		var jobs []job.Job
		for i := 0; i < 5; i++ {
			jobs = append(jobs, mkFinished(fmt.Sprintf("h%d", i), fmt.Sprintf("j%d", i), float64(i), false, now))
		}
		got := sweepCandidates(jobs, cfg, now)
		if len(got) != 2 {
			t.Fatalf("max_jobs=3 over 5 finished: selected %d, want 2 oldest", len(got))
		}
		for _, j := range got {
			if j.Name == "j0" || j.Name == "j1" {
				t.Errorf("%s is among the 3 newest and must be kept", j.Name)
			}
		}
	})
}

// TestBootSweepsOrphansAndRetention: a seeded registry with aged entries
// plus hash-named orphan dirs gets cleaned at boot; live jobs and their
// dirs survive (#7).
func TestBootSweepsOrphansAndRetention(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	stateDir := filepath.Dir(filepath.Join(sockDir, "godo.sock"))

	// Seed the on-disk registry BEFORE the daemon loads it.
	now := time.Now()
	old := mkFinished(fmt.Sprintf("%064d", 1), "ancient", 60, false, now)
	fresh := mkFinished(fmt.Sprintf("%064d", 2), "fresh", 1, false, now)
	if err := SaveRegistry(stateDir, func() *Registry {
		r := NewRegistry()
		_ = r.Add(&old)
		_ = r.Add(&fresh)
		return r
	}()); err != nil {
		t.Fatal(err)
	}

	// Orphan dir: hash-named, no registry entry. Plus a live job's dir that
	// must survive.
	orphan := filepath.Join(stateDir, fmt.Sprintf("%064d", 3))
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	liveDir := filepath.Join(stateDir, fresh.Hash)
	if err := os.MkdirAll(liveDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Non-hash junk must never be touched.
	junk := filepath.Join(stateDir, "godo.sock.lock")
	if err := os.WriteFile(junk, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	d := New(filepath.Join(sockDir, "godo.sock"))
	d.SetRetention(config.RetentionConfig{MaxAgeDays: 30})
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

	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphan dir should be swept at boot: %v", err)
	}
	if _, err := os.Stat(junk); err != nil {
		t.Errorf("non-hash files must survive: %v", err)
	}

	list, err := proto.NewClient(d.socketPath).List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]job.State{}
	for _, j := range list.Jobs {
		states[j.Name] = j.State
	}
	if _, ok := states["ancient"]; ok {
		t.Error("60-day-old finished job should have been swept (max_age_days=30)")
	}
	if st, ok := states["fresh"]; !ok || st != job.Completed {
		t.Errorf("recent job must survive, got %+v", states)
	}
	if _, err := os.Stat(liveDir); err != nil {
		t.Errorf("recent job's log dir must survive: %v", err)
	}
}

// TestPruneRPC: dry run reports without deleting; apply deletes (#7).
// The daemon is held directly so the test targets ITS state dir (never
// the real user one).
func TestPruneRPC(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home) // keep job log dirs out of the real ~/.godo/state
	d := New(filepath.Join(sockDir, "godo.sock"))
	ctx0, cancel0 := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx0) }()
	waitForSocket(t, d.socketPath, 2*time.Second)
	defer func() {
		cancel0()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop within 5s")
		}
	}()

	sock := d.socketPath
	c := proto.NewClient(sock)
	ctx := context.Background()

	// Two finished jobs, two orphan dirs.
	for i := 0; i < 2; i++ {
		resp, err := c.Run(ctx, proto.RunRequest{
			Command: "/bin/sh",
			Args:    []string{"-c", "true"},
			Name:    fmt.Sprintf("done-%d", i),
		})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		// wait for completion via list
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			list, _ := c.List(ctx)
			found := false
			for _, j := range list.Jobs {
				if j.Hash == resp.Job.Hash && j.State == job.Completed {
					found = true
				}
			}
			if found {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	// Orphans (hash-shaped names the registry doesn't know) in the
	// daemon's own temp state dir.
	for _, h := range []string{fmt.Sprintf("%064d", 7), fmt.Sprintf("%064d", 8)} {
		_ = os.MkdirAll(filepath.Join(d.stateDir, h), 0o700)
	}

	dry, err := c.Prune(ctx, false)
	if err != nil {
		t.Fatalf("prune dry: %v", err)
	}
	if !dry.DryRun {
		t.Error("default prune must be a dry run")
	}
	if dry.OrphanDirs != 2 {
		t.Errorf("dry run: orphan dirs = %d, want 2", dry.OrphanDirs)
	}

	applied, err := c.Prune(ctx, true)
	if err != nil {
		t.Fatalf("prune apply: %v", err)
	}
	if applied.OrphanDirs != 2 {
		t.Errorf("apply: orphan dirs = %d, want 2", applied.OrphanDirs)
	}
	// Second run: nothing left.
	again, err := c.Prune(ctx, true)
	if err != nil {
		t.Fatalf("prune again: %v", err)
	}
	if again.OrphanDirs != 0 || again.Jobs != 0 {
		t.Errorf("second prune should find nothing, got orphans=%d jobs=%d", again.OrphanDirs, again.Jobs)
	}
}
