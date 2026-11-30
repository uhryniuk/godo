package daemon

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"gopkg.in/natefinch/lumberjack.v2"
)

// outputLogName is the basename of the per-job combined log file. Single
// file because PTY merges stdout and stderr at the kernel level.
const outputLogName = "output.log"

// runningProc bundles all live state for one supervised process.
type runningProc struct {
	cmd       *exec.Cmd    // nil for adopted jobs (live upgrade, #67)
	proc      *os.Process  // adopted: pid handle for signaling
	ptmx      *os.File     // PTY master; child's stdio is bound to the slave
	mux       *Multiplexer // fanout for PTY-master reads
	merger    *InputMerger // fan-in to PTY master from N input sources
	logSink   io.Writer    // per-job output history (file or lumberjack, #60)
	logCloser io.Closer    // closes logSink on job teardown

	readerDone chan struct{} // closed when the PTY reader goroutine exits
	done       chan struct{} // closed at the end of watch(), after registry update — restart waits on this
}

// Runner spawns and supervises child processes. One Runner per daemon.
type Runner struct {
	registry *Registry
	saveFn   func() error // called after every state transition
	onExit   func(hash string, exitCode int, state job.State)
	onStart  func(hash string) // fired after a successful spawn (#65 pipe re-arm)

	mu              sync.Mutex
	procs           map[string]*runningProc
	stoppedManually map[string]bool                  // user requested Stop; cleared on next Start
	restartTimers   map[string]*time.Timer           // pending backoff restarts (#3)
	attachClients   map[string]map[net.Conn]struct{} // live attach conns per hash (#20)
	shuttingDown    bool                             // set by CancelAllRestarts; blocks new Starts (#14/#3 races)
	// shutdownPublished is the atomic mirror of shuttingDown: Wait loads
	// it for the happens-before edge with every watchers.Add (all of which
	// complete before the Store, via mu).
	shutdownPublished atomic.Bool
	watchers          sync.WaitGroup

	// Log rotation knobs (#60), set via SetLogRotation. Zero value =
	// rotation off (legacy single output.log).
	logRotation config.ResolvedLogConfig
}

// ErrShuttingDown is returned by Start once CancelAllRestarts has run —
// a timer callback that fired mid-shutdown must not spawn a child after
// StopAll (orphan risk) nor touch watchers concurrently with Wait.
var ErrShuttingDown = errors.New("daemon is shutting down")

// NewRunner constructs a Runner. saveFn is invoked after every job state
// transition; pass a no-op if you don't need persistence.
func NewRunner(reg *Registry, saveFn func() error) *Runner {
	return &Runner{
		registry:        reg,
		saveFn:          saveFn,
		procs:           make(map[string]*runningProc),
		stoppedManually: make(map[string]bool),
		restartTimers:   make(map[string]*time.Timer),
		attachClients:   make(map[string]map[net.Conn]struct{}),
	}
}

// ScheduleRestart arms (or replaces) the pending backoff restart for hash.
// The timer fires fn on its own goroutine via time.AfterFunc semantics.
// Cancelled by Stop, CancelRestart, or CancelAllRestarts — a user stop or
// daemon shutdown always wins over a pending respawn (#3).
func (r *Runner) ScheduleRestart(hash string, delay time.Duration, fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shuttingDown {
		return
	}
	if old, ok := r.restartTimers[hash]; ok {
		old.Stop()
	}
	r.restartTimers[hash] = time.AfterFunc(delay, fn)
}

// CancelRestart drops any pending backoff restart for hash. No-op if none.
func (r *Runner) CancelRestart(hash string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.restartTimers[hash]; ok {
		t.Stop()
		delete(r.restartTimers, hash)
	}
}

// CancelAllRestarts drops every pending restart timer AND marks the
// runner as shutting down: timer callbacks that already fired and are
// still executing their Start get rejected by ErrShuttingDown, so no
// child can spawn after StopAll and no watcher can race daemon.Run's
// final Wait (#3, #14, and the race caught on macos runners).
func (r *Runner) CancelAllRestarts() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shuttingDown = true
	r.shutdownPublished.Store(true)
	for h, t := range r.restartTimers {
		t.Stop()
		delete(r.restartTimers, h)
	}
}

