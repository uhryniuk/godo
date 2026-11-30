package daemon

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cloudflare/tableflip"
	"github.com/creack/pty"
	"github.com/uhryniuk/godo/internal/job"
)

// Live upgrade (#67 Phase 2): `daemon upgrade --live` hands the unix
// listener + every running job's PTY-master fd to a fresh daemon via
// tableflip (SCM_RIGHTS). Children hold the PTY SLAVE, so a moving
// master never disturbs them — proven by the darwin spike (3/3 passes,
// child pid identical across handoffs).
//
// Invariants:
//   - Jobs are the invariant: the old daemon exits WITHOUT stopping
//     children; the new daemon adopts them (same pid, I/O keeps flowing).
//   - Output written before the handoff is already on disk (the mux's
//     synchronous durable sink, #76) — the new daemon's replay is exact.
//   - Exit codes of adopted jobs are approximated (-1 = unknown): the
//     new process is not the child's parent, so wait status is lost.
//     Restart policies treat -1 as failure (conservative-correct).
//   - Any handoff error falls back: the OLD daemon keeps running and the
//     CLI reports failure with the stop-and-restart suggestion.
//
// Streams (attach/logs -f) die with the old process: clients reconnect
// (attach --steal makes that painless). Documented trade for v1.

// setUpgrader installs the tableflip upgrader (live-upgrade mode). Must
// be called before Run.
func (d *Daemon) SetUpgrader(u *tableflip.Upgrader) {
	d.upgrader = u
}

// Adopt binds a running child spawned by a PREVIOUS daemon to this
// runner: inherited PTY master + recorded pid. The child never notices.
func (r *Runner) Adopt(hash string, j *job.Job, pid int, master *os.File) error {
	if err := os.MkdirAll(j.LogDir, 0o700); err != nil {
		return fmt.Errorf("create log dir: %w", err)
	}
	logFile, err := os.OpenFile(filepath.Join(j.LogDir, outputLogName),
		os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open output log: %w", err)
	}

	mux := NewMultiplexer(64)
	mux.SetDurableSink(logFile)
	merger := NewInputMerger(master)

	proc, err := os.FindProcess(pid)
	if err != nil {
		_ = logFile.Close()
		return fmt.Errorf("find pid %d: %w", pid, err)
	}

	r.mu.Lock()
	if _, exists := r.procs[hash]; exists {
		r.mu.Unlock()
		_ = logFile.Close()
		_ = master.Close()
		return fmt.Errorf("job %s already running in this daemon", hash)
	}
	rp := &runningProc{
		cmd:        nil, // adopted: no exec.Cmd; signaling goes through proc
		ptmx:       master,
		mux:        mux,
		merger:     merger,
		logSink:    logFile,
		logCloser:  logFile,
		proc:       proc,
		readerDone: make(chan struct{}),
		done:       make(chan struct{}),
	}
	r.mu.Unlock()

	// PTY reader: identical to Start's (drains master into mux until the
	// slave closes = child exit).
	go func() {
		defer close(rp.readerDone)
		buf := make([]byte, 4096)
		for {
			n, rerr := master.Read(buf)
			if n > 0 {
				_, _ = mux.Write(buf[:n])
			}
			if rerr != nil {
				return
			}
		}
	}()

	r.mu.Lock()
	r.procs[hash] = rp
	r.mu.Unlock()

	if err := r.registry.Update(hash, func(jj *job.Job) {
		jj.PID = pid
		jj.State = job.Running
	}); err != nil {
		return fmt.Errorf("adopt: registry update: %w", err)
	}

	r.watchers.Add(1)
	go r.watchAdopted(hash, rp)

	if r.onStart != nil {
		go r.onStart(hash)
	}
	slog.Info("job adopted", "name", j.Name, "pid", pid)
	return nil
}

