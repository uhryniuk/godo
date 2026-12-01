package cmd

import (
	"context"
	"fmt"
	"github.com/uhryniuk/godo/internal/config"

	"github.com/uhryniuk/godo/internal/daemon"
)

// runDaemonForeground runs the supervisor in this process (shared by
// `godo daemon run --fg` and the hidden supervisor double-fork target).
// The old bare `godo daemon` spelling was dropped rather than aliased:
// it now resolves to the `daemon` command GROUP, whose help lists
// status/shutdown/upgrade/run — self-documenting for anyone using the
// old muscle-memory form.
func runDaemonForeground() error {
	cfg := config.InitConfig()
	d := daemon.New(config.GetSocketPath())
	d.SetBackoffPolicy(daemon.BackoffPolicy{
		RestartMax:       cfg.RestartMax,
		BackoffResetSecs: cfg.BackoffResetSecs,
	})
	d.SetRetention(cfg.Retention)
	if logCfg, logErr := config.ResolveLog(cfg.Log); logErr != nil {
		return fmt.Errorf("config [log]: %w", logErr)
	} else {
		d.SetLogRotation(logCfg)
	}
	if queueCfg, queueErr := config.ResolveQueues(cfg.Queues); queueErr != nil {
		return fmt.Errorf("config [queues]: %w", queueErr)
	} else {
		d.SetQueues(queueCfg)
	}
	// Remote frontend (#66): empty listen = off (unix socket only).
	d.SetRemoteListen(cfg.Remote.Listen)
	// Wire every config knob HERE. A knob that skips this function is
	// dead in production even if its unit tests pass — that's how global
	// [hooks] were silently broken between #55 and #71 (tests construct
	// daemons directly and set hooks themselves, masking the gap).
	d.SetHooks(cfg.Hooks)
	d.SetDocs(manDocsFS)
	return d.Run(context.Background())
}
