package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
)

// hashDirRe matches per-job log dir names inside the state dir. Only
// hash-named dirs are orphan-sweep candidates — never touch anything else
// a user may keep there (#7).
var hashDirRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// sweepCandidates selects jobs that retention would remove: terminal-state
// jobs beyond the configured age/count/cron limits. Running, paused, and
// pending jobs are never candidates. Oldest-exited first.
func sweepCandidates(jobs []job.Job, cfg config.ResolvedRetention, now time.Time) []job.Job {
	var terminal []job.Job
	for _, j := range jobs {
		switch j.State {
		case job.Completed, job.Failed, job.Cancelled:
			terminal = append(terminal, j)
		}
	}
	sort.Slice(terminal, func(a, b int) bool {
		if terminal[a].ExitedAt.Equal(terminal[b].ExitedAt) {
			return terminal[a].Hash < terminal[b].Hash
		}
		return terminal[a].ExitedAt.After(terminal[b].ExitedAt) // newest first
	})

	selected := make(map[string]bool)

	// Age limit (all terminal jobs).
	if cfg.MaxAgeDays > 0 {
		cutoff := now.AddDate(0, 0, -cfg.MaxAgeDays)
		for _, j := range terminal {
			if !j.ExitedAt.IsZero() && j.ExitedAt.Before(cutoff) {
				selected[j.Hash] = true
			}
		}
	}

	// Count limit (all terminal jobs): keep the newest MaxJobs.
	if cfg.MaxJobs > 0 && len(terminal) > cfg.MaxJobs {
		for _, j := range terminal[cfg.MaxJobs:] {
			selected[j.Hash] = true
		}
	}

	// Cron-fired entries are pure history; bound them by count and age.
	var cron []job.Job
	for _, j := range terminal {
		if j.CronSchedule != "" {
			cron = append(cron, j)
		}
	}
	if cfg.CronKeep > 0 && len(cron) > cfg.CronKeep {
		for _, j := range cron[cfg.CronKeep:] {
			selected[j.Hash] = true
		}
	}
	if cfg.CronMaxAgeDays > 0 {
		cutoff := now.AddDate(0, 0, -cfg.CronMaxAgeDays)
		for _, j := range cron {
			if !j.ExitedAt.IsZero() && j.ExitedAt.Before(cutoff) {
				selected[j.Hash] = true
			}
		}
	}

	var out []job.Job
	for _, j := range terminal {
		if selected[j.Hash] {
			out = append(out, j)
		}
	}
	return out
}

// sweepRetention removes candidate jobs (unless dryRun) along with their
// log dirs. Work is capped per sweep so boot stays fast on huge
// registries.
func (d *Daemon) sweepRetention(dryRun bool) (removed []job.Job) {
	cfg := config.ResolveRetention(d.retention)
	candidates := sweepCandidates(d.registry.Snapshot(), cfg, time.Now())
	if len(candidates) > 500 {
		candidates = candidates[:500]
	}
	for _, j := range candidates {
		if !dryRun {
			d.registry.Remove(j.Hash)
			d.runner.CancelRestart(j.Hash)
			if j.LogDir != "" {
				if err := os.RemoveAll(j.LogDir); err != nil {
					slog.Warn("retention: remove log dir", "path", j.LogDir, "err", err)
				}
			}
		}
		removed = append(removed, j)
	}
	if len(removed) > 0 && !dryRun {
		if err := d.Save(); err != nil {
			slog.Warn("retention: save after sweep", "err", err)
		}
		slog.Info("retention sweep", "removed", len(removed))
	}
	return removed
}

// sweepOrphanDirs deletes hash-named state dirs with no registry entry —
// the log dirs a lost/reset registry leaves behind (548 in the real-world
// dogfooding state). Returns how many were removed (or would be, dryRun).
func (d *Daemon) sweepOrphanDirs(dryRun bool) int {
	known := make(map[string]bool, 1)
	for _, j := range d.registry.Snapshot() {
		known[j.Hash] = true
	}
	entries, err := os.ReadDir(d.stateDir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !hashDirRe.MatchString(name) || known[name] {
			continue
		}
		if !dryRun {
			if err := os.RemoveAll(filepath.Join(d.stateDir, name)); err != nil {
				slog.Warn("orphan sweep: remove dir", "path", name, "err", err)
				continue
			}
		}
		n++
	}
	if n > 0 {
		slog.Info("orphan log-dir sweep", "dirs", n, "dry_run", dryRun)
	}
	return n
}
