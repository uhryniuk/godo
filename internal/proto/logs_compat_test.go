package proto

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"
)

// TestLogsLegacyFallback speaks the pre-1.1 protocol (OpLogs single-frame
// response) and verifies the client falls back when the daemon rejects
// OpLogsStream as unknown (#1 version tolerance).
func TestLogsLegacyFallback(t *testing.T) {
	tmp := t.TempDir()
	sock := tmp + "/s.sock" // short path: macOS sun_path limit
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()

	want := "legacy daemon output"
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				var req Request
				if err := ReadFrame(conn, &req); err != nil {
					return
				}
				switch req.Op {
				case OpLogsStream:
					// Old daemon: unknown op, single non-OK Response.
					_ = WriteFrame(conn, Response{OK: false, Error: "unknown op: LogsStream"})
				case OpLogs:
					body, _ := json.Marshal(LogsResponse{Output: want})
					_ = WriteFrame(conn, Response{OK: true, Body: body})
				}
			}()
		}
	}()

	c := NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := c.Logs(ctx, "any")
	if err != nil {
		t.Fatalf("Logs with legacy daemon: %v", err)
	}
	if got.Output != want {
		t.Errorf("legacy fallback mismatch: got %q", got.Output)
	}
}

// TestLogsLegacyFrameTooLargeHint: a legacy daemon whose response exceeds
// MaxFrameSize produces an EOF on the client; the error must carry the
// upgrade hint (#1).
func TestLogsLegacyFrameTooLargeHint(t *testing.T) {
	tmp := t.TempDir()
	sock := tmp + "/s.sock"
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				var req Request
				if err := ReadFrame(conn, &req); err != nil {
					return
				}
				if req.Op == OpLogsStream {
					_ = WriteFrame(conn, Response{OK: false, Error: "unknown op: LogsStream"})
					return
				}
				// Pretend the legacy daemon tries to send an oversized body:
				// it fails to write and closes — client sees EOF.
			}()
		}
	}()

	c := NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = c.Logs(ctx, "any")
	if err == nil {
		t.Fatal("expected an error from the truncated legacy exchange")
	}
	if !bytes.Contains([]byte(err.Error()), []byte("godo upgrade")) {
		t.Errorf("error should carry the upgrade hint, got: %v", err)
	}
}
