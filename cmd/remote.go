package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/uhryniuk/godo/internal/autospawn"
	"os"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/proto"
)

// flagRemote is the -R/--remote selector: operate on a named remote
// daemon ([remotes.NAME] in config.toml) instead of the local socket
// (#66). Wired as a root persistent flag (inherited by subcommands) and
// consumed as a leading flag in the bare job-spec form.
var flagRemote string

// targetClient returns the client for the selected target. Local:
// ensure the daemon is running + unix socket. Remote (-R name): TLS +
// shared-secret auth, TOFU-pinning the server cert on first connect.
func targetClient() (*proto.Client, error) {
	probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg := config.InitConfig()
	if flagRemote == "" {
		sock := config.GetSocketPath()
		if err := autospawn.EnsureRunning(probeCtx, sock, autospawn.SpawnSupervisor); err != nil {
			return nil, err
		}
		return proto.NewClient(sock), nil
	}
	def, ok := cfg.GetRemote(flagRemote)
	if !ok {
		return nil, fmt.Errorf("remote %q is not defined in config.toml [remotes.%s]", flagRemote, flagRemote)
	}
	rd := &proto.RemoteDial{
		Address:     def.Address,
		Secret:      def.Secret,
		Fingerprint: def.Fingerprint,
	}
	c := proto.NewRemoteClient(rd)
	// Auth on a probe connection; TOFU-persist the fingerprint on first
	// contact so later cert swaps are loud refusals.
	conn, err := c.Dial(probeCtx)
	if err != nil {
		return nil, err
	}
	_ = conn.Close()
	if rd.PinnedFingerprint != "" && rd.PinnedFingerprint != def.Fingerprint {
		if perr := config.SetRemoteFingerprint(flagRemote, rd.PinnedFingerprint); perr != nil {
			fmt.Fprintf(os.Stderr, "godo: could not persist pinned fingerprint: %v\n", perr)
		} else {
			fmt.Printf("pinned remote %q fingerprint %s (first connect)\n", flagRemote, rd.PinnedFingerprint)
		}
	}
	return c, nil
}