// WasStopped reports whether Stop was called for hash since the last
// Start. The reaper consults this so a restart-policy spawn cannot beat
// a user-issued Stop into the procs map.
// SetLogRotation installs the [log] rotation knobs (#60). Zero value =
// off. Must be called before the first Start.
func (r *Runner) SetLogRotation(rc config.ResolvedLogConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logRotation = rc
}

// IsShuttingDown reports whether CancelAllRestarts has run — the queue
// scheduler gates admission on it (#64) so a draining line never spawns
// children into a dying daemon.
func (r *Runner) IsShuttingDown() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.shuttingDown
}

// SetOnStart installs the post-spawn callback (fired once per
// successful Start, after registration). Used for pipe re-arm (#65).
func (r *Runner) SetOnStart(fn func(hash string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onStart = fn
}

// AdoptedCandidates lists procs eligible for live-upgrade handoff
// (#67): everything running.
func (r *Runner) AdoptedCandidates() map[string]*runningProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]*runningProc, len(r.procs))
	for h, rp := range r.procs {
		out[h] = rp
	}
	return out
}

func (r *Runner) WasStopped(hash string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stoppedManually[hash]
}

// Multiplexer returns the live mux for hash, or nil if the job is not
// running. Used by the Logs streaming handler to subscribe.
func (r *Runner) Multiplexer(hash string) *Multiplexer {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rp, ok := r.procs[hash]; ok {
		return rp.mux
	}
	return nil
}

// InputMerger returns the live input merger for hash, or nil if the job
// is not running. Used by the Attach handler to register an input source.
func (r *Runner) InputMerger(hash string) *InputMerger {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rp, ok := r.procs[hash]; ok {
		return rp.merger
	}
	return nil
}

// Resize updates the window size of hash's PTY. Returns ErrNotFound if
// the job is not running. Holds the procs lock so the watcher can't
// close ptmx underneath us.
func (r *Runner) Resize(hash string, cols, rows uint16) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rp, ok := r.procs[hash]
	if !ok {
		return ErrNotFound
	}
	return pty.Setsize(rp.ptmx, &pty.Winsize{Cols: cols, Rows: rows})
}

