package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/cloudflare/tableflip"
	"github.com/uhryniuk/godo/internal/config"

	"github.com/uhryniuk/godo/internal/proto"
)

func TestMain(m *testing.M) {
	// Live-upgrade e2e (#67): tableflip re-executes this test binary as
	// the upgrade child. The child never runs tests — it serves the
	// daemon until killed.
	if os.Getenv(upgradeChildEnv) == "1" {
		runUpgradeChildMain()
		os.Exit(0)
	}
	// lumberjack (#60) spawns a millRun ticker goroutine that has no
	// external stop: Close() closes the file but the goroutine only
	// exits via an internal nil send Close never makes (upstream wart).
	// The runner always closes its Logger on job teardown; the lingering
	// ticker itself is inert. Ignored here.
	// %2e: the pkg-path dot is URL-escaped in Go symbol names.
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("gopkg.in/natefinch/lumberjack%2ev2.(*Logger).millRun"))
}

const upgradeChildEnv = "GODO_TEST_UPGRADE_CHILD"
const upgradeChildSockEnv = "GODO_TEST_UPGRADE_SOCK"

// runUpgradeChildMain is the upgrade-child entrypoint: a full daemon at
// the same socket path, adopted into the tableflip parent (fd
// inheritance), serving until shutdown.
func runUpgradeChildMain() {
	sock := os.Getenv(upgradeChildSockEnv)
	if sock == "" {
		os.Exit(3)
	}
	upg, err := tableflip.New(tableflip.Options{
		PIDFile:        sock + ".pid",
		UpgradeTimeout: 20 * time.Second,
	})
	if err != nil {
		os.Exit(3)
	}
	defer upg.Stop()
	d := New(sock)
	d.SetUpgrader(upg)
	_ = d.Run(context.Background()) // blocks; returns on shutdown RPC
}

// startDaemon spins up a Daemon on a temp socket and returns a stop func.
// stop blocks until Run returns.
func startDaemon(t *testing.T) (sock string, stop func()) {
	t.Helper()
	// Use os.MkdirTemp instead of t.TempDir so the socket path does not
	// embed the test name: on macOS sockaddr_un.sun_path is limited to
	// 103 chars, and long test names push t.TempDir() paths over the limit.
	dir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatalf("mktemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// Pin HOME for the test: config paths (notably job LogDir) derive from
	// it, and without this the daemon writes job log dirs into the real
	// ~/.godo/state during tests (observed: ~1100 stray dirs from this
	// work cycle's daemon tests; the #7 boot sweep cleaned them, but tests
	// must not pollute in the first place).
	t.Setenv("HOME", dir)
	sock = filepath.Join(dir, "godo.sock")
	d := New(sock)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	waitForSocket(t, sock, 2*time.Second)
	return sock, func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("daemon Run returned: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("daemon did not stop within 2s of cancel")
		}
	}
}

// startDaemonWithQueues: startDaemon + SetQueues (the cmd layer's
// config wiring, injected directly for tests, #64).
func startDaemonWithQueues(t *testing.T, defs map[string]int) (string, func()) {
	t.Helper()
	dir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatalf("mktemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("HOME", dir)
	sock := filepath.Join(dir, "godo.sock")
	d := New(sock)
	rq, rerr := config.ResolveQueues(config.QueuesConfig{})
	_ = rq
	_ = rerr
	defs2, _ := config.ResolveQueues(func() config.QueuesConfig {
		qc := config.QueuesConfig{}
		for k, v := range defs {
			qc[k] = config.QueueConfig{MaxParallel: v}
		}
		return qc
	}())
	d.SetQueues(defs2)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitForSocket(t, sock, 2*time.Second)
	return sock, func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("daemon Run returned: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("daemon did not stop within 2s of cancel")
		}
	}
}

func waitForSocket(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("socket %s did not appear within %s", path, timeout)
}

func TestPing(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resp, err := c.Ping(ctx)
	if err != nil {
		t.Fatalf("ping: %v", err)
	}
	if resp.Version != Version {
		t.Errorf("version: got %q want %q", resp.Version, Version)
	}
	if resp.PID != os.Getpid() {
		t.Errorf("pid: got %d want %d", resp.PID, os.Getpid())
	}
}

func TestUnknownOpReturnsError(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resp, err := c.Call(ctx, proto.Request{Op: "Bogus"})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if resp.OK {
		t.Fatal("expected OK=false for unknown op")
	}
	if resp.Error == "" {
		t.Fatal("expected error string for unknown op")
	}
}

// TestSocketRemovedOnShutdown verifies the daemon cleans up its socket file.
func TestSocketRemovedOnShutdown(t *testing.T) {
	sock, stop := startDaemon(t)
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("socket should exist while daemon runs: %v", err)
	}
	stop()
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket should be removed after shutdown: stat=%v", err)
	}
}

// TestStaleSocketCleared verifies a leftover socket file from a prior run
// does not block startup.
func TestStaleSocketCleared(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "godo.sock")
	// Pre-create a stale file.
	if err := os.WriteFile(sock, []byte("stale"), 0600); err != nil {
		t.Fatalf("create stale: %v", err)
	}

	d := New(sock)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitForSocket(t, sock, 2*time.Second)

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}
