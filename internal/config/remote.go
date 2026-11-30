package config

import (
	"os"
	"strings"
)

// RemoteConfig is the server-side [remote] table (#66): when Listen is
// set, the daemon additionally serves TCP+TLS with shared-secret auth.
type RemoteConfig struct {
	Listen string `toml:"listen"`
}

// RemoteDef is one client-side [remotes.NAME] table (#66).
type RemoteDef struct {
	Address string `toml:"address"`
	Secret  string `toml:"secret"`
	// Fingerprint pins the server cert (SHA256 hex, no colons). Empty =
	// TOFU on first connect (the CLI records it after a successful
	// exchange); a later mismatch is a loud refusal.
	Fingerprint string `toml:"fingerprint"`
}

// GetRemote returns a client remote definition by name.
func (c *CliConfig) GetRemote(name string) (RemoteDef, bool) {
	if c.Remotes == nil {
		return RemoteDef{}, false
	}
	rd, ok := c.Remotes[name]
	return rd, ok
}

// SetRemoteFingerprint persists a pinned fingerprint for a remote
// (TOFU first-connect) by appending/patching the [remotes.NAME] table
// in config.toml. Targeted edit: the file is operator-owned, so we
// don't rewrite unrelated content.
func SetRemoteFingerprint(name, fingerprint string) error {
	path := GetConfigFile()
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(body), "\n")
	table := "[remotes." + name + "]"
	fpLine := "fingerprint = \"" + fingerprint + "\""
	inTable := false
	tableIdx := -1
	fpIdx := -1
	for i, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if inTable {
				break // next table started; insert fingerprint before this
			}
			if trimmed == table {
				inTable = true
				tableIdx = i
			}
		} else if inTable && strings.HasPrefix(trimmed, "fingerprint") {
			fpIdx = i
		}
	}
	switch {
	case fpIdx >= 0:
		lines[fpIdx] = fpLine
	case tableIdx >= 0:
		insertAt := tableIdx + 1
		for insertAt < len(lines) && strings.TrimSpace(lines[insertAt]) != "" &&
			!strings.HasPrefix(strings.TrimSpace(lines[insertAt]), "[") {
			insertAt++
		}
		lines = append(lines[:insertAt], append([]string{fpLine}, lines[insertAt:]...)...)
	default:
		lines = append(lines, "", table, "address = \"(set address first)\"", fpLine)
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600)
}
