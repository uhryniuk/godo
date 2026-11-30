// Package daemon implements the godo supervisor daemon. It listens on a
// Unix socket, dispatches RPCs from the proto package, owns the registry
// of jobs, and supervises every child process via Runner.
package daemon

import (
	"github.com/cloudflare/tableflip"

	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// Version is bumped when the wire protocol or daemon-visible behaviour changes.
const Version = "1.1.0"

// Daemon is the supervisor server. Construct with New and call Run to block.
type Daemon struct {
	socketPath string
	stateDir   string
	serviceDir string

	registry *Registry
	runner   *Runner
	svc      *services
	cron     *cronner

	// Restart backoff knobs (#3), set via SetBackoffPolicy. Defaults apply
	// when zero (defaultRestartMax / defaultBackoffResetSecs).
	restartMax       int
	backoffResetSecs int

	startedAt time.Time

	// Exit hooks (#15), set via SetHooks.
	hooksCfg config.HooksConfig

	// Job metrics sampler state (#17).
	metrics *metricsStore

	// Embedded runtime docs (#71) — materialized to <configdir>/docs on
	// boot so agents can read them directly from disk.
	docsFS fs.FS

	// Retention knobs (#7), set via SetRetention.
	retention config.RetentionConfig

	// Queue scheduler (#64): named concurrency domains. Built in New
	// with injected callbacks; definitions arrive via SetQueues.
	queues *queueScheduler

	// Pipe engine (#65): live job-to-job wiring over mux -> merger.
	pipes *pipeEngine

	// Remote frontend (#66): optional TCP+TLS serving. Nil = off.
	remoteListen string
	// Live upgrade (#67): tableflip upgrader. Nil = normal mode.
	upgrader *tableflip.Upgrader

	listener   net.Listener
	wg         sync.WaitGroup
	shutdownCh chan struct{}
}

// New constructs a Daemon. The state directory is derived from the
// socket path's parent — that's where registry.json and per-job log
// directories live. The services directory sits next to the state dir
// (~/.godo/services) and holds declarative TOML service files.
func New(socketPath string) *Daemon {
	stateDir := filepath.Dir(socketPath)
	serviceDir := filepath.Join(filepath.Dir(stateDir), "services")
	d := &Daemon{
		socketPath: socketPath,
		stateDir:   stateDir,
		serviceDir: serviceDir,
		registry:   NewRegistry(),
		svc:        newServices(),
		shutdownCh: make(chan struct{}, 1),
	}
	d.runner = NewRunner(d.registry, d.Save)
	// Rotation knobs arrive with the rest of the CLI config via
	// ConfigureFromCli (cmd layer) — keep zero until then (#60).
	d.runner.SetOnExit(d.onJobExit)
	d.runner.SetOnStart(func(hash string) {
		// Pipe lazy re-arm (#65): this (re)connects persisted edges whose
		// peer is already running — covers restarts, service autostart
		// ordering, and boot.
		d.pipes.ArmEdgesFor(hash)
	})
	d.cron = newCronner(d.spawnCronJob)
	d.SetBackoffPolicy(BackoffPolicy{}) // install defaults

	// Log rotation defaults to off (legacy single-file behavior, #60);
	// the cmd layer installs the parsed [log] config before Listen.
	d.SetLogRotation(config.ResolvedLogConfig{})

	// Pipe engine (#65).
	d.pipes = newPipeEngine(
		d.runner.Multiplexer,
		d.runner.InputMerger,
		func(hash string) []string {
			j, err := d.registry.GetCopy(hash)
			if err != nil {
				return nil
			}
			return j.PipedTo
		},
		func(hash string) bool {
			j, err := d.registry.GetCopy(hash)
			return err == nil && (j.State == job.Running || j.State == job.Paused)
		},
	)

	// Queue scheduler (#64). Definitions default to none (no [queues]
	// config = no queueing anywhere; jobs without --queue are untouched).
	d.queues = newQueueScheduler(
		func(j *job.Job) error { return d.runner.Start(j) },
		func() bool { return d.runner.IsShuttingDown() },
		func(hash string) (job.Job, bool) {
			j, err := d.registry.GetCopy(hash)
			return j, err == nil
		},
		func(hash string, seq int64) {
			_ = d.registry.Update(hash, func(j *job.Job) {
				j.State = job.Queued
				j.QueueSeq = seq
				j.QueuedAt = time.Now()
			})
		},
		func(hash string, err error) {
			// Admission failure (exec error, bad working dir): record
			// Failed like an immediate-start failure would, so the job
			// doesn't sit in a phantom state.
			_ = d.registry.Update(hash, func(j *job.Job) {
				j.State = job.Failed
				j.ExitCode = -1
				j.ExitedAt = time.Now()
			})
			if snap, gerr := d.registry.GetCopy(hash); gerr == nil {
				d.fireExitHooks(&snap, -1, job.Failed, true)
			}
		},
	)
	d.metrics = newMetricsStore()
	return d
}

// Save snapshots the registry to disk. Exposed as a method so handlers
// can persist after Remove etc. without taking another route.
func (d *Daemon) Save() error {
	return SaveRegistry(d.stateDir, d.registry)
}

// Run starts the daemon. It blocks until ctx is cancelled or SIGTERM/SIGINT
// is received. The Unix socket file is removed on exit.
// SyncDocs materializes the embedded docs tree under destDir: creates
// missing files, overwrites changed ones, leaves the rest alone (#71).
func SyncDocs(fsys fs.FS, destDir string) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		dest := filepath.Join(destDir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		body, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		if existing, rerr := os.ReadFile(dest); rerr == nil && bytes.Equal(existing, body) {
			return nil
		}
		return os.WriteFile(dest, body, 0o644)
	})
}

