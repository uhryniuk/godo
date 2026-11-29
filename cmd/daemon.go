package cmd

import (
	"context"
	"fmt"
	"os"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/daemon"
)

// runDaemonForeground runs the supervisor in this process (shared by
// `godo daemon run --fg` and the hidden supervisor double-fork target).
// The old bare `godo daemon` spelling was dropped rather than aliased:
// it now resolves to the `daemon` command GROUP, whose help lists
// status/shutdown/upgrade/run — self-documenting for anyone using the
// old muscle-memory form.
func runDaemonForeground() {
	cfg := config.InitConfig()
	d := daemon.New(config.GetSocketPath())
	d.SetBackoffPolicy(daemon.BackoffPolicy{
		RestartMax:       cfg.RestartMax,
		BackoffResetSecs: cfg.BackoffResetSecs,
	})
	d.SetRetention(cfg.Retention)
	if err := d.Run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