// Start spawns j's process under a PTY. Returns once exec succeeds (PID
// known) or with an error if exec failed. The PTY reader, log writer,
// and exit watcher all run as goroutines tracked on the Runner.
//
// j must already be registered in r.registry before calling Start.
//
// Start clears any prior stoppedManually flag for j.Hash so explicit
// restarts (or new auto-restarts after a fresh user Run) can proceed.
func (r *Runner) Start(j *job.Job) error {
	r.mu.Lock()
	shutting := r.shuttingDown
	r.mu.Unlock()
	if shutting {
		return ErrShuttingDown
	}
	if !j.State.CanTransition(job.Running) {
		return fmt.Errorf("cannot start job in state %s", j.State)
	}

	r.mu.Lock()
	delete(r.stoppedManually, j.Hash)
	r.mu.Unlock()

	if err := os.MkdirAll(j.LogDir, 0o700); err != nil {
		return fmt.Errorf("create log dir: %w", err)
	}
	var logSink io.Writer
	var logCloser io.Closer
	if r.logRotation.RotationEnabled() {
		// Rotated segments (#60): lumberjack owns output.log; rotated
		// output-<ts>.log(.gz) siblings are immutable and read back by
		// the segment helpers (logsegments.go).
		lj := &lumberjack.Logger{
			Filename:   filepath.Join(j.LogDir, outputLogName),
			MaxSize:    r.logRotation.MaxMB,
			MaxBackups: r.logRotation.MaxFiles,
			Compress:   r.logRotation.Compress,
		}
		logSink, logCloser = lj, lj
	} else {
		f, ferr := os.OpenFile(filepath.Join(j.LogDir, outputLogName),
			os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if ferr != nil {
			return fmt.Errorf("open output log: %w", ferr)
		}
		logSink, logCloser = f, f
	}

	cmd := exec.Command(j.Command, j.Args...)
	cmd.Dir = j.WorkingDir
	cmd.Env = mergedEnv(j)
	// pty.Start sets SysProcAttr to {Setsid: true, Setctty: true, Ctty: 0}
	// so we don't need to configure them here.

	ptmx, err := pty.Start(cmd)
	if err != nil {
		_ = logCloser.Close()
		return fmt.Errorf("pty.Start: %w", err)
	}

	pid := cmd.Process.Pid
	now := time.Now()
	hash := j.Hash
	nice := j.Nice

	if err := r.registry.Update(hash, func(j *job.Job) {
		j.PID = pid
		j.StartedAt = now
		j.State = job.Running
		j.ExitedAt = time.Time{}
		j.ExitCode = 0
	}); err != nil {
		_ = logCloser.Close()
		return fmt.Errorf("update registry: %w", err)
	}

	if nice != 0 {
		if err := syscall.Setpriority(syscall.PRIO_PROCESS, pid, nice); err != nil {
			slog.Warn("setpriority failed", "pid", pid, "nice", nice, "err", err)
		}
	}

	if j.IOnice != "" {
		// Linux ioprio_set (#63); no-op outside Linux. Never fatal —
		// same posture as setpriority above. Children inherit the
		// leader's ioprio, so the whole tree is covered.
		if err := applyIOnice(pid, j.IOnice); err != nil {
			slog.Warn("ionice failed", "pid", pid, "ionice", j.IOnice, "err", err)
		}
	}

	mux := NewMultiplexer(64)
	// output.log is the mux's SYNCHRONOUS durable sink (#2, revised by
	// the handoff fix): Write returning means the bytes are in the file —
	// which makes the replay/follow handoff exact. Live viewers subscribe
	// with drop policy.
	mux.SetDurableSink(logSink)
	merger := NewInputMerger(ptmx)

	rp := &runningProc{
		cmd:        cmd,
		ptmx:       ptmx,
		mux:        mux,
		merger:     merger,
		logSink:    logSink,
		logCloser:  logCloser,
		readerDone: make(chan struct{}),
		done:       make(chan struct{}),
	}
	// Registration is the point of no return for shutdown coordination:
	// watchers.Add happens under mu, gated on the shuttingDown flag, so
	// after CancelAllRestarts no new watcher can be added — daemon.Run's
	// final Wait cannot race a in-flight timer-callback Start, and a start
	// that lost the race rolls back (kills the just-spawned child, no
	// orphans). Without this, a fired scheduled-start/backoff callback
	// spawning concurrently with shutdown raced watchers.Add vs Wait
	// (caught by -race on macOS runners, #14/#3).
	r.mu.Lock()
	if r.shuttingDown {
		r.mu.Unlock()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = ptmx.Close()
		_ = logCloser.Close()
		return ErrShuttingDown
	}
	r.procs[hash] = rp
	if r.onStart != nil {
		// Fire after registration (proc visible). Called synchronously —
		// cheap callbacks only (pipe re-arm arms or skips, never blocks).
		go r.onStart(hash)
	}
	r.watchers.Add(1)
	r.mu.Unlock()

	// PTY reader: drain ptmx into mux until EOF (child exit closes slave).
	go func() {
		defer close(rp.readerDone)
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				_, _ = mux.Write(buf[:n])
			}
			if err != nil {
				// EOF on child exit; EIO on Linux when slave closes.
				return
			}
		}
	}()

	if err := r.save(); err != nil {
		slog.Warn("save after start", "err", err)
	}

	go func() {
		defer r.watchers.Done()
		r.watch(hash, rp)
	}()

	return nil
}