func (d *Daemon) Run(ctx context.Context) error {
	d.startedAt = time.Now()
	// Materialize runtime docs for agents (#71): <configdir>/docs.
	if d.docsFS != nil {
		docsDir := filepath.Join(filepath.Dir(d.stateDir), "docs")
		if err := SyncDocs(d.docsFS, docsDir); err != nil {
			slog.Warn("docs materialize failed", "err", err)
		}
	}
	if err := LoadRegistry(d.stateDir, d.registry); err != nil {
		slog.Warn("load registry on boot", "err", err)
	}
	// Housekeeping before anything spawns (#7): orphan log dirs from a
	// lost registry go first (always safe), then configured retention.
	if n := d.sweepOrphanDirs(false); n > 0 {
		slog.Info("boot: removed orphaned log dirs", "count", n)
	}
	d.sweepRetention(false)
	d.applyServicesOnBoot()
	d.cron.Start()

	// Live upgrade (#67): in tableflip mode (upgrade child OR the
	// process that will trigger upgrades), the unix listener comes from
	// tableflip — inherited across the handoff so the socket never
	// drops. Adoption must precede reconcile... it already ran, so
	// adopted jobs are EXCLUDED from the orphan reap below via the
	// runner's live-proc map (reap checks procs).

	// Job metrics sampling (#17): one batched OS query per 2s tick.
	metricsStop := make(chan struct{})
	go d.startMetricsLoop(metricsStop)

	// Service dependency reconciler (#16).
	depStop := make(chan struct{})
	go d.startDependencyLoop(depStop)

	// Remove stale socket from a prior crashed daemon. If a live daemon owns
	// it, the Listen call below will fail and we exit cleanly.
	// (Tableflip mode: the listener is inherited, never re-bound.)
	if d.upgrader == nil {
		_ = os.Remove(d.socketPath)
	}

	var l net.Listener
	if d.upgrader != nil {
		var lerr error
		l, lerr = d.upgrader.Listen("unix", d.socketPath)
		if lerr != nil {
			return fmt.Errorf("tableflip listen %s: %w", d.socketPath, lerr)
		}
		// Adopt inherited PTY masters (children of the previous daemon).
		// Must happen BEFORE Ready (Ready closes unused inherited fds).
		adopted := d.adoptInherited(d.upgrader)
		if len(adopted) > 0 {
			slog.Info("live upgrade: adopted jobs", "count", len(adopted))
		}
		if rerr := d.upgrader.Ready(); rerr != nil {
			return fmt.Errorf("tableflip ready: %w", rerr)
		}
		// A live-upgrade trigger: RPC (daemon upgrade --live) or SIGUSR2.
		go func() {
			sigCh2 := make(chan os.Signal, 1)
			signal.Notify(sigCh2, syscall.SIGUSR2)
			defer signal.Stop(sigCh2)
			select {
			case <-sigCh2:
			case <-ctx.Done():
				return
			}
			if uerr := d.triggerLiveUpgrade(); uerr != nil {
				slog.Error("live upgrade failed", "err", uerr)
			}
		}()
	} else {
		var err error
		l, err = net.Listen("unix", d.socketPath)
		if err != nil {
			return fmt.Errorf("listen %s: %w", d.socketPath, err)
		}
	}
	d.listener = l
	slog.Info("daemon listening", "socket", d.socketPath, "pid", os.Getpid())

	// Remote frontend (#66): additive TLS serving on top of the unix
	// socket. Identity (cert + secret) persists in the state dir; a
	// serve failure logs but does NOT kill the daemon (unix socket is
	// the primary surface).
	if d.remoteListen != "" {
		cert, secret, rerr := ensureRemoteIdentity(d.stateDir)
		if rerr != nil {
			slog.Error("remote disabled: identity setup failed", "err", rerr)
		} else {
			rl, lerr := net.Listen("tcp", d.remoteListen)
			if lerr != nil {
				slog.Error("remote disabled: listen failed", "addr", d.remoteListen, "err", lerr)
			} else {
				slog.Info("remote listening", "addr", d.remoteListen)
				go func() {
					<-ctx.Done()
					_ = rl.Close() // unblocks Accept (goleak: no dangling serve)
				}()
				go d.serveRemote(ctx, rl, cert, secret)
			}
		}
	}
	// Boot reconcile AFTER adoption (#67): the reap skips jobs this
	// runner actually owns (LivePIDs), so adopted live-upgrade children
	// are never marked Failed. In normal boots the runner is empty and
	// the reap behaves exactly as before.
	d.reconcileBootedJobs()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	shutdownReason := make(chan string, 1)
	go func() {
		if d.upgrader != nil {
			select {
			case <-d.upgrader.Exit():
				// New daemon is Ready: exit WITHOUT stopping children
				// (they belong to the new daemon now). Invariant #67.
				shutdownReason <- "live-upgrade"
			case sig := <-sigCh:
				shutdownReason <- "signal:" + sig.String()
			case <-ctx.Done():
				shutdownReason <- "context"
			case <-d.shutdownCh:
				shutdownReason <- "rpc"
			}
		} else {
			select {
			case sig := <-sigCh:
				shutdownReason <- "signal:" + sig.String()
			case <-ctx.Done():
				shutdownReason <- "context"
			case <-d.shutdownCh:
				shutdownReason <- "rpc"
			}
		}
		_ = l.Close()
	}()

	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				break
			}
			slog.Error("accept failed", "err", err)
			continue
		}
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			d.handleConn(conn)
		}()
	}

	d.wg.Wait()
	// Stop cron BEFORE StopAll so a tick can't spawn a new child after
	// we've signalled the running ones.
	d.cron.Stop()
	// Drop pending backoff timers BEFORE StopAll so no delayed respawn can
	// fire during or after child teardown (#3).
	close(metricsStop)
	close(depStop)
	reason := <-shutdownReason
	liveHandoff := reason == "live-upgrade"
	if liveHandoff {
		// Live upgrade (#67): children are the new daemon's problem.
		// Keep adopted watchers alive until THIS process exits; do not
		// CancelAllRestarts/StopAll (that would kill the jobs we just
		// handed off). The registry already has final running-state.
		d.cron.Stop()
		_ = os.Remove(d.socketPath)
		slog.Info("daemon handed off (live upgrade); jobs keep running")
		return nil
	}
	d.runner.CancelAllRestarts()
	// Halt every supervised child and wait for their watchers to finish
	// so no goroutine writes to the registry after we save it below.
	d.runner.StopAll()
	d.runner.Wait()
	_ = os.Remove(d.socketPath)
	if err := SaveRegistry(d.stateDir, d.registry); err != nil {
		slog.Warn("save registry on shutdown", "err", err)
	}
	slog.Info("daemon stopped", "reason", reason)
	return nil
}

