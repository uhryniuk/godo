package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureStderr runs fn with os.Stderr redirected, returning what was
// written (used to assert deprecation notices; #13 PR B).

// TestServiceNewScaffold: `godo service new NAME --no-edit` writes a
// scaffold into the (HOME-derived) services dir and the output uses the
// new phrasing (#13 PR B).
func TestServiceNewScaffold(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = devnull, devnull
	t.Cleanup(func() { os.Stdout, os.Stderr = oldOut, oldErr })

	if err := serviceNewCmd.Flags().Set("no-edit", "true"); err != nil {
		t.Fatal(err)
	}
	serviceNewCmd.Run(serviceNewCmd, []string{"docverifier"})

	path := filepath.Join(home, ".godo", "services", "docverifier.toml")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("scaffold not written: %v", err)
	}
	if !strings.Contains(string(body), "service reload") {
		t.Errorf("scaffold should use the new 'godo service reload' phrasing")
	}
}

// TestDeprecatedRemoved (#68, v2.0): the RFC #13 migration contract is
// complete — both surfaces shipped, notices shipped, now the aliases
// are GONE. The names must not resolve to any command.
func TestDeprecatedRemoved(t *testing.T) {
	for _, name := range []string{"services", "template", "load", "reload", "shutdown", "upgrade"} {
		cmd, _, err := rootCmd.Find([]string{name})
		if err == nil && cmd != nil && cmd.Name() == name {
			t.Errorf("deprecated alias %q still resolves — RFC #13 removal leaked", name)
		}
	}
}