func (r *Runner) watch(hash string, rp *runningProc) {
	err := rp.cmd.Wait()

	// Prefer letting the PTY reader exit naturally so we don't truncate
	// any final buffered output. On some kernels the master read can
	// block past child exit; force-close as a backstop after a brief
	// grace period. We do not call ptmx.Close() yet — handleAttach
	// might still hold rp via the procs map and call Resize on ptmx.
	// Close after deleting from procs (under the same lock).
	select {
	case <-rp.readerDone:
	case <-time.After(100 * time.Millisecond):
		// PTY reader is wedged; force the read to return. Close holds
		// no rp-related locks so this is safe.
		_ = rp.ptmx.Close()
		<-rp.readerDone
	}

	// Tear down fanout: the durable sink already holds every mux'd byte
	// (synchronous writes — the handoff fix), so closing the mux + file
	// here loses nothing. Any logs-follow subscribers see channel close.
	rp.mux.Close()
	_ = rp.logCloser.Close()

	// Tear down input side: any attached client's source goroutine
	// stops; CloseAll waits for buffered input to flush before returning.
	rp.merger.CloseAll()

	// Record the terminal registry state BEFORE pulling rp out of procs
	// (#6). WaitExit's contract — "not in the procs map ⇒ fully exited and
	// terminal state recorded" — only holds if the update happens first.
	// The old order (delete → update) opened a window where handleRestart
	// could reset the job to Pending and Start a new process while this
	// watcher was still mid-teardown; this update then clobbered the new
	// run's state and onExit could double-spawn under on-failure/always.
	exitCode := 0
	if rp.cmd.ProcessState != nil {
		exitCode = rp.cmd.ProcessState.ExitCode()
	}
	now := time.Now()

	var name, shortID string
	var finalState job.State
	_ = r.registry.Update(hash, func(j *job.Job) {
		j.ExitCode = exitCode
		j.ExitedAt = now
		switch {
		case j.State == job.Cancelled:
			// keep — Stop set this before signalling
		case exitCode == 0:
			j.State = job.Completed
		default:
			j.State = job.Failed
		}
		name = j.Name
		shortID = j.ShortID()
		finalState = j.State
	})

	// Pull rp out of procs AFTER the terminal update, then close ptmx.
	// Resize remains safe: it requires the proc to still be in the map, so
	// once rp is gone Resize returns ErrNotFound and never touches ptmx.
	r.mu.Lock()
	delete(r.procs, hash)
	delete(r.attachClients, hash) // attach streams die with the job
	r.mu.Unlock()
	_ = rp.ptmx.Close()

	if err != nil && !isExpectedExitErr(err) {
		slog.Info("job exited", "id", shortID, "name", name, "code", exitCode, "err", err)
	} else {
		slog.Info("job exited", "id", shortID, "name", name, "code", exitCode)
	}

	if err := r.save(); err != nil {
		slog.Warn("save after exit", "err", err)
	}

	if r.onExit != nil {
		r.onExit(hash, exitCode, finalState)
	}

	// Closed last so any waiter (notably handleRestart's WaitExit) sees the
	// terminal registry state once it unblocks.
	close(rp.done)
}

// isExpectedExitErr returns true for errors that are normal in our
// shutdown paths and not worth logging as a fault.
func isExpectedExitErr(err error) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return true
	}
	return errors.Is(err, io.EOF)
}

// WaitExit returns a channel that closes when hash's running proc has
// fully exited and its watcher has recorded the terminal state, plus
// true if there's currently a running proc to wait on. Returns
// (nil, false) if the proc isn't in the procs map.
//
// Invariant (guaranteed by watch's teardown order, #6): "not in the map"
// means the terminal registry state is already recorded and onExit has
// fired — callers (handleRestart) may safely reset + start a new process.
func (r *Runner) WaitExit(hash string) (<-chan struct{}, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rp, ok := r.procs[hash]
	if !ok {
		return nil, false
	}
	return rp.done, true
}

