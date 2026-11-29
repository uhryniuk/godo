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
	"github.com/uhryniuk/godo/internal/service"
)

// TestStartRerunsCompletedJob pins #13 PR A: `godo start <name>` re-runs
// a terminal job with its recorded spec — the reusable-alias workflow.
func TestStartRerunsCompletedJob(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "echo run-marker"},
		Name:    "aliasable",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Completed, 2*time.Second)

	started, err := c.StartService(ctx, "aliasable")
	if err != nil {
		t.Fatalf("start on completed job: %v", err)
	}
	if started.Job.Hash != resp.Job.Hash {
		t.Errorf("re-run should reuse the hash, got %s", started.Job.Hash)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Completed, 2*time.Second)
	logs, _ := c.Logs(ctx, resp.Job.Hash)
	// Output log APPENDS across runs: both markers must be present.
	if strings.Count(logs.Output, "run-marker") < 2 {
		t.Errorf("expected two runs in the log, got %d markers", strings.Count(logs.Output, "run-marker"))
	}
}

// TestStartRefusesLiveTarget: running/paused targets get the restart hint.
func TestStartRefusesLiveTarget(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "sleep 30"},
		Name:    "livejob",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Running, 2*time.Second)
	defer func() { _, _ = c.Stop(ctx, "livejob") }()

	_, err = c.StartService(ctx, "livejob")
	if err == nil {
		t.Fatal("start on running job must error")
	}
	if !strings.Contains(err.Error(), "restart") {
		t.Errorf("error should hint at restart, got: %v", err)
	}
}

// TestVerbResolvesServiceName pins the unified resolver's service branch:
// logs/stop/restart work on a service's name directly (#13 PR A).
func TestVerbResolvesServiceName(t *testing.T) {
	sock, svcDir, stop := startDaemonWithServiceDir(t, map[string]string{
		"websvc.toml": `
name = "websvc"
command = "/bin/sh"
args = ["-c", "sleep 30"]
autostart = true
`,
	})
	defer stop()
	_ = svcDir

	c := proto.NewClient(sock)
	ctx := context.Background()

	// Give autostart a beat.
	deadline := time.Now().Add(3 * time.Second)
	var hash string
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		for _, j := range list.Jobs {
			if j.ServiceFile != "" {
				hash = j.Hash
			}
		}
		if hash != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if hash == "" {
		t.Fatal("service job never appeared")
	}

	// The service NAME resolves for job verbs.
	if _, err := c.Logs(ctx, "websvc"); err != nil {
		t.Errorf("logs by service name: %v", err)
	}
	stopped, err := c.Stop(ctx, "websvc")
	if err != nil {
		t.Fatalf("stop by service name: %v", err)
	}
	if stopped.Job.Hash != hash {
		t.Errorf("stop by service name hit %s, want %s", stopped.Job.Hash, hash)
	}
}

// TestAmbiguousJobServiceName: when a DIFFERENT explicit-named job and a
// service share a name, resolution errors instead of silently picking
// (#13 PR A). Constructed directly: this state is rare in practice
// because Add() refuses the second explicit name, but the resolver must
// still be honest if it arises (e.g. service added after the job).
func TestAmbiguousJobServiceName(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home)

	d := New(filepath.Join(sockDir, "godo.sock"))

	// Explicit-named job "collide" (NOT the service's job).
	j := job.New("/bin/sh", []string{"-c", "sleep 30"})
	j.Name = "collide"
	j.Named = true
	if err := d.registry.Add(j); err != nil {
		t.Fatal(err)
	}

	// A service named "collide" whose job entry is a different hash.
	spec := &service.Spec{Name: "collide", Path: filepath.Join(home, ".godo", "services", "collide.toml")}
	d.svc.put(spec)
	svcJob := job.New("/bin/sh", []string{"-c", "sleep 30"})
	svcJob.Name = "collide"
	svcJob.Named = true
	svcJob.ServiceFile = spec.Path
	svcJob.Hash = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	// Inject directly: Add() would rightly refuse a second explicit name —
	// this state only arises from a service added after the job existed.
	d.registry.mu.Lock()
	d.registry.jobs[svcJob.Hash] = svcJob
	d.registry.mu.Unlock()

	_, resErr := d.resolveTargetUnified("collide")
	if resErr == nil {
		t.Fatal("ambiguous job/service collision must error")
	}
	if !strings.Contains(resErr.Error(), "ambiguous") {
		t.Errorf("error should say ambiguous, got: %v", resErr)
	}
}
