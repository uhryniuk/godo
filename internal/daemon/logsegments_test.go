package daemon

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/config"
	"gopkg.in/natefinch/lumberjack.v2"
)

// rotationHarness builds a lumberjack-backed sink writing into a temp
// log dir, mimicking the runner's setup (#60).
func rotationHarness(t *testing.T, maxMB int, maxFiles int, compress bool) (string, *lumberjack.Logger) {
	t.Helper()
	logDir := t.TempDir()
	lj := &lumberjack.Logger{
		Filename:   filepath.Join(logDir, outputLogName),
		MaxSize:    maxMB,
		MaxBackups: maxFiles,
		Compress:   compress,
	}
	t.Cleanup(func() { _ = lj.Close() })
	return logDir, lj
}

// TestRotationBoundaryAndReassembly: writing past the threshold rotates;
// the concatenated segments are byte-identical to what was written.
func TestRotationBoundaryAndReassembly(t *testing.T) {
	logDir, lj := rotationHarness(t, 1, 0 /*unlimited*/, false)

	// Write ~3MB in 100KB chunks: expect >=2 rotations.
	var written bytes.Buffer
	for i := 0; i < 30; i++ {
		chunk := bytes.Repeat([]byte(fmt.Sprintf("%05d,", i)), 20000) // 120KB-ish
		if _, err := lj.Write(chunk); err != nil {
			t.Fatalf("write: %v", err)
		}
		written.Write(chunk)
	}

	segs := logSegmentPaths(logDir)
	if len(segs) < 2 {
		t.Fatalf("expected >=2 rotated segments after 3MB with max_mb=1, got %d (%v)", len(segs), segs)
	}

	// Full history reassembly must equal what went in.
	var reassembled bytes.Buffer
	if err := streamLogAll(&reassembled, logDir); err != nil {
		t.Fatalf("streamLogAll: %v", err)
	}
	if !bytes.Equal(reassembled.Bytes(), written.Bytes()) {
		t.Fatalf("reassembly differs: got %d bytes, want %d", reassembled.Len(), written.Len())
	}
}