// Kill sends SIGKILL to the running proc's process group. No-op if not
// running. Used as escalation when SIGTERM didn't land in time.
// Doesn't touch registry state — Stop already set it to Cancelled.
func (r *Runner) Kill(hash string) error {
	r.mu.Lock()
	rp, ok := r.procs[hash]
	r.mu.Unlock()
	if !ok {
		return nil
	}
	if err := syscall.Kill(-rp.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		return fmt.Errorf("sigkill pgid %d: %w", rp.cmd.Process.Pid, err)
	}
	return nil
}

// Stop signals the running process for hash with SIGTERM. Sets job state
// to Cancelled BEFORE signalling so the watcher does not clobber it with
// Completed/Failed when the process exits.
//
// If the job is Pending (registered but not yet started) it transitions
// straight to Cancelled. If it has already exited, Stop is a no-op.
//
// Stop returns once the signal is delivered; it does not wait for the
// child to actually exit. Callers that need that guarantee (e.g. restart)
// should pair Stop with WaitExit and escalate to Kill on timeout.
//
// Paused jobs get an unconditional SIGCONT before SIGTERM — a SIGSTOP'd
// process queues SIGTERM until it's continued, so without this Stop
// would silently hang on every paused child.
func (r *Runner) Stop(hash string) error {
	r.mu.Lock()
	r.stoppedManually[hash] = true
	rp, isRunning := r.procs[hash]
	if t, ok := r.restartTimers[hash]; ok {
		t.Stop()
		delete(r.restartTimers, hash)
	}
	r.mu.Unlock()

	if !isRunning {
		return r.registry.Update(hash, func(j *job.Job) {
			if j.State == job.Pending {
				j.State = job.Cancelled
			}
		})
	}

	if err := r.registry.Update(hash, func(j *job.Job) {
		if j.State == job.Running || j.State == job.Paused {
			j.State = job.Cancelled
		}
	}); err != nil {
		return err
	}

	// SIGCONT first so SIGTERM lands on a paused child (a SIGSTOP'd
	// process queues other signals until continued). Harmless on a
	// non-paused child.
	_ = syscall.Kill(-rp.cmd.Process.Pid, syscall.SIGCONT)
	if err := syscall.Kill(-rp.cmd.Process.Pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("sigterm pgid %d: %w", rp.cmd.Process.Pid, err)
	}
	return nil
}

// Pause sends SIGSTOP to the running proc's process group and flips its
// registry state to Paused. Idempotent on already-paused jobs.
// Returns ErrNotFound if the job isn't currently running, or an error
// if the state transition isn't legal.
func (r *Runner) Pause(hash string) error {
	r.mu.Lock()
	rp, ok := r.procs[hash]
	r.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	snap, err := r.registry.GetCopy(hash)
	if err != nil {
		return err
	}
	if snap.State == job.Paused {
		return nil
	}
	if snap.State != job.Running {
		return fmt.Errorf("cannot pause job in state %s", snap.State)
	}
	if err := syscall.Kill(-rp.cmd.Process.Pid, syscall.SIGSTOP); err != nil {
		return fmt.Errorf("sigstop pgid %d: %w", rp.cmd.Process.Pid, err)
	}
	return r.registry.Update(hash, func(j *job.Job) {
		j.State = job.Paused
	})
}

// Resume sends SIGCONT to a paused proc's process group and flips its
// registry state back to Running. Idempotent on already-running jobs.
func (r *Runner) Resume(hash string) error {
	r.mu.Lock()
	rp, ok := r.procs[hash]
	r.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	snap, err := r.registry.GetCopy(hash)
	if err != nil {
		return err
	}
	if snap.State == job.Running {
		return nil
	}
	if snap.State != job.Paused {
		return fmt.Errorf("cannot resume job in state %s", snap.State)
	}
	if err := syscall.Kill(-rp.cmd.Process.Pid, syscall.SIGCONT); err != nil {
		return fmt.Errorf("sigcont pgid %d: %w", rp.cmd.Process.Pid, err)
	}
	return r.registry.Update(hash, func(j *job.Job) {
		j.State = job.Running
	})
}

