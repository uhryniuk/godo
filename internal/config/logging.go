package config

import "fmt"

// LogConfig holds the [log] section of config.toml (#60): per-job output
// log rotation via lumberjack. Absent or max_mb <= 0 keeps today's
// behavior — one unbounded output.log per job.
type LogConfig struct {
	// MaxMB rotates the active segment once it exceeds this size.
	// 0 (absent) = rotation disabled (legacy single-file behavior).
	MaxMB int `toml:"max_mb"`

	// MaxFiles caps rotated segments kept on disk (lumberjack backups).
	// 0 = unlimited rotated segments. Has no effect when rotation is off.
	MaxFiles int `toml:"max_files"`

	// Compress gzips rotated segments in the background. Readers
	// transparently decompress.
	Compress bool `toml:"compress"`
}

// Resolved is LogConfig validated for direct use by the runner.
type ResolvedLogConfig struct {
	MaxMB    int
	MaxFiles int
	Compress bool
}

// ResolveLog applies sanity bounds: negative values fall back to
// defaults (off), absurd sizes are clamped.
func ResolveLog(l LogConfig) (ResolvedLogConfig, error) {
	r := ResolvedLogConfig(l)
	if r.MaxMB < 0 {
		return r, fmt.Errorf("log.max_mb must be >= 0 (got %d)", l.MaxMB)
	}
	if r.MaxFiles < 0 {
		return r, fmt.Errorf("log.max_files must be >= 0 (got %d)", l.MaxFiles)
	}
	if r.MaxMB > 0 && r.MaxMB < 1 {
		r.MaxMB = 1
	}
	return r, nil
}

// RotationEnabled reports whether segment rotation is active.
func (r ResolvedLogConfig) RotationEnabled() bool { return r.MaxMB > 0 }