// watchAdopted mirrors watch()'s exit bookkeeping for adopted jobs:
// liveness polls (we are not the parent — no Wait), then the same
// teardown order (reader grace, fanout close, terminal update BEFORE
// proc deletion, save, onExit, done).
func (r *Runner) watchAdopted(hash string, rp *runningProc) {
	defer r.watchers.Done()
	for {
		// Signal 0: liveness probe. ESRCH = gone.
		if err := rp.proc.Signal(syscall.Signal(0)); err != nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}

	select {
	case <-rp.readerDone:
	case <-time.After(100 * time.Millisecond):
		_ = rp.ptmx.Close()
		<-rp.readerDone
	}

	rp.mux.Close()
	_ = rp.logCloser.Close()
	rp.merger.CloseAll()

	// Exit code unknowable post-adoption (-1): restart policies treat
	// it as failure; display shows "unknown".
	const exitCode = -1
	now := time.Now()

	var name, shortID string
	var finalState job.State
	_ = r.registry.Update(hash, func(j *job.Job) {
		j.ExitCode = exitCode
		j.ExitedAt = now
		if j.State != job.Cancelled {
			j.State = job.Failed
		}
		name = j.Name
		shortID = j.ShortID()
		finalState = j.State
	})

	r.mu.Lock()
	delete(r.procs, hash)
	delete(r.attachClients, hash)
	r.mu.Unlock()
	_ = rp.ptmx.Close()

	slog.Info("adopted job exited", "id", shortID, "name", name, "code", exitCode,
		"note", "exit code unknown across live upgrade")

	if err := r.save(); err != nil {
		slog.Warn("save after exit", "err", err)
	}
	if r.onExit != nil {
		r.onExit(hash, exitCode, finalState)
	}
	close(rp.done)
}

// handoffToNewDaemon registers every running job's PTY master + returns.
// Called by the OLD daemon right before Upgrade().
func (d *Daemon) handoffToNewDaemon(u *tableflip.Upgrader) error {
	for hash, rp := range d.runner.AdoptedCandidates() {
		if err := u.AddFile("pty:"+hash, rp.ptmx); err != nil {
			return fmt.Errorf("add fd for %s: %w", hash[:8], err)
		}
	}
	return nil
}

// adoptInherited binds every inherited PTY master to its job. Called by
// the NEW daemon after registry load, before Ready. Returns adopted hashes.
func (d *Daemon) adoptInherited(u *tableflip.Upgrader) []string {
	var adopted []string
	for _, snap := range d.registry.Snapshot() {
		if snap.State != job.Running || snap.PID <= 0 {
			continue
		}
		f, err := u.File("pty:" + snap.Hash)
		if err != nil || f == nil {
			continue // not handed off (shouldn't happen; leave for reap)
		}
		if err := d.runner.Adopt(snap.Hash, &snap, snap.PID, f); err != nil {
			slog.Warn("live upgrade: adopt failed", "name", snap.Name, "err", err)
			continue
		}
		adopted = append(adopted, snap.Hash)
	}
	return adopted
}

// ptyResize is re-exported for the adopted path (resize passthrough via
// the same master fd).
var _ = pty.Setsize

// triggerLiveUpgrade performs the handoff: register fds, exec the new
// daemon, return once it is Ready. Any error leaves THIS daemon running
// (fallback = caller suggests stop-and-restart).
func (d *Daemon) triggerLiveUpgrade() error {
	if d.upgrader == nil {
		return fmt.Errorf("live upgrade not enabled on this daemon")
	}
	if err := d.handoffToNewDaemon(d.upgrader); err != nil {
		return err
	}
	// Persist final state so the child adopts exact records.
	if err := d.Save(); err != nil {
		slog.Warn("save before handoff", "err", err)
	}
	if err := d.upgrader.Upgrade(); err != nil {
		// Fd registrations are harmless leftovers; this daemon continues
		// serving (fallback semantics, #67).
		return fmt.Errorf("upgrade: %w (old daemon still running; fall back to stop-and-restart)", err)
	}
	return nil
}
