//go:build linux

package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
)

// TestParseIOnice pins spec parsing: plain number = best-effort level;
// class:level explicit; garbage rejected.
func TestParseIOnice(t *testing.T) {
	cases := []struct {
		spec      string
		wantClass int
		wantLevel int
		wantErr   bool
	}{
		{"4", 2, 4, false},
		{"0", 2, 0, false},
		{"7", 2, 7, false},
		{"2:4", 2, 4, false},
		{"3:0", 3, 0, false},
		{"1:0", 1, 0, false},
		{"8", 0, 0, true},   // level out of range
		{"2:9", 0, 0, true}, // level out of range
		{"4:2", 0, 0, true}, // class out of range
		{"abc", 0, 0, true},
		{"", 0, 0, true},
	}
	for _, tc := range cases {
		val, err := parseIOnice(tc.spec)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%q: want error, got val=%d", tc.spec, val)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tc.spec, err)
			continue
		}
		gotClass := int(val >> ioprioClassShift)
		gotLevel := int(val & ((1 << ioprioClassShift) - 1))
		if gotClass != tc.wantClass || gotLevel != tc.wantLevel {
			t.Errorf("%q: got class=%d level=%d, want %d:%d", tc.spec, gotClass, gotLevel, tc.wantClass, tc.wantLevel)
		}
	}
}

// TestApplyIOniceEndToEnd: a real --ionice job runs with the requested
// ioprio, verified via ioprio_get on the leader pid. Needs the test
// binary to run unprivileged (best-effort classes are unprivileged).
func TestApplyIOniceEndToEnd(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as non-root for best-effort semantics parity")
	}
	r, reg := newTestRunner(t)
	j := job.New("/bin/sh", []string{"-c", "sleep 5"},
		job.WithLogDir(filepath.Join(t.TempDir(), "log")),
		job.WithIOnice("2:4"))
	if err := reg.Add(j); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(j); err != nil {
		t.Fatal(err)
	}

	// Poll for the leader pid, then read back its ioprio.
	var pid int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if snap, err := reg.GetCopy(j.Hash); err == nil && snap.PID > 0 {
			pid = snap.PID
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("job never started")
	}
	t.Cleanup(func() { _ = r.Stop(j.Hash) })

	class, level, err := queryIOnice(pid)
	if err != nil {
		t.Fatalf("ioprio_get pid=%d: %v", pid, err)
	}
	if class != 2 || level != 4 {
		t.Errorf("leader ioprio = class %d level %d, want class 2 level 4", class, level)
	}
	// Child inheritance is kernel fork semantics; the leader check above
	// is the assertion we can make from outside the process tree.
}
