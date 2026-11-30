package daemon

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Log segment helpers (#60): with lumberjack rotation enabled, a job's
// history is a SET of files — output.log (active, grows) plus rotated
// segments named output-<timestamp>.log(.gz) (immutable once rotated).
// Every reader (one-shot logs, stream, tail, follow replay, health
// probes) goes through these helpers so history is seamless regardless
// of rotation state.

// logSegment is one file of a job's history.
type logSegment struct {
	path   string
	active bool // output.log — may still grow
	size   int64
}

// logState snapshots the segment set for the replay/follow handoff.
// Rotated segments are immutable; only the active file grows, and its
// captured size is the boundary the replay reads up to.
type logState struct {
	segs        []logSegment // oldest first, active last
	activeBytes int64        // replay cap for the active file
}

// logSegmentPaths returns the rotated segment paths for a log dir,
// oldest first. lumberjack backup names are output-<timestamp>.log(.gz)
// (the extension moves after the timestamp), which sort chronologically.
// The active file is output.log and is NOT included here.
func logSegmentPaths(logDir string) []string {
	matches, _ := filepath.Glob(filepath.Join(logDir, "output-*.log*"))
	sort.Strings(matches)
	return matches
}

// snapshotLogState captures the ordered segment set plus the active
// file's current size. Call it under the mux lock (via
// SubscribeWithLockedSnapshot) so the replay boundary is exact.
func snapshotLogState(logDir string) logState {
	st := logState{}
	for _, p := range logSegmentPaths(logDir) {
		info, err := os.Stat(p)
		if err != nil {
			continue // milled/compressed away mid-snapshot
		}
		st.segs = append(st.segs, logSegment{path: p, size: info.Size()})
	}
	if info, err := os.Stat(filepath.Join(logDir, outputLogName)); err == nil {
		st.segs = append(st.segs, logSegment{
			path:   filepath.Join(logDir, outputLogName),
			active: true,
			size:   info.Size(),
		})
		st.activeBytes = info.Size()
	}
	return st
}

// totalLogBytes is the full history size (all segments + active).
func totalLogBytes(logDir string) int64 {
	st := snapshotLogState(logDir)
	var total int64
	for _, seg := range st.segs {
		total += seg.size
	}
	return total
}

// openSegmentReader opens one segment, transparently decompressing .gz.
func openSegmentReader(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".gz") {
		gz, gzerr := gzip.NewReader(f)
		if gzerr != nil {
			_ = f.Close()
			return nil, gzerr
		}
		return readCloser{Reader: gz, closer: f}, nil
	}
	return f, nil
}

type readCloser struct {
	io.Reader
	closer io.Closer
}

func (rc readCloser) Close() error { return rc.closer.Close() }

// copySegmentFrom streams one segment into w starting at byte offset
// (gz segments drain to offset first). cap < 0 = unlimited.
func copySegmentFrom(w io.Writer, seg logSegment, offset, cap int64) (int64, error) {
	if seg.size <= offset || cap == 0 {
		return 0, nil
	}
	rc, err := openSegmentReader(seg.path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rc.Close() }()

	if offset > 0 {
		if _, err := io.CopyN(io.Discard, rc, offset); err != nil && err != io.EOF {
			return 0, err
		}
	}
	limited := io.Reader(rc)
	if cap > 0 {
		limited = io.LimitReader(rc, cap)
	}
	n, err := io.Copy(w, limited)
	if err == io.EOF {
		err = nil
	}
	return n, err
}

// streamLogPrefix replays the captured history up to the snapshot
// boundary: every rotated segment in full, then the active file's first
// activeBytes. Used by logs -f / attach replay / readiness scans.
func streamLogPrefix(w io.Writer, logDir string, st logState) error {
	for _, seg := range st.segs {
		cap := int64(-1)
		if seg.active {
			cap = st.activeBytes
		}
		if _, err := copySegmentFrom(w, seg, 0, cap); err != nil {
			if seg.active {
				return fmt.Errorf("replay active log: %w", err)
			}
			// A rotated segment deleted mid-replay (lumberjack retention
			// or compression rename) is skipped; history is best-effort
			// while retention is actively pruning. Segments only ever
			// rename (log -> log.gz), so a retry-by-new-name helps.
			if alt := seg.path + ".gz"; alt != seg.path {
				gzSeg := seg
				gzSeg.path = alt
				if _, err2 := os.Stat(alt); err2 == nil {
					_, _ = copySegmentFrom(w, gzSeg, 0, cap)
				}
			}
		}
	}
	return nil
}

