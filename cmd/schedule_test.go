package cmd

import (
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/job"
)

func TestParseSchedule(t *testing.T) {
	now := time.Now()

	// --delay
	got, err := parseSchedule("30m", "")
	if err != nil {
		t.Fatalf("delay 30m: %v", err)
	}
	if d := got.Sub(now); d < 29*time.Minute || d > 31*time.Minute {
		t.Errorf("delay 30m resolved to %v from now", d)
	}

	// mutually exclusive
	if _, err := parseSchedule("1h", "10:00"); err == nil {
		t.Error("--delay + --at must be rejected")
	}

	// HH:MM in the past → tomorrow
	past := now.Add(-2 * time.Hour).Format("15:04")
	got, err = parseSchedule("", past)
	if err != nil {
		t.Fatalf("at HH:MM past: %v", err)
	}
	if !got.After(now.Add(12 * time.Hour)) {
		t.Errorf("past HH:MM should resolve to tomorrow, got %v", got)
	}

	// HH:MM in the future → today
	future := now.Add(2 * time.Hour).Format("15:04")
	got, err = parseSchedule("", future)
	if err != nil {
		t.Fatalf("at HH:MM future: %v", err)
	}
	if d := got.Sub(now); d <= 0 || d > 3*time.Hour {
		t.Errorf("future HH:MM should be today within ~2h, got %v", d)
	}

	// RFC3339
	got, err = parseSchedule("", "2027-01-01T09:00:00Z")
	if err != nil {
		t.Fatalf("at RFC3339: %v", err)
	}
	if want := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("RFC3339 = %v, want %v", got, want)
	}

	// garbage
	if _, err := parseSchedule("", "not-a-time"); err == nil {
		t.Error("bad --at must error")
	}
	if _, err := parseSchedule("nope", ""); err == nil {
		t.Error("bad --delay must error")
	}
	if _, err := parseSchedule("-5m", ""); err == nil {
		t.Error("negative --delay must error")
	}
}

func TestResolveWaitTargets(t *testing.T) {
	jobs := []job.Job{
		{Hash: "aaaaaaaa1", Name: "web"},
		{Hash: "bbbbbbbb2", Name: "db"},
		{Hash: "cccccccc3", Name: "web-2"},
	}

	// exact name
	got, err := resolveWaitTargets(jobs, []string{"web"})
	if err != nil || len(got) != 1 || got[0].Hash != "aaaaaaaa1" {
		t.Errorf("exact name: %v %v", got, err)
	}
	// hash prefix
	got, err = resolveWaitTargets(jobs, []string{"bbbb"})
	if err != nil || len(got) != 1 || got[0].Name != "db" {
		t.Errorf("hash prefix: %v %v", got, err)
	}
	// multiple targets
	got, err = resolveWaitTargets(jobs, []string{"web", "db"})
	if err != nil || len(got) != 2 {
		t.Errorf("multi: %v %v", got, err)
	}
	// unknown
	if _, err := resolveWaitTargets(jobs, []string{"nope"}); err == nil {
		t.Error("unknown target must error")
	}
}

func TestParseWaitTimeout(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"0", 0},
		{"10", 10 * time.Second},
		{"1.5", 1500 * time.Millisecond},
		{"500ms", 500 * time.Millisecond},
		{"1m", time.Minute},
	}
	for _, tc := range cases {
		got, err := parseWaitTimeout(tc.in)
		if err != nil {
			t.Errorf("parseWaitTimeout(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseWaitTimeout(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if _, err := parseWaitTimeout("bogus"); err == nil {
		t.Error("non-numeric non-duration must error")
	}
}
