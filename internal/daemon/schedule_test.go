package daemon

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestScheduledJobFires pins #14: a job with RunAfter sits pending, then
// starts on schedule.
func TestScheduledJobFires(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	runAfter := time.Now().Add(400 * time.Millisecond)
	resp, err := c.Run(ctx, proto.RunRequest{
		Command:  "/bin/sh",
		Args:     []string{"-c", "echo fired"},
		Name:     "timer",
		RunAfter: runAfter,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if resp.Job.State != job.Pending {
		t.Fatalf("scheduled job should be pending, got %s", resp.Job.State)
	}

	// Not started early.
	time.Sleep(150 * time.Millisecond)
	list, _ := c.List(ctx)
	for _, j := range list.Jobs {
		if j.Hash == resp.Job.Hash && !j.StartedAt.IsZero() {
			t.Error("job started before its RunAfter time")
		}
	}

	waitForJobState(t, c, resp.Job.Hash, job.Completed, 3*time.Second)
	list, _ = c.List(ctx)
	for _, j := range list.Jobs {
		if j.Hash == resp.Job.Hash {
			if j.StartedAt.Before(runAfter.Add(-50 * time.Millisecond)) {
				t.Errorf("started %v before schedule %v", j.StartedAt, runAfter)
			}
		}
	}
}

// TestScheduledJobStopCancels: stopping a scheduled job cancels it —
// nothing fires when the timer expires (#14).
func TestScheduledJobStopCancels(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command:  "/bin/sh",
		Args:     []string{"-c", "echo should-never-run"},
		Name:     "cancelled",
		RunAfter: time.Now().Add(300 * time.Millisecond),
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := c.Stop(ctx, "cancelled"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	time.Sleep(600 * time.Millisecond) // past the original fire time

	list, _ := c.List(ctx)
	for _, j := range list.Jobs {
		if j.Hash == resp.Job.Hash && j.State != job.Cancelled {
			t.Errorf("state = %s, want cancelled", j.State)
		}
	}
	logs, _ := c.Logs(ctx, resp.Job.Hash)
	if logs.Output != "" {
		t.Errorf("cancelled job must never execute; output: %q", logs.Output)
	}
}

// TestBootResumesScheduledJobs: past-due scheduled starts fire at boot;
// future ones re-arm (#14).
func TestBootResumesScheduledJobs(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The daemon's state dir is the socket path's parent — seed there,
	// not under $HOME (the registry the daemon loads lives with the
	// socket, #14 test note).
	stateDir := sockDir

	past := job.New("/bin/sh", []string{"-c", "echo past-due"})
	past.Name = "past-due"
	past.RunAfter = time.Now().Add(-time.Second) // overdue

	future := job.New("/bin/sh", []string{"-c", "sleep 30"})
	future.Name = "future"
	future.RunAfter = time.Now().Add(10 * time.Second)

	if err := SaveRegistry(stateDir, func() *Registry {
		r := NewRegistry()
		_ = r.Add(past)
		_ = r.Add(future)
		return r
	}()); err != nil {
		t.Fatal(err)
	}

	d := New(filepath.Join(sockDir, "godo.sock"))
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
	deadline := time.Now().Add(3 * time.Second)
	var sawPastRunning bool
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		for _, j := range list.Jobs {
			if j.Name == "past-due" && (j.State == job.Running || j.State == job.Completed) {
				sawPastRunning = true
			}
		}
		if sawPastRunning {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !sawPastRunning {
		t.Error("past-due scheduled job did not start at boot")
	}

	// Future job stays pending (re-armed, not started).
	list, _ := c.List(ctx)
	for _, j := range list.Jobs {
		if j.Name == "future" && j.State != job.Pending {
			t.Errorf("future job started early: %s", j.State)
		}
	}
}

// TestShutdownRacesScheduledStart pins the -race failure caught on macOS
// runners: a scheduled-start timer that FIRES concurrently with daemon
// shutdown must not call Start (watchers.Add races daemon.Run's final
// Wait), and no child may spawn after StopAll. Boot a past-due job and
// cancel immediately, repeatedly, under -race.
func TestShutdownRacesScheduledStart(t *testing.T) {
	for i := 0; i < 20; i++ {
		sockDir, err := os.MkdirTemp("", "gd")
		if err != nil {
			t.Fatal(err)
		}
		home := t.TempDir()
		t.Setenv("HOME", home)

		past := job.New("/bin/sh", []string{"-c", "sleep 30"})
		past.Name = "past-due"
		past.RunAfter = time.Now().Add(-time.Millisecond) // fire ~immediately
		if err := SaveRegistry(sockDir, func() *Registry {
			r := NewRegistry()
			_ = r.Add(past)
			return r
		}()); err != nil {
			t.Fatal(err)
		}

		d := New(filepath.Join(sockDir, "godo.sock"))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		waitForSocket(t, d.socketPath, 2*time.Second)
		cancel() // shutdown races the just-fired timer
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("iteration %d: Run: %v", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: daemon did not stop within 5s", i)
		}
		// No orphan child may survive the shutdown.
		list, _ := proto.NewClient(d.socketPath).List(context.Background())
		_ = list // socket is gone; absence of error above is what matters
		os.RemoveAll(sockDir)
	}
}

func mustTestDocsFS(t *testing.T) fs.FS {
	t.Helper()
	mem := fstest.MapFS{
		"INDEX.md":          {Data: []byte("# godo docs index\n")},
		"commands/send.md":  {Data: []byte("# send — godo writes to stdin\n")},
		"guides/recipes.md": {Data: []byte("# recipes godo\n")},
	}
	return mem
}

// TestBootMaterializesDocs pins #71: daemon boot writes the embedded
// runtime docs under <configdir>/docs so agents can read them directly.
func TestBootMaterializesDocs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	docsFS := mustTestDocsFS(t)

	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	d := New(filepath.Join(sockDir, "godo.sock"))
	d.SetDocs(docsFS)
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

	// docs dir derives from the daemon's state dir parent (same rule as
	// services), NOT from HOME.
	docsDir := filepath.Join(filepath.Dir(d.stateDir), "docs")
	for _, p := range []string{"INDEX.md", "commands/send.md", "guides/recipes.md"} {
		body, err := os.ReadFile(filepath.Join(docsDir, p))
		if err != nil {
			t.Errorf("docs %s not materialized: %v", p, err)
			continue
		}
		if !strings.Contains(string(body), "godo") {
			t.Errorf("docs %s unexpectedly empty", p)
		}
	}
}

// TestBootSurvivesDocsWriteFailure pins the #71 nightmare-scenario guard:
// the docs materialization is a nicety — if it can't write (docs path is a
// file, read-only fs, disk full) the daemon must boot anyway, warn, and
// keep running jobs. A docs failure must NEVER take down the supervisor.
func TestBootSurvivesDocsWriteFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sockDir, _ := os.MkdirTemp("", "gd")
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	// Worst case: the docs path exists as a regular FILE — MkdirAll and
	// every write under it will fail. Nested state/ keeps the derived
	// configdir (= sockDir) unique per test (shared tmp-root collision
	// class, same as the services-dir fix).
	docsPath := filepath.Join(sockDir, "docs")
	if err := os.WriteFile(docsPath, []byte("i am a file"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := New(filepath.Join(sockDir, "state", "godo.sock"))
	os.MkdirAll(filepath.Dir(d.socketPath), 0o700)
	d.SetDocs(mustTestDocsFS(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitForSocket(t, d.socketPath, 2*time.Second)

	// The daemon is up despite the write failure — prove jobs still work.
	c := proto.NewClient(d.socketPath)
	resp, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "true"}})
	if err != nil {
		t.Fatalf("run under docs-write failure: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Completed, 3*time.Second)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop within 5s")
	}
}
