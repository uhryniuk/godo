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
