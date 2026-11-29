package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/uhryniuk/godo/internal/proto"
)

// TestLogsStreamLargeLog pins audit finding #1: godo logs must return the
// byte-identical content of a log larger than the legacy 4 MiB frame cap.
func TestLogsStreamLargeLog(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	// Create the job, then plant a 6 MiB log directly (deterministic, fast).
	resp, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	defer func() { _, _ = c.Stop(ctx, resp.Job.Hash) }()

	want := make([]byte, 6<<20)
	if _, err := rand.Read(want); err != nil {
		t.Fatal(err)
	}
	// Keep it texty so it resembles a real log.
	for i := range want {
		want[i] = byte('a' + want[i]%26)
	}
	if err := os.WriteFile(filepath.Join(resp.Job.LogDir, "output.log"), want, 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := c.Logs(ctx, resp.Job.Hash)
	if err != nil {
		t.Fatalf("Logs on 6MiB log: %v", err)
	}
	if !bytes.Equal([]byte(got.Output), want) {
		t.Errorf("log round-trip mismatch: got %d bytes, want %d", len(got.Output), len(want))
	}
}

// TestLogsStreamMissingLogFile: a fresh job without output yet streams an
// empty body + EOF — not an error (#1 edge case).
func TestLogsStreamMissingLogFile(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()
	resp, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	defer func() { _, _ = c.Stop(ctx, resp.Job.Hash) }()

	_ = os.Remove(filepath.Join(resp.Job.LogDir, "output.log"))
	got, err := c.Logs(ctx, resp.Job.Hash)
	if err != nil {
		t.Fatalf("Logs with no log file: %v", err)
	}
	if got.Output != "" {
		t.Errorf("expected empty output, got %d bytes", len(got.Output))
	}
}