// streamLogAll writes the job's complete history (concatenated segments,
// oldest first) to w. Used by one-shot `godo logs`.
func streamLogAll(w io.Writer, logDir string) error {
	st := snapshotLogState(logDir)
	for _, seg := range st.segs {
		if _, err := copySegmentFrom(w, seg, 0, -1); err != nil {
			if seg.active {
				return fmt.Errorf("read log: %w", err)
			}
		}
	}
	return nil
}

// readLogAll returns the full history as bytes (one-shot + health probes).
func readLogAll(logDir string) ([]byte, error) {
	var buf bytes.Buffer
	if err := streamLogAll(&buf, logDir); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// tailPiece is one segment's slice of a tail result.
type tailPiece struct {
	seg    logSegment
	offset int64
}

// planLogTail computes which segment slices cover the last maxLines
// lines (newest → oldest walk), plus whether truncation happened.
func planLogTail(logDir string, maxLines int) ([]tailPiece, bool, error) {
	st := snapshotLogState(logDir)
	var pieces []tailPiece
	need := maxLines
	truncated := false
	for i := len(st.segs) - 1; i >= 0 && need > 0; i-- {
		seg := st.segs[i]
		off, lines, err := segmentTail(seg, need)
		if err != nil {
			continue
		}
		pieces = append(pieces, tailPiece{seg: seg, offset: off})
		need -= lines
		// Truncation when (a) the tail offset cut bytes inside this
		// segment (off > 0), or (b) older segments beyond this one still
		// hold lines. Exact cover starting at the oldest segment's byte
		// 0 is the only non-truncated case.
		if off > 0 || (need <= 0 && i > 0) {
			truncated = true
			break
		}
	}

	// reverse to oldest-first replay order
	for i, j := 0, len(pieces)-1; i < j; i, j = i+1, j-1 {
		pieces[i], pieces[j] = pieces[j], pieces[i]
	}
	return pieces, truncated, nil
}

// streamLogTail writes the last maxLines lines of history. maxLines <= 0
// = all. Returns whether truncation happened (#21 marker UX).
func streamLogTail(w io.Writer, logDir string, maxLines int) (bool, error) {
	if maxLines <= 0 {
		return false, streamLogAll(w, logDir)
	}
	pieces, truncated, err := planLogTail(logDir, maxLines)
	if err != nil {
		return false, err
	}
	for _, p := range pieces {
		_, _ = copySegmentFrom(w, p.seg, p.offset, -1)
	}
	return truncated, nil
}

// segmentTail finds where the segment's last maxLines lines begin.
// Returns the byte offset and the number of lines from there to EOF.
// .gz segments tail in memory (decompress, split, find boundary).
func segmentTail(seg logSegment, maxLines int) (int64, int, error) {
	if !strings.HasSuffix(seg.path, ".gz") {
		f, err := os.Open(seg.path)
		if err != nil {
			return 0, 0, err
		}
		defer func() { _ = f.Close() }()
		off, err := tailStartOffset(f, seg.size, maxLines)
		if err != nil {
			return 0, 0, err
		}
		lines := 1 // the trailing (possibly partial) line
		if off == 0 {
			lines = 0
		}
		return off, lines + countNewlines(f, off, seg.size), nil
	}
	// gz: decompress fully, find tail offset in decompressed space.
	rc, err := openSegmentReader(seg.path)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return 0, 0, err
	}
	off := tailOffsetBytes(data, maxLines)
	return int64(off), 1 + countNewlinesSlice(data[off:]), nil
}

// countNewlines counts '\n' in [from, size) of an open plain file.
func countNewlines(f *os.File, from, size int64) int {
	if size <= from {
		return 0
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return 0
	}
	buf := make([]byte, 32<<10)
	n := 0
	for {
		read, rerr := f.Read(buf)
		for i := 0; i < read; i++ {
			if buf[i] == '\n' {
				n++
			}
		}
		if rerr != nil {
			break
		}
	}
	return n
}

func countNewlinesSlice(b []byte) int {
	n := 0
	for _, c := range b {
		if c == '\n' {
			n++
		}
	}
	return n
}

// tailOffsetBytes mirrors tailStartOffset for in-memory content.
func tailOffsetBytes(data []byte, maxLines int) int {
	if maxLines <= 0 || len(data) == 0 {
		return 0
	}
	newlines := 0
	for i := len(data) - 1; i >= 0; i-- {
		if data[i] == '\n' {
			newlines++
			if newlines > maxLines {
				return i + 1
			}
		}
	}
	return 0
}
