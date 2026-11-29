package daemon

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// TestEnvSnapshotForwarded pins audit finding #8: a job's child must see
// the env snapshot recorded at add time (launching shell), not whatever
// environment the daemon happens to carry.
func TestEnvSnapshotForwarded(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "echo canary=$GODO_AUDIT_CANARY; echo legacy=$GODO_DAEMON_ONLY"},
		EnvSnapshot: map[string]string{
			"GODO_AUDIT_CANARY": "from-shell",
			"PATH":              "/usr/bin:/bin",
		},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Completed, 2*time.Second)

	logs, err := c.Logs(ctx, resp.Job.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.Output, "canary=from-shell") {
		t.Errorf("snapshot env missing in child output: %q", logs.Output)
	}
	if strings.Contains(logs.Output, "legacy=from-daemon") {
		t.Errorf("daemon env should not leak past a snapshot: %q", logs.Output)
	}
}

// TestEnvOverlay: --env entries layer on top of the snapshot.
func TestEnvOverlay(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command:     "/bin/sh",
		Args:        []string{"-c", "echo v=$GODO_V"},
		EnvSnapshot: map[string]string{"GODO_V": "snapshot"},
		Env:         map[string]string{"GODO_V": "overlay"},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Completed, 2*time.Second)
	logs, _ := c.Logs(ctx, resp.Job.Hash)
	if !strings.Contains(logs.Output, "v=overlay") {
		t.Errorf("--env overlay should win over snapshot: %q", logs.Output)
	}
}

// TestRestartPreservesEnvSnapshot: the recorded snapshot survives a
// restart (deterministic env, per #8).
func TestRestartPreservesEnvSnapshot(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command:     "/bin/sh",
		Args:        []string{"-c", "sleep 30"},
		Name:        "envjob",
		EnvSnapshot: map[string]string{"GODO_RESTART_CANARY": "kept"},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Running, 2*time.Second)

	restarted, err := c.Restart(ctx, "envjob")
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if restarted.Job.EnvSnapshot["GODO_RESTART_CANARY"] != "kept" {
		t.Errorf("snapshot lost across restart: %+v", restarted.Job.EnvSnapshot)
	}
	_, _ = c.Stop(ctx, "envjob")
}

// TestDaemonEnvSnapshotForServices: service jobs record the daemon env at
// start so their environment is stable and inspectable (#8).
func TestDaemonEnvSnapshotForServices(t *testing.T) {
	snap := daemonEnvSnapshot()
	if len(snap) == 0 {
		t.Fatal("daemon env snapshot is empty")
	}
	// os.Environ of the test process must be fully represented.
	if _, ok := snap["PATH"]; !ok {
		t.Error("PATH missing from daemon env snapshot")
	}
	_ = os.Setenv("GODO_PROBE_SERVICE", "1")
	snap = daemonEnvSnapshot()
	if snap["GODO_PROBE_SERVICE"] != "1" {
		t.Error("daemon env snapshot stale")
	}
}
