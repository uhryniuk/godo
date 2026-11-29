package config

// HooksConfig is the [hooks] section of config.toml (#15): commands run
// by the daemon when a job reaches a terminal state. Tokens %n %h %e %s
// %L expand to name / hash / exit code / state / log path; the same
// values are exported as GODO_* environment variables.
type HooksConfig struct {
	OnExit    string `toml:"on_exit"`    // every terminal state (incl. cancelled)
	OnSuccess string `toml:"on_success"` // exit 0 only
	OnFail    string `toml:"on_fail"`    // non-zero exit only
	// OnlyFinal suppresses on_exit/on_fail while the restart policy is
	// about to respawn the job (backoff #3) — one notification at the end
	// instead of one per crash. Absent = true; explicit false = fire every
	// time.
	OnlyFinal *bool `toml:"only_final"`
}

// ResolveOnlyFinal applies the default (true) when absent.
func (h HooksConfig) ResolveOnlyFinal() bool {
	if h.OnlyFinal == nil {
		return true
	}
	return *h.OnlyFinal
}
