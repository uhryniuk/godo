package daemon

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/proto"
)

// TestLogsFollowNoGapAcrossReplayBoundary is the F13 test from the test
// strategy: no chunk dropped or duplicated when a `logs -f` client
// connects to a job mid-stream. The daemon must hand off cleanly between
// disk-replay and live-mux-forwarding.
func TestLogsFollowNoGapAcrossReplayBoundary(t *testing.T) {
	sock, stop := startDaemon(t)
	defer stop()

	c := proto.NewClient(sock)
	ctx := context.Background()

	// Prints 1..100 with a small inter-line sleep so the follow connects
	// while the producer is still going, exercising the boundary.
	resp, err := c.Run(ctx, proto.RunRequest{
		Command: "/bin/sh",
		Args:    []string{"-c", "for i in $(seq 1 100); do echo $i; sleep 0.005; done"},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	// Wait for some output to be on disk so replay has work to do.
	time.Sleep(100 * time.Millisecond)

	var (
		got bytes.Buffer
		mu  sync.Mutex
	)
	followCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	dropped, err := c.LogsFollow(followCtx, resp.Job.Hash, func(chunk []byte) error {
		mu.Lock()
		got.Write(chunk)
		// Stop reading as soon as we see 100 — the daemon will keep its
		// connection open until job exit otherwise.
		hasFinal := bytes.Contains(got.Bytes(), []byte("\n100\r\n")) ||
			bytes.Contains(got.Bytes(), []byte("\n100\n"))
		mu.Unlock()
		if hasFinal {
			cancel()
		}
		return nil
	})
	// ctx.Cancel triggers conn close, which makes LogsFollow return an
	// error from ReadFrame. That's expected.
	if err != nil && followCtx.Err() == nil {
		t.Fatalf("LogsFollow: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	text := strings.ReplaceAll(got.String(), "\r\n", "\n")
	lines := strings.Split(strings.TrimSpace(text), "\n")

	// Since #2, follow viewers are drop-policy subscribers: under load
	// (the block-policy log writer briefly backpressuring the PTY reader)
	// a viewer can legitimately lose chunks — counted and reported in
	// `dropped`. The handoff property this test guards is: **every lost
	// line must be accounted by the server's drop counter** (a handoff
	// bug — gap or duplicate at the replay/follow boundary — would lose or
	// duplicate lines with dropped == 0).
	missing := 100 - len(lines)
	if missing > 0 && dropped == 0 {
		t.Errorf("lost %d lines with dropped=0 — unaccounted loss is a handoff/mux bug (preview: %v)",
			missing, lines)
	}

	// Strictly increasing ordinals: no duplicates, no reordering — even
	// when drops happened.
	prev := 0
	okOrder := true
	for _, line := range lines {
		n, err := strconv.Atoi(line)
		if err != nil || n <= prev {
			okOrder = false
			t.Errorf("out-of-order or duplicate line %q (prev %d) — handoff bug", line, prev)
			break
		}
		prev = n
	}
	if okOrder && dropped == 0 && missing != 0 {
		t.Errorf("dropped=0 but lost %d lines: got %d/100", missing, len(lines))
	}

	if t.Failed() {
		// Build the preview AFTER the assertions on a copy — appending to
		// lines[:3] aliases the backing array and corrupts lines[3].
		preview := append([]string{}, lines[:min(3, len(lines))]...)
		if len(lines) > 5 {
			preview = append(preview, "...")
			preview = append(preview, lines[len(lines)-3:]...)
		}
		t.Logf("received %d/100 lines, dropped=%d bytes; preview: %v", len(lines), dropped, preview)
	}

	for i, line := range lines {
		want := strconv.Itoa(i + 1)
		if line != want {
			t.Errorf("line %d: got %q, want %q", i, line, want)
			break
		}
	}
	_ = fmt.Sprint // keep import
}
