package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// hookFileDaemon builds a daemon with hooks wired to append to path.
func hookFileDaemon(t *testing.T, logFile string, onlyFinal *bool) (*Daemon, *proto.Client, context.Context, context.CancelFunc) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home)

	d := New(filepath.Join(sockDir, "godo.sock"))
	d.SetHooks(config.HooksConfig{
		OnExit:    "echo exit %n %s %e >> " + logFile,
		OnFail:    "echo fail %n >> " + logFile,
		OnSuccess: "echo success %n >> " + logFile,
		OnlyFinal: onlyFinal,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitForSocket(t, d.socketPath, 2*time.Second)
	return d, proto.NewClient(d.socketPath), ctx, cancel
}

func waitHookLine(t *testing.T, logFile string, want string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if body, err := os.ReadFile(logFile); err == nil && strings.Contains(string(body), want) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// TestHookFiresOnSuccessAndFail: on_success on exit 0, on_fail+on_exit on
// failure, tokens expanded (#15).
func TestHookFiresOnSuccessAndFail(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "hooks.log")
	_, c, ctx, cancel := hookFileDaemon(t, logFile, nil)
	defer func() {
		cancel()
	}()

	if _, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "true"}, Name: "okjob"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !waitHookLine(t, logFile, "success okjob", 3*time.Second) {
		t.Fatal("on_success never fired")
	}
	if !waitHookLine(t, logFile, "exit okjob completed 0", 3*time.Second) {
		t.Fatal("on_exit with tokens never fired")
	}

	if _, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "exit 3"}, Name: "badjob"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !waitHookLine(t, logFile, "fail badjob", 3*time.Second) {
		t.Fatal("on_fail never fired")
	}
	if !waitHookLine(t, logFile, "exit badjob failed 3", 3*time.Second) {
		t.Fatal("on_exit failed-state token wrong")
	}
}

// TestHookOnlyFinalSuppressesDuringRespawns: with only_final (default) a
// crash-looping on-failure job fires hooks ONCE at exhaustion, not per
// crash (#15; depends on #3's budget).
func TestHookOnlyFinalSuppressesDuringRespawns(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "hooks.log")
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("HOME", home)

	d := New(filepath.Join(sockDir, "godo.sock"))
	max := 2
	d.SetBackoffPolicy(BackoffPolicy{RestartMax: max, BackoffResetSecs: 3600})
	d.SetHooks(config.HooksConfig{
		OnFail: "echo fail >> " + logFile,
		// OnlyFinal nil → default true
	})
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
		Args:    []string{"-c", "exit 1"},
		Restart: "on-failure",
		Name:    "looped",
	}); err != nil {
		t.Fatalf("run: %v", err)
	}

	// Wait for exhaustion (restart_max=2 → 2 respawns then exhausted).
	deadline := time.Now().Add(8 * time.Second)
	var exhausted bool
	for time.Now().Before(deadline) {
		list, _ := c.List(ctx)
		for _, j := range list.Jobs {
			if j.Name == "looped" && j.RestartsExhausted {
				exhausted = true
			}
		}
		if exhausted {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !exhausted {
		t.Fatal("job never exhausted its budget")
	}

	// One final on_fail must have fired; give stragglers a beat and count.
	time.Sleep(500 * time.Millisecond)
	body, _ := os.ReadFile(logFile)
	n := strings.Count(string(body), "fail")
	if n != 1 {
		t.Errorf("only_final should suppress per-crash hooks: %d on_fail fires, want 1", n)
	}
}

// TestHookCancelledStopsButNoFailHook: a user stop fires on_exit but
// never on_fail (#15).
func TestHookCancelledStopsButNoFailHook(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "hooks.log")
	_, c, ctx, cancel := hookFileDaemon(t, logFile, nil)
	defer cancel()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "sleep 30"},
		Name:    "stoppedjob",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Running, 2*time.Second)
	if _, err := c.Stop(ctx, "stoppedjob"); err != nil {
		t.Fatalf("stop: %v", err)
	}

	if !waitHookLine(t, logFile, "exit stoppedjob cancelled", 3*time.Second) {
		t.Error("on_exit should fire on cancellation")
	}
	time.Sleep(300 * time.Millisecond)
	if body, _ := os.ReadFile(logFile); strings.Contains(string(body), "fail stoppedjob") {
		t.Error("on_fail must NOT fire for a user stop")
	}
}

// TestExpandHookTokens: the documented token table (#15).
func TestExpandHookTokens(t *testing.T) {
	j := job.New("/bin/true", nil)
	j.Name = "web"
	j.Hash = "abcdef1234567890"
	got := expandHookTokens("%n %h %e %s %L", j, 3, "failed", "/log/path")
	want := "web abcdef12 3 failed /log/path"
	if got != want {
		t.Errorf("expand = %q, want %q", got, want)
	}
}