// SetOnExit installs a callback that fires after the watch goroutine has
// recorded a child's terminal state. The daemon uses this to apply the
// restart policy without baking policy decisions into the runner.
func (r *Runner) SetOnExit(fn func(hash string, exitCode int, state job.State)) {
	r.onExit = fn
}

// Wait blocks until every in-flight watch goroutine has exited. The mu
// acquire establishes a happens-before edge with any watchers.Add (made
// under mu in Start), which the race detector requires since Wait
// itself runs lock-free.
func (r *Runner) Wait() {
	// The atomic load pairs with CancelAllRestarts' Store (made under mu,
	// after which no watchers.Add can occur — registration checks the
	// flag in the same section), giving Wait the happens-before edge the
	// race detector needs against any in-flight Start's Add.
	r.shutdownPublished.Load()
	r.watchers.Wait()
}

// RegisterAttachClient tracks conn as a live attach client of hash (#20).
func (r *Runner) RegisterAttachClient(hash string, conn net.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attachClients[hash] == nil {
		r.attachClients[hash] = make(map[net.Conn]struct{})
	}
	r.attachClients[hash][conn] = struct{}{}
}

// UnregisterAttachClient removes conn from hash's attach set. Idempotent.
func (r *Runner) UnregisterAttachClient(hash string, conn net.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := r.attachClients[hash]; ok {
		delete(m, conn)
		if len(m) == 0 {
			delete(r.attachClients, hash)
		}
	}
}

// StealAttachClients removes and returns every live attach conn for hash.
// The caller closes them (EOF frame first) to hand the session over (#20).
func (r *Runner) StealAttachClients(hash string) []net.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.attachClients[hash]
	if !ok {
		return nil
	}
	out := make([]net.Conn, 0, len(m))
	for conn := range m {
		out = append(out, conn)
	}
	delete(r.attachClients, hash)
	return out
}

// LivePIDs returns pid -> hash for every running job (metrics sampler
// input, #17).
func (r *Runner) LivePIDs() map[int]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int]string, len(r.procs))
	for hash, rp := range r.procs {
		if rp.cmd.Process != nil {
			out[rp.cmd.Process.Pid] = hash
		}
	}
	return out
}

// AttachCounts returns live attach-client counts per running job (#20).
func (r *Runner) AttachCounts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]int, len(r.attachClients))
	for hash, m := range r.attachClients {
		if n := len(m); n > 0 {
			out[hash] = n
		}
	}
	return out
}

// DroppedTotals returns viewer-drop byte counts per running job (hash →
// bytes). Jobs without a live mux are absent (#2).
func (r *Runner) DroppedTotals() map[string]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]uint64, len(r.procs))
	for hash, rp := range r.procs {
		if d := rp.mux.DroppedTotal(); d > 0 {
			out[hash] = d
		}
	}
	return out
}

// StopAll signals every currently-running or paused job. Used by daemon
// shutdown. Paused jobs must be stopped too — their watchers otherwise keep
// the daemon from exiting (and a SIGSTOP'd child would survive shutdown as
// an orphan; see #4/#12). Stop sends SIGCONT before SIGTERM, so frozen
// children thaw and receive the signal.
func (r *Runner) StopAll() {
	for _, j := range r.registry.Snapshot() {
		if j.State == job.Running || j.State == job.Paused {
			_ = r.Stop(j.Hash)
		}
	}
}

// mergedEnv builds the child's environment. Snapshot semantics (#8): when
// the job records an EnvSnapshot (launching-shell copy for ad-hoc jobs,
// daemon env for services), that REPLACES the daemon environ as the base,
// with j.Env layered on top. Jobs without a snapshot keep the legacy
// behavior (daemon env + overlay).
func mergedEnv(j *job.Job) []string {
	var out []string
	if j.EnvSnapshot != nil {
		for k, v := range j.EnvSnapshot {
			out = append(out, k+"="+v)
		}
	} else {
		out = os.Environ()
	}
	for k, v := range j.Env {
		out = append(out, k+"="+v)
	}
	return out
}

func (r *Runner) save() error {
	if r.saveFn == nil {
		return nil
	}
	return r.saveFn()
}
