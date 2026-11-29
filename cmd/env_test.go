package cmd

import (
	"os"
	"strings"
	"testing"
)

// TestBuildEnvSnapshotScrubbing covers the CLI-side snapshot builder rules
// (#8): BASH_FUNC_* stripped, oversized values dropped, normal vars kept.
func TestBuildEnvSnapshotScrubbing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("GODO_KEEP_ME", "yes")
	t.Setenv("BASH_FUNC_mal%%", "() { evil; }")
	big := strings.Repeat("x", 100<<10) // > 64KiB per-var cap
	t.Setenv("GODO_BIG", big)

	got := buildEnvSnapshot()
	if got["GODO_KEEP_ME"] != "yes" {
		t.Error("normal var missing from snapshot")
	}
	if _, ok := got["BASH_FUNC_mal%%"]; ok {
		t.Error("BASH_FUNC_* must be scrubbed")
	}
	if _, ok := got["GODO_BIG"]; ok {
		t.Error("oversized var must be dropped")
	}
}

// TestCopyEnvFalse: copy_env = false in config restores legacy behavior
// (nil snapshot → daemon env).
func TestCopyEnvFalse(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	cfgDir := dir + "/.godo"
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgDir+"/config.toml", []byte("copy_env = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := buildEnvSnapshot(); got != nil {
		t.Errorf("copy_env=false must produce nil snapshot, got %d vars", len(got))
	}
}
