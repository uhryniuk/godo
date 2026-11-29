package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// TestLogsTail pins #21: TailLines streams only the last N lines with a
// truncation marker, from a large file, without reading it all.
func TestLogsTail(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	defer func() { _, _ = c.Stop(ctx, resp.Job.Hash) }()

	logPath := filepath.Join(resp.Job.LogDir, "output.log")
	var wantAll bytes.Buffer
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&wantAll, "line-%05d\n", i)
	}
	if err := os.WriteFile(logPath, wantAll.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// Last 100 lines of a 1MB file: tiny payload + marker.
	got, err := c.LogsTail(ctx, resp.Job.Hash, 100)
	if err != nil {
		t.Fatalf("LogsTail: %v", err)
	}
	if len(got.Output) > 4096 {
		t.Errorf("tail payload should be small, got %d bytes", len(got.Output))
	}
	if !strings.Contains(got.Output, "[godo: showing last 100 lines") {
		t.Errorf("missing truncation marker: %q", got.Output[:80])
	}
	if !strings.Contains(got.Output, "line-19999") || strings.Contains(got.Output, "line-00000\n") {
		t.Errorf("tail content wrong (want last 100 lines): first 80 = %q", got.Output[:min(80, len(got.Output))])
	}

	// N >= total lines: everything, no marker.
	got, err = c.LogsTail(ctx, resp.Job.Hash, 20000)
	if err != nil {
		t.Fatalf("LogsTail full: %v", err)
	}
	if strings.Contains(got.Output, "[godo: showing last") {
		t.Error("marker must be absent when nothing was truncated")
	}
	if !strings.Contains(got.Output, "line-00000") {
		t.Error("full history expected when N >= total lines")
	}

	// Empty log file.
	_ = os.Remove(logPath)
	got, err = c.LogsTail(ctx, resp.Job.Hash, 100)
	if err != nil {
		t.Fatalf("LogsTail empty: %v", err)
	}
	if got.Output != "" {
		t.Errorf("empty file should stream empty, got %d bytes", len(got.Output))
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
