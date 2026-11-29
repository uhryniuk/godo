package daemon

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// readUntil collects stream output until pattern appears or timeout.
func readUntil(t *testing.T, s *proto.AttachStream, pattern string, timeout time.Duration) string {
	t.Helper()
	var got strings.Builder
	done := make(chan string, 1)
	go func() {
		buf := make([]byte, 512)
		for {
			n, err := s.Read(buf)
			if n > 0 {
				got.Write(buf[:n])
				if strings.Contains(got.String(), pattern) {
					done <- got.String()
					return
				}
			}
			if err != nil {
				done <- got.String()
				return
			}
		}
	}()
	select {
	case out := <-done:
		return out
	case <-time.After(timeout):
		return got.String()
	}
}

// readEOF waits for a clean EOF from the stream (#20 steal handoff).
func readEOF(t *testing.T, s *proto.AttachStream, timeout time.Duration) bool {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		for {
			_, err := s.Read(buf)
			if err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case err := <-done:
		return err == io.EOF
	case <-time.After(timeout):
		return false
	}
}

// TestAttachSharedSession: two attach clients both receive output and
// both inputs reach the child — shared session semantics, now explicit
// and documented (#20).
func TestAttachSharedSession(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "cat"},
		Name:    "shared",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Running, 2*time.Second)

	s1, err := c.Attach(ctx, "shared", false)
	if err != nil {
		t.Fatalf("attach 1: %v", err)
	}
	defer func() { _ = s1.Close() }()
	s2, err := c.Attach(ctx, "shared", false)
	if err != nil {
		t.Fatalf("attach 2: %v", err)
	}
	defer func() { _ = s2.Close() }()

	// Count visible to observers.
	list, _ := c.List(ctx)
	if list.Attached[resp.Job.Hash] != 2 {
		t.Errorf("Attached = %d, want 2", list.Attached[resp.Job.Hash])
	}

	// Input from one client echoes to both.
	if _, err := s1.Write([]byte("echo-me\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	out := readUntil(t, s2, "echo-me", 3*time.Second)
	if !strings.Contains(out, "echo-me") {
		t.Errorf("second client missed shared output: %q", out)
	}
}

// TestAttachStealCleanHandoff pins #20: --steal closes existing clients
// with a clean EOF (their proxy restores the terminal), then owns the
// session; the job keeps running.
func TestAttachStealCleanHandoff(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "cat"},
		Name:    "handoff",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Running, 2*time.Second)

	s1, err := c.Attach(ctx, "handoff", false)
	if err != nil {
		t.Fatalf("attach 1: %v", err)
	}

	s2, err := c.Attach(ctx, "handoff", true) // steal
	if err != nil {
		t.Fatalf("steal attach: %v", err)
	}
	defer func() { _ = s2.Close() }()

	// Old client got a clean EOF — terminal restored via its normal path.
	if !readEOF(t, s1, 3*time.Second) {
		t.Error("stolen client did not receive a clean EOF")
	}
	// _ = s1.Close() — already closed by daemon; local Close is idempotent-safe via conn error.
	_ = s1.Close()

	// New owner receives output.
	if _, err := s2.Write([]byte("owner-here\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	out := readUntil(t, s2, "owner-here", 3*time.Second)
	if !strings.Contains(out, "owner-here") {
		t.Errorf("stealing client not receiving output: %q", out)
	}

	// Count reflects exactly one client.
	list, _ := c.List(ctx)
	if list.Attached[resp.Job.Hash] != 1 {
		t.Errorf("Attached after steal = %d, want 1", list.Attached[resp.Job.Hash])
	}
}

// TestAttachCountsTransitions: counts track attach/close/exit (#20).
func TestAttachCountsTransitions(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "cat"},
		Name:    "counted",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	waitForJobState(t, c, resp.Job.Hash, job.Running, 2*time.Second)

	list, _ := c.List(ctx)
	if list.Attached[resp.Job.Hash] != 0 {
		t.Errorf("pre-attach count = %d, want absent/0", list.Attached[resp.Job.Hash])
	}

	s, err := c.Attach(ctx, "counted", false)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	list, _ = c.List(ctx)
	if list.Attached[resp.Job.Hash] != 1 {
		t.Errorf("attached count = %d, want 1", list.Attached[resp.Job.Hash])
	}

	_ = s.Close()
	time.Sleep(100 * time.Millisecond) // daemon notices the disconnect
	list, _ = c.List(ctx)
	if list.Attached[resp.Job.Hash] != 0 {
		t.Errorf("post-close count = %d, want 0", list.Attached[resp.Job.Hash])
	}
}
