package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/uhryniuk/godo/internal/job"
)

const hookTimeout = 10 * time.Second

// resolvedHooks is the effective hook set for one exit: service-level
// hooks replace the global hooks per event; only_final is service-level
// if set, else global (#15).
type resolvedHooks struct {
	onExit, onSuccess, onFail string
	onlyFinal                 bool
}

func (d *Daemon) resolveHooks(snap *job.Job) resolvedHooks {
	out := resolvedHooks{
		onExit:    d.hooksCfg.OnExit,
		onSuccess: d.hooksCfg.OnSuccess,
		onFail:    d.hooksCfg.OnFail,
		onlyFinal: d.hooksCfg.ResolveOnlyFinal(),
	}
	if snap.ServiceFile == "" {
		return out
	}
	if spec := d.svc.findByPath(snap.ServiceFile); spec != nil {
		h := spec.Hooks
		if h.OnExit != "" {
			out.onExit = h.OnExit
		}
		if h.OnSuccess != "" {
			out.onSuccess = h.OnSuccess
		}
		if h.OnFail != "" {
			out.onFail = h.OnFail
		}
		if h.OnlyFinal != nil {
			out.onlyFinal = *h.OnlyFinal
		}
	}
	return out
}

// expandHookTokens substitutes the documented tokens (#15).
func expandHookTokens(cmdline string, snap *job.Job, exitCode int, state string, logPath string) string {
	r := strings.NewReplacer(
		"%n", snap.Name,
		"%h", snap.ShortID(),
		"%e", fmt.Sprint(exitCode),
		"%s", string(state),
		"%L", logPath,
	)
	return r.Replace(cmdline)
}

// fireExitHooks runs the configured hooks for one terminal transition.
// Called after the registry save, so the recorded state is final and the
// log path is complete. Hook failures are logged, never propagated (#15).
func (d *Daemon) fireExitHooks(snap *job.Job, exitCode int, state job.State, final bool) {
	hooks := d.resolveHooks(snap)
	logPath := filepath.Join(snap.LogDir, outputLogName)

	run := func(event, cmdline string) {
		expanded := expandHookTokens(cmdline, snap, exitCode, string(state), logPath)
		ctx, cancel := context.WithTimeout(context.Background(), hookTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", expanded)
		cmd.Env = append(os.Environ(),
			"GODO_JOB_NAME="+snap.Name,
			"GODO_JOB_HASH="+snap.Hash,
			"GODO_EXIT_CODE="+fmt.Sprint(exitCode),
			"GODO_STATE="+string(state),
			"GODO_LOG_PATH="+logPath,
		)
		if err := cmd.Run(); err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				slog.Warn("hook timed out", "event", event, "job", snap.Name, "after", hookTimeout)
				return
			}
			slog.Warn("hook failed", "event", event, "job", snap.Name, "err", err)
		}
	}

	if hooks.onExit != "" && final {
		run("on_exit", hooks.onExit)
	}
	if hooks.onFail != "" && state == job.Failed && final {
		run("on_fail", hooks.onFail)
	}
	if hooks.onSuccess != "" && state == job.Completed {
		run("on_success", hooks.onSuccess)
	}
}