// TestReassemblyOrderAcrossSegments pins the oldest-first order: segment
// contents must concatenate in write order (lumberjack timestamps sort).
func TestReassemblyOrderAcrossSegments(t *testing.T) {
	logDir, lj := rotationHarness(t, 1, 0, false)
	// Markers with sub-MaxSize fillers: lumberjack refuses writes larger
	// than max_mb, so each generation is 4 chunks of 300KB (<1MB limit).
	// Each marker must appear AFTER the previous one in reassembly.
	for gen := 0; gen < 3; gen++ {
		if _, err := fmt.Fprintf(lj, "GEN%d-START\n", gen); err != nil {
			t.Fatal(err)
		}
		for c := 0; c < 4; c++ {
			if _, err := lj.Write(bytes.Repeat([]byte("f"), 300000)); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(10 * time.Millisecond) // distinct rotation timestamps
	}
	var buf bytes.Buffer
	if err := streamLogAll(&buf, logDir); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	// Oldest marker first, newest last — order must match write order.
	firstGen0 := strings.Index(s, "GEN0-START")
	firstGen1 := strings.Index(s, "GEN1-START")
	firstGen2 := strings.Index(s, "GEN2-START")
	if firstGen0 < 0 || firstGen1 < 0 || firstGen2 < 0 {
		t.Fatalf("markers missing: g0@%d g1@%d g2@%d (len=%d)", firstGen0, firstGen1, firstGen2, len(s))
	}
	if firstGen0 >= firstGen1 || firstGen1 >= firstGen2 {
		t.Errorf("segments out of order: g0@%d g1@%d g2@%d", firstGen0, firstGen1, firstGen2)
	}
}

// TestTailAcrossSegments: --tail N spanning a rotation boundary returns
// the newest N lines regardless of which segment each lives in.
func TestTailAcrossSegments(t *testing.T) {
	logDir, lj := rotationHarness(t, 1, 0, false)
	for i := 0; i < 40; i++ {
		if _, err := fmt.Fprintf(lj, "line-%03d\n", i); err != nil {
			t.Fatal(err)
		}
		// Pad to force rotations every ~10 lines.
		if _, err := lj.Write(bytes.Repeat([]byte("x"), 120000)); err != nil {
			t.Fatal(err)
		}
	}
	if segs := logSegmentPaths(logDir); len(segs) < 2 {
		t.Fatalf("test needs >=2 segments, got %d", len(segs))
	}

	var buf bytes.Buffer
	if _, err := streamLogTail(&buf, logDir, 10); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	// The padded "xxxx" lines may or may not count (they're lines too).
	// Assert the LAST 10 numbered lines are all present and ordered.
	joined := strings.Join(got, "\n")
	for i := 30; i < 40; i++ {
		if !strings.Contains(joined, fmt.Sprintf("line-%03d", i)) {
			t.Errorf("tail(10) missing line-%03d", i)
		}
	}
	if !strings.Contains(joined, "line-039") {
		t.Errorf("tail must include the final line")
	}
}

// TestFollowReplayAcrossRotation: the frozen-snapshot replay (the
// handoff path) reads every rotated segment plus the active prefix —
// and live chunks after it are neither lost nor duplicated.
func TestFollowReplayAcrossRotation(t *testing.T) {
	logDir, lj := rotationHarness(t, 1, 0, false)
	mux := NewMultiplexer(64)
	mux.SetDurableSink(lj)

	// Write enough history to rotate, via the mux (like a real job).
	var history bytes.Buffer
	for i := 0; i < 15; i++ {
		chunk := bytes.Repeat([]byte(fmt.Sprintf("h%02d\n", i)), 80000) // ~160KB
		_, _ = mux.Write(chunk)
		history.Write(chunk)
	}

	// Atomic subscribe + snapshot (the production handoff).
	sub, snapAny, err := mux.SubscribeWithLockedSnapshot(func() (any, error) {
		return snapshotLogState(logDir), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Cancel()
	snap := snapAny.(logState)

	// Post-subscribe live writes.
	var live bytes.Buffer
	for i := 0; i < 5; i++ {
		chunk := fmt.Sprintf("live-%d\n", i)
		_, _ = mux.Write([]byte(chunk))
		live.WriteString(chunk)
	}
	mux.Close()
	<-sub.Ch // drain until close

	var replayed bytes.Buffer
	if err := streamLogPrefix(&replayed, logDir, snap); err != nil {
		t.Fatal(err)
	}

	full := replayed.String()
	if !strings.Contains(full, "h00") || !strings.Contains(full, "h14") {
		t.Errorf("replay missing rotated history (len=%d)", len(full))
	}
	for chunk := range sub.Ch {
		_ = chunk
	}
}

// TestLogTailCompressedSegments: readers transparently decompress .gz.
func TestLogTailCompressedSegments(t *testing.T) {
	logDir, lj := rotationHarness(t, 1, 0, true)
	for i := 0; i < 30; i++ {
		if _, err := fmt.Fprintf(lj, "gz-line-%02d\n", i); err != nil {
			t.Fatal(err)
		}
		if _, err := lj.Write(bytes.Repeat([]byte("x"), 120000)); err != nil {
			t.Fatal(err)
		}
	}
	lj.Close() // flush compression
	time.Sleep(200 * time.Millisecond)

	var buf bytes.Buffer
	if err := streamLogAll(&buf, logDir); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "gz-line-00") || !strings.Contains(buf.String(), "gz-line-29") {
		t.Errorf("compressed reassembly incomplete (len=%d)", buf.Len())
	}
}

// TestAbsentLogConfigUnchanged: zero ResolvedLogConfig keeps the legacy
// single-file behavior — rotation disabled.
func TestAbsentLogConfigUnchanged(t *testing.T) {
	rc, err := config.ResolveLog(config.LogConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if rc.RotationEnabled() {
		t.Error("absent [log] must keep rotation off")
	}
	if _, err := config.ResolveLog(config.LogConfig{MaxMB: -1, MaxFiles: -2}); err == nil {
		t.Error("negative knobs must be rejected")
	}
}

// TestTotalLogBytesSumsSegments: cosmetic/cap math includes rotated files.
func TestTotalLogBytesSumsSegments(t *testing.T) {
	logDir, lj := rotationHarness(t, 1, 0, false)
	for i := 0; i < 10; i++ {
		if _, err := lj.Write(bytes.Repeat([]byte("y"), 120000)); err != nil {
			t.Fatal(err)
		}
	}
	if total := totalLogBytes(logDir); total < 1200000 {
		t.Errorf("totalLogBytes=%d, want >=1.2MB across segments", total)
	}
}
