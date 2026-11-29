package cmd

import (
	"testing"

	"github.com/uhryniuk/godo/internal/job"
)

func TestFilterListTable(t *testing.T) {
	mk := func(name string, s job.State) job.Job {
		j := job.New("/bin/true", nil)
		j.Name = name
		j.State = s
		return *j
	}
	var jobs []job.Job
	jobs = append(jobs, mk("run1", job.Running), mk("pause1", job.Paused))
	for i := 0; i < 25; i++ {
		jobs = append(jobs, mk(fmtName(i), job.Completed))
	}

	got := filterListTable(jobs, false)
	// 2 live + 20 newest finished = 22.
	if len(got) != 22 {
		t.Errorf("default filter: got %d rows, want 22 (2 live + 20 finished)", len(got))
	}
	for _, j := range got {
		if j.State == job.Running || j.State == job.Paused {
			continue
		}
		break
	}

	got = filterListTable(jobs, true)
	if len(got) != len(jobs) {
		t.Errorf("-a must return everything: got %d, want %d", len(got), len(jobs))
	}
}

func fmtName(i int) string {
	return "done-" + string(rune('a'+i%26)) + string(rune('0'+i/26))
}
