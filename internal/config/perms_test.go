package config

import (
	"os"
	"path/filepath"
	"testing"
)

// InitConfig must create all godo dirs at 0700 and tighten pre-existing
// looser dirs (#12 item 1).
func TestInitConfigDirPerms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Pre-existing ~/.godo with loose perms simulates an old install.
	loose := filepath.Join(home, ".godo")
	if err := os.MkdirAll(loose, 0o755); err != nil {
		t.Fatal(err)
	}

	if cfg := InitConfig(); cfg == nil {
		t.Fatal("InitConfig returned nil")
	}

	for _, dir := range []string{GetConfigPath(), GetStateDir(), GetServiceDir(), GetJobDir()} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if got := info.Mode().Perm(); got != 0o700 {
			t.Errorf("%s: perms = %o, want 700", dir, got)
		}
	}
}

// TestResolveAttachReplayLines: absent key = default 1000; explicit 0 =
// unlimited (#21).
func TestResolveAttachReplayLines(t *testing.T) {
	var absent CliConfig
	if got := absent.ResolveAttachReplayLines(); got != 1000 {
		t.Errorf("absent config should default to 1000, got %d", got)
	}
	zero := 0
	explicit := &CliConfig{AttachReplayLines: &zero}
	if got := explicit.ResolveAttachReplayLines(); got != 0 {
		t.Errorf("explicit 0 should mean unlimited, got %d", got)
	}
	n := 50
	limited := &CliConfig{AttachReplayLines: &n}
	if got := limited.ResolveAttachReplayLines(); got != 50 {
		t.Errorf("explicit 50 should be honored, got %d", got)
	}
}
