package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureStderr runs fn with os.Stderr redirected, returning what was
// written (used to assert deprecation notices; #13 PR B).
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	fn()
	w.Close()
	os.Stderr = old
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	return buf.String()
}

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

// TestDeprecatedNotices: legacy commands are hidden and print a notice
// pointing at their replacement (#13 PR B). Daemon-free commands only —
// load/reload share the same notice mechanism.
func TestDeprecatedNotices(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	t.Run("services", func(t *testing.T) {
		if servicesCmd.Hidden != true {
			t.Error("deprecated aliases must be hidden from help")
		}
		out := captureStderr(t, func() { servicesCmd.Run(servicesCmd, nil) })
		if !strings.Contains(out, "'services' is deprecated") ||
			!strings.Contains(out, "godo service ls") {
			t.Errorf("notice wrong: %q", out)
		}
	})

	t.Run("template", func(t *testing.T) {
		if templateCmd.Hidden != true {
			t.Error("deprecated aliases must be hidden from help")
		}
		_ = templateCmd.Flags().Set("no-edit", "true")
		devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		oldOut := os.Stdout
		os.Stdout = devnull
		t.Cleanup(func() { os.Stdout = oldOut })
		out := captureStderr(t, func() { templateCmd.Run(templateCmd, []string{"docv"}) })
		if !strings.Contains(out, "'template' is deprecated") ||
			!strings.Contains(out, "godo service new") {
			t.Errorf("notice wrong: %q", out)
		}
	})
}
