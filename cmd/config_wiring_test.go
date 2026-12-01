package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/uhryniuk/godo/internal/config"
)

// TestConfigParsesAllKnobs: regression for the #55/#71 silent-noop class —
// every config knob the daemon wires must actually parse from disk. When a
// new knob is added to CliConfig, add it here.
func TestConfigParsesAllKnobs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfgDir := filepath.Join(home, ".godo")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `
restart_max = 5
backoff_reset_secs = 30
attach_replay_lines = 7
attach_steal = true
copy_env = false

[hooks]
on_exit = "echo exit"
on_fail = "echo fail"
only_final = false

[retention]
max_jobs = 100
cron_keep = 10

[log]
max_mb = 50
max_files = 3
compress = true

[queues.builds]
max_parallel = 2

[queues.deploys]
max_parallel = 1

[remote]
listen = "127.0.0.1:7700"

[remotes.buildbox]
address = "127.0.0.1:7700"
secret = "shh"
fingerprint = "abc123"

`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.InitConfig()
	if cfg.RestartMax != 5 || cfg.BackoffResetSecs != 30 {
		t.Errorf("backoff knobs: %+v", cfg)
	}
	if cfg.AttachReplayLines == nil || *cfg.AttachReplayLines != 7 {
		t.Errorf("attach_replay_lines: %+v", cfg.AttachReplayLines)
	}
	if cfg.AttachSteal == nil || !*cfg.AttachSteal {
		t.Error("attach_steal: want true")
	}
	if cfg.CopyEnv == nil || *cfg.CopyEnv {
		t.Error("copy_env=false must parse as explicit false")
	}
	if cfg.Hooks.OnExit != "echo exit" || cfg.Hooks.OnFail != "echo fail" {
		t.Errorf("hooks: %+v", cfg.Hooks)
	}
	if cfg.Hooks.OnlyFinal == nil || *cfg.Hooks.OnlyFinal {
		t.Error("only_final=false must parse as explicit false")
	}
	if cfg.Retention.MaxJobs != 100 || cfg.Retention.CronKeep != 10 {
		t.Errorf("retention: %+v", cfg.Retention)
	}
	if cfg.Log.MaxMB != 50 || cfg.Log.MaxFiles != 3 || !cfg.Log.Compress {
		t.Errorf("[log] rotation knobs: %+v", cfg.Log)
	}
	if len(cfg.Queues) != 2 {
		t.Fatalf("[queues]: want 2 defs, got %+v", cfg.Queues)
	}
	if cfg.Queues["builds"].MaxParallel != 2 || cfg.Queues["deploys"].MaxParallel != 1 {
		t.Errorf("[queues] knobs: %+v", cfg.Queues)
	}
	if cfg.Remote.Listen != "127.0.0.1:7700" {
		t.Errorf("[remote] listen: %+v", cfg.Remote)
	}
	def, ok := cfg.GetRemote("buildbox")
	if !ok || def.Address != "127.0.0.1:7700" || def.Secret != "shh" || def.Fingerprint != "abc123" {
		t.Errorf("[remotes.buildbox]: %+v (ok=%v)", def, ok)
	}
}