func (d *Daemon) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	var req proto.Request
	if err := proto.ReadFrame(conn, &req); err != nil {
		slog.Error("read request frame", "err", err)
		return
	}
	if isStreamOp(req.Op) {
		d.dispatchStream(req, conn)
		return
	}
	resp := d.dispatch(req)
	if err := proto.WriteFrame(conn, resp); err != nil {
		slog.Error("write response frame", "err", err)
	}
}

// isStreamOp reports whether op uses the streaming wire protocol (ack
// Response followed by N DataFrames) rather than single Request/Response.
func isStreamOp(op proto.Op) bool {
	return op == proto.OpLogsStream || op == proto.OpLogsFollow || op == proto.OpAttach
}

func (d *Daemon) dispatchStream(req proto.Request, conn net.Conn) {
	switch req.Op {
	case proto.OpLogsStream:
		d.handleLogsStream(req, conn)
	case proto.OpLogsFollow:
		d.handleLogsFollow(req, conn)
	case proto.OpAttach:
		d.handleAttach(req, conn)
	default:
		_ = proto.WriteFrame(conn, proto.Response{
			OK:    false,
			Error: fmt.Sprintf("unknown stream op: %s", req.Op),
		})
	}
}

// ok wraps a body value as a successful Response. Marshal failure on a
// daemon-controlled type is treated as a programming error.
func ok(body any) proto.Response {
	raw, err := json.Marshal(body)
	if err != nil {
		return proto.Response{OK: false, Error: "internal: " + err.Error()}
	}
	return proto.Response{OK: true, Body: raw}
}
