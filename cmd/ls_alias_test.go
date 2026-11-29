package cmd

import "testing"

// TestLsAliasResolves: `godo ls` must resolve to the list command (#13
// consolidation kept ps; ls joins it as the short spelling).
func TestLsAliasResolves(t *testing.T) {
	registerCommands()
	for _, name := range []string{"ls", "ps", "list"} {
		cmd, _, err := rootCmd.Find([]string{name})
		if err != nil {
			t.Errorf("%s: find error: %v", name, err)
			continue
		}
		if cmd == nil || cmd.Name() != "list" {
			t.Errorf("%s resolved to %v, want list", name, cmd)
		}
	}
}
