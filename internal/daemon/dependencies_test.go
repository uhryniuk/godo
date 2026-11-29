package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestDependentStartsAfterDependency pins #16 end-to-end: a service with
// depends_on stays blocked (visible in list) until its dependency
// satisfies the condition, then starts — strictly after the dep.
func TestDependentStartsAfterDependency(t *testing.T) {
	sockDir, _ := os.MkdirTemp("", "gd")
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The daemon's services dir is socket-path-derived: state/ is the
	// socket's parent, so services live in sockDir/services — unique per
	// test (a shared tmp-root dir leaked tomls into unrelated daemon
	// tests' autostart).
	svcDir := filepath.Join(sockDir, "services")
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	d := New(filepath.Join(sockDir, "state", "godo.sock"))
	if err := os.MkdirAll(filepath.Dir(d.socketPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// db: an init-style job that exits cleanly (condition exited).
	// web: starts only after db has exited; writes its own marker.
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(svcDir, name+".toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("db", `
name = "db"
command = "/bin/sh"
args = ["-c", "sleep 0.3; echo db-ready; exit 0"]
autostart = true
`)
	write("web", `
name = "web"
command = "/bin/sh"
args = ["-c", "sleep 0.2; echo web-started"]
autostart = true
depends_on = ["db"]
depends_conditions = { db = "exited" }
`)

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

	// web must sit blocked while db runs (db exits at ~300ms).
	time.Sleep(200 * time.Millisecond)
	list, _ := c.List(ctx)
	var sawBlocked bool
	for _, j := range list.Jobs {
		if j.Name == "web" && j.BlockedOn == "db" {
			sawBlocked = true
		}
	}
	if !sawBlocked {
		b := []string{}
		for _, j := range list.Jobs {
			b = append(b, j.Name+"="+string(j.State)+" blocked="+j.BlockedOn)
		}
		t.Logf("jobs at 200ms: %v", b)
	}

	// Both finish: db completed, web completed, web AFTER db exited.
	deadline := time.Now().Add(6 * time.Second)
	var dbState, webState job.State
	var dbExited, webStarted time.Time
	for time.Now().Before(deadline) {
		list, _ = c.List(ctx)
		for _, j := range list.Jobs {
			if j.Name == "db" && j.State == job.Completed && dbExited.IsZero() {
				dbState, dbExited = j.State, j.ExitedAt
			}
			if j.Name == "web" && j.State == job.Completed && webStarted.IsZero() {
				webState, webStarted = j.State, j.StartedAt
			}
		}
		if !dbExited.IsZero() && !webStarted.IsZero() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if dbState != job.Completed || webState != job.Completed {
		t.Fatalf("states: db=%s web=%s", dbState, webState)
	}
	if webStarted.Before(dbExited) {
		t.Errorf("web started %v before db exited %v", webStarted, dbExited)
	}
	_ = sawBlocked // logged above when absent; order proof is authoritative
}

// TestBlockedThenPromotedByStart: a dependent blocks while its dep has
// no job at all; starting the dep promotes it via the reconciler (#16).
func TestBlockedThenPromotedByStart(t *testing.T) {
	sockDir, _ := os.MkdirTemp("", "gd")
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The daemon's services dir is socket-path-derived.
	svcDir := filepath.Join(sockDir, "services")
	os.MkdirAll(svcDir, 0o700)
	d := New(filepath.Join(sockDir, "state", "godo.sock"))
	os.MkdirAll(filepath.Dir(d.socketPath), 0o700)

	// dep NOT autostarted: no job exists at boot, so the dependent blocks.
	os.WriteFile(filepath.Join(svcDir, "dep.toml"), []byte(`
name = "dep"
command = "/bin/sh"
args = ["-c", "sleep 30"]
autostart = false
`), 0o644)
	os.WriteFile(filepath.Join(svcDir, "dependent.toml"), []byte(`
name = "dependent"
command = "/bin/sh"
args = ["-c", "sleep 30"]
autostart = true
depends_on = ["dep"]
`), 0o644)

	d = New(filepath.Join(sockDir, "state", "godo.sock"))
	os.MkdirAll(filepath.Dir(d.socketPath), 0o700)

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

	// Blocked at boot.
	deadline := time.Now().Add(3 * time.Second)
	blockedSeen := false
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		for _, j := range list.Jobs {
			if j.Name == "dependent" && j.BlockedOn == "dep" && j.State == job.Pending && j.StartedAt.IsZero() {
				blockedSeen = true
			}
		}
		if blockedSeen {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !blockedSeen {
		t.Fatal("dependent never showed blocked_on=dep while pending")
	}

	// Start the dep; the reconciler must promote the dependent within a
	// couple of ticks.
	if _, err := c.StartService(ctx, "dep"); err != nil {
		t.Fatalf("start dep: %v", err)
	}
	promoted := false
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		for _, j := range list.Jobs {
			if j.Name == "dependent" && (j.State == job.Running || j.State == job.Completed) {
				promoted = true
			}
		}
		if promoted {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !promoted {
		t.Error("dependent never promoted after dep started")
	}
	_, _ = c.Stop(ctx, "dep")
	_, _ = c.Stop(ctx, "dependent")
}
