package config

// RetentionConfig holds the [retention] section of config.toml (#7).
// Semantics per knob:
//
//	max_jobs         0 = unlimited (ad-hoc jobs are never auto-removed
//	                     unless you set a cap)
//	max_age_days     0 = unlimited
//	cron_keep        0 = built-in default 500, -1 = unlimited — cron-fired
//	                     entries are pure history and would otherwise grow
//	                     forever (~1440/day at @every 1m)
//	cron_max_age_days 0 = built-in default 14, -1 = unlimited
//
// Running, paused, and pending jobs are never candidates.
type RetentionConfig struct {
	MaxJobs        int `toml:"max_jobs"`
	MaxAgeDays     int `toml:"max_age_days"`
	CronKeep       int `toml:"cron_keep"`
	CronMaxAgeDays int `toml:"cron_max_age_days"`
}

// ResolvedRetention is RetentionConfig with defaults applied.
type ResolvedRetention struct {
	MaxJobs        int
	MaxAgeDays     int // days; 0 = unlimited
	CronKeep       int
	CronMaxAgeDays int // days; 0 = unlimited
}

const (
	defaultCronKeep       = 500
	defaultCronMaxAgeDays = 14
)

func ResolveRetention(rc RetentionConfig) ResolvedRetention {
	r := ResolvedRetention{
		MaxJobs:    rc.MaxJobs,
		MaxAgeDays: rc.MaxAgeDays,
	}
	switch {
	case rc.CronKeep > 0:
		r.CronKeep = rc.CronKeep
	case rc.CronKeep < 0:
		r.CronKeep = 0 // 0 = unlimited in resolved form
	default:
		r.CronKeep = defaultCronKeep
	}
	switch {
	case rc.CronMaxAgeDays > 0:
		r.CronMaxAgeDays = rc.CronMaxAgeDays
	case rc.CronMaxAgeDays < 0:
		r.CronMaxAgeDays = 0
	default:
		r.CronMaxAgeDays = defaultCronMaxAgeDays
	}
	return r
}
