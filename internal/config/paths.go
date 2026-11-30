package config

import (
	"log"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

const (
	CONFIG_DIR  = ".godo"
	CONFIG_FILE = "config.toml"
	JOB_DIR     = ".hash"
	SERVICE_DIR = "services"
	STATE_DIR   = "state"
	DOCS_DIR    = "docs"
	SOCKET_FILE = "godo.sock"
)

// CliConfig is the parsed contents of ~/.godo/config.toml. Fields are
// optional; missing keys keep their zero value.
type CliConfig struct {
	// Editor is the command to launch when an interactive edit is needed
	// (e.g. `godo template`). Overridden by $EDITOR at resolution time.
	Editor string `toml:"editor"`

	// Restart backoff knobs (#3). 0 keeps the built-in defaults
	// (restart_max 20, backoff_reset_secs 60); restart_max < 0 = unlimited.
	RestartMax       int `toml:"restart_max"`
	BackoffResetSecs int `toml:"backoff_reset_secs"`

	// AttachReplayLines caps the history replayed by `godo attach` and the
	// TUI log viewer (#21). Absent = 1000; explicit 0 = unlimited
	// (pointer so "absent" and "0" stay distinguishable).
	AttachReplayLines *int `toml:"attach_replay_lines"`

	// Exit hooks (#15) — global defaults; services override per event in
	// their own [hooks] table.
	Hooks HooksConfig `toml:"hooks"`

	// Retention governs registry/log-dir housekeeping (#7).
	Retention RetentionConfig `toml:"retention"`

	// Log governs per-job output.log rotation (#60). Absent = legacy
	// single-file behavior.
	Log LogConfig `toml:"log"`

	// Queues are named concurrency domains ([queues.NAME], #64). Jobs
	// opt in via --queue / service spec queue; everyone else runs
	// immediately as today.
	Queues QueuesConfig `toml:"queues"`

	// Remote is the SERVER [remote] section (#66): optional TCP+TLS
	// serving. Empty listen = off (unix socket only).
	Remote RemoteConfig `toml:"remote"`

	// Remotes are CLIENT definitions ([remotes.NAME], #66): address,
	// shared secret, and the pinned server-cert fingerprint (TOFU on
	// first connect). Used by `godo -R name ...`.
	Remotes map[string]RemoteDef `toml:"remotes"`

	// AttachSteal makes attach take over the session by default (closing
	// existing clients cleanly) instead of joining it shared (#20).
	// Absent = false (shared is the default).
	AttachSteal *bool `toml:"attach_steal"`

	// CopyEnv controls whether ad-hoc jobs inherit the launching shell's
	// environment (sudo -E semantics, #8) or the daemon's (legacy).
	// Absent = true; explicit false restores legacy behavior.
	CopyEnv *bool `toml:"copy_env"`
}

// ResolveAttachReplayLines applies the default (1000) when the key is
// absent; an explicit 0 means unlimited.
func (c *CliConfig) ResolveAttachReplayLines() int {
	if c == nil || c.AttachReplayLines == nil {
		return 1000
	}
	return *c.AttachReplayLines
}

// InitConfig is an idempotent scaffolding function: it ensures every
// directory under ~/.godo exists (mode 0700 — the state dir holds job logs
// and a control socket; tightened from 0755 per #12), touches the config
// file, and parses any user values from it.
func InitConfig() *CliConfig {

	// Ensure all config paths exist. Existing installs installed at 0755 are
	// tightened to 0700 best-effort (best-effort; later fs ops surface real
	// failures).
	dirs := []string{GetConfigPath(), GetJobDir(), GetServiceDir(), GetStateDir()}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err == nil {
			_ = os.Chmod(dir, 0o700) //nolint:errcheck // tighten pre-0700 installs; ignore refusals
		}
	}

	// Touch the config file so subsequent reads find it.
	file, err := os.OpenFile(GetConfigFile(), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		log.Fatal(err)
	}
	_ = file.Close()

	var cfg CliConfig
	if _, err := toml.DecodeFile(GetConfigFile(), &cfg); err != nil {
		log.Fatalf("godo: parse %s: %v", GetConfigFile(), err)
	}
	return &cfg
}

// ResolveEditor returns the editor command to launch for interactive
// editing. Precedence: $EDITOR env var > config.Editor > "vim".
func (c *CliConfig) ResolveEditor() string {
	if e := os.Getenv("EDITOR"); e != "" {
		return e
	}
	if c != nil && c.Editor != "" {
		return c.Editor
	}
	return "vim"
}

func GetConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	return filepath.Join(home, CONFIG_DIR)
}

func GetConfigFile() string {
	return filepath.Join(GetConfigPath(), CONFIG_FILE)
}

func GetJobDir() string {
	return filepath.Join(GetConfigPath(), JOB_DIR)
}

func GetServiceDir() string {
	return filepath.Join(GetConfigPath(), SERVICE_DIR)
}

func GetStateDir() string {
	return filepath.Join(GetConfigPath(), STATE_DIR)
}

func GetLogDir(jobID string) string {
	return filepath.Join(GetStateDir(), jobID)
}

// GetDocsDir is where the embedded runtime docs materialize for agents
// to read directly (#71).
func GetDocsDir() string {
	return filepath.Join(GetConfigPath(), DOCS_DIR)
}

func GetSocketPath() string {
	return filepath.Join(GetStateDir(), SOCKET_FILE)
}
