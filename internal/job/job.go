// Package job defines the Job model and its state machine. A Job is the
// daemon's record of one supervised process: identity, command, lifecycle
// state, and policy. Jobs are persisted as JSON; do not put non-encodable
// fields here (file handles, channels, etc) — those live alongside in the
// daemon's in-memory RunningJob.
package job

import (
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/uhryniuk/godo/internal/config"
)

// State is the execution state of a Job.
type State string

const (
	Pending   State = "pending"
	Queued    State = "queued"
	Running   State = "running"
	Paused    State = "paused"
	Completed State = "completed"
	Failed    State = "failed"
	Cancelled State = "cancelled"
)

// CanTransition reports whether moving from s to next is a legal step in
// the lifecycle.
//
//	Pending                       -> Queued, Running, Cancelled
//	Queued                        -> Pending (queue admission pre-step), Cancelled
//	Running                       -> Paused, Completed, Failed, Cancelled
//	Paused                        -> Running, Cancelled
//	Completed, Failed, Cancelled  -> Pending  (restart, manual or by policy)
func (s State) CanTransition(next State) bool {
	switch s {
	case Pending:
		return next == Queued || next == Running || next == Cancelled
	case Queued:
		return next == Pending || next == Cancelled
	case Running:
		return next == Paused || next == Completed || next == Failed || next == Cancelled
	case Paused:
		return next == Running || next == Cancelled
	case Completed, Failed, Cancelled:
		return next == Pending
	}
	return false
}

// IsExited reports whether s is one of the post-execution states. The
// reaper consults this to decide whether the restart policy should fire.
// Cancelled counts as exited but is never auto-restarted (user intent).
// Paused is NOT exited — the process is alive, just frozen.
func (s State) IsExited() bool {
	return s == Completed || s == Failed || s == Cancelled
}

// RestartPolicy controls what the reaper does when a Running job exits.
type RestartPolicy string

const (
	RestartNo        RestartPolicy = "no"
	RestartOnFailure RestartPolicy = "on-failure"
	RestartAlways    RestartPolicy = "always"
)

// ShouldRestart returns true if a job that exited with the given exit code
// should be restarted under this policy.
func (p RestartPolicy) ShouldRestart(exitCode int) bool {
	switch p {
	case RestartAlways:
		return true
	case RestartOnFailure:
		return exitCode != 0
	default:
		return false
	}
}

// BaseBackoff returns the pre-jitter restart delay for fail streak n
// (1-based): 100ms, 500ms, 2.5s, 12.5s, capped at 30s. Callers add ±20%
// jitter (#3) so simultaneous crash loops don't synchronize.
func BaseBackoff(streak int) time.Duration {
	if streak < 1 {
		streak = 1
	}
	d := 100 * time.Millisecond
	for i := 1; i < streak; i++ {
		d *= 5
		if d >= 30*time.Second {
			return 30 * time.Second
		}
	}
	return d
}

// Job is the persisted record of one supervised process.
type Job struct {
	Hash    string   `json:"hash"`
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	PID     int      `json:"pid"`
	State   State    `json:"state"`

	// Named records whether the name was explicitly requested (--name,
	// service file, cron) rather than derived from the command line. Only
	// explicit names are unique; implicit names get a -N suffix on collision
	// so the same command can run twice (#5).
	Named bool `json:"named,omitempty"`

	StartedAt time.Time `json:"started_at,omitempty"`
	ExitedAt  time.Time `json:"exited_at,omitempty"`
	// RunAfter schedules the first start (pending -> running when the
	// time arrives, #14). Zero = start immediately.
	RunAfter time.Time `json:"run_after,omitempty"`
	// BlockedOn names the unmet service dependency while a dependent
	// waits in pending (#16). Cleared when the reconciler promotes it.
	BlockedOn    string `json:"blocked_on,omitempty"`
	ExitCode     int    `json:"exit_code"`
	RestartCount int    `json:"restart_count"`

	// Restart backoff bookkeeping (#3). FailStreak is the number of
	// consecutive fast failures; it resets after the job runs for
	// backoff_reset_secs (default 60) or on a manual restart/start.
	// RestartsExhausted marks a job that hit restart_max and will not be
	// auto-restarted until manually restarted.
	FailStreak        int  `json:"fail_streak,omitempty"`
	RestartsExhausted bool `json:"restarts_exhausted,omitempty"`

	WorkingDir string            `json:"working_dir,omitempty"`
	Env        map[string]string `json:"env,omitempty"`

	// EnvSnapshot is the environment recorded when the job was added (#8):
	// the launching shell's env for ad-hoc jobs, daemon env + spec overlay
	// for services. Restart reuses the recorded env (deterministic).
	EnvSnapshot map[string]string `json:"env_snapshot,omitempty"`

	Nice    int           `json:"nice,omitempty"`
	IOnice  string        `json:"ionice,omitempty"`
	Restart RestartPolicy `json:"restart,omitempty"`

	CronSchedule string `json:"cron_schedule,omitempty"`
	ServiceFile  string `json:"service_file,omitempty"`

	LogDir string `json:"log_dir"`

	// v2 hooks. Always empty in v1.
	PipedFrom []string `json:"piped_from,omitempty"`
	PipedTo   []string `json:"piped_to,omitempty"`

	// Queue membership (#64). Empty = no queue: the job starts
	// immediately as today (opt-in semantics — absent config is
	// byte-for-byte v1.7 behavior).
	Queue string `json:"queue,omitempty"`
	// Priority escapes FIFO within the queue: HIGHER runs first
	// (pueue convention). 0 = default. Only meaningful with Queue.
	Priority int `json:"priority,omitempty"`
	// QueueSeq is the scheduler's enqueue sequence — FIFO tiebreaker
	// for equal priorities. Assigned at submit, persisted so a daemon
	// restart restores the line in order.
	QueueSeq int64 `json:"queue_seq,omitempty"`
	// QueuedAt records when the job entered the waiting line.
	QueuedAt time.Time `json:"queued_at,omitempty"`
}

// New creates a Pending Job with a fresh hash and the conventional LogDir.
// Apply Option helpers to set anything else.
func New(command string, args []string, opts ...Option) *Job {
	hash := generateHash(command, args)
	j := &Job{
		Hash:    hash,
		Name:    strings.Join(append([]string{command}, args...), " "),
		Command: command,
		Args:    args,
		State:   Pending,
		Restart: RestartNo,
		LogDir:  filepath.Join(config.GetStateDir(), hash),
	}
	for _, opt := range opts {
		opt(j)
	}
	return j
}

// hashEntropy gives every process its own random prefix so hashes never
// collide with entries persisted by earlier daemon runs, and hashCounter
// guarantees intra-process uniqueness even when two identical commands
// are added within one clock tick (macOS clock granularity made
// same-nanosecond same-command adds overwrite each other — observed as a
// lost registry entry in TestRegistryConcurrentSafety).
var (
	hashEntropy = func() []byte {
		b := make([]byte, 8)
		if _, err := crand.Read(b); err != nil {
			// Fall back to nanotime+pid; collisions then require a same-tick
			// add across a daemon restart, which LoadRegistry would surface.
			return []byte(time.Now().Format("20060102150405.000000000"))
		}
		return b
	}()
	hashCounter atomic.Uint64
)

func generateHash(command string, args []string) string {
	data := fmt.Sprintf("%s:%s:%d:%d:%x",
		command, strings.Join(args, " "), time.Now().UnixNano(),
		hashCounter.Add(1), hashEntropy)
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

// ShortID returns the first 8 hex chars of the Hash for compact display.
func (j *Job) ShortID() string {
	if len(j.Hash) >= 8 {
		return j.Hash[:8]
	}
	return j.Hash
}

// Option configures a Job at construction time.
type Option func(*Job)

// WithName labels the job for targeting. Explicitly named jobs claim their
// name exclusively (uniqueness enforced by the registry).
func WithName(name string) Option {
	return func(j *Job) {
		j.Name = name
		j.Named = true
	}
}
func WithPID(pid int) Option           { return func(j *Job) { j.PID = pid } }
func WithState(s State) Option         { return func(j *Job) { j.State = s } }
func WithWorkingDir(dir string) Option { return func(j *Job) { j.WorkingDir = dir } }
func WithEnv(env map[string]string) Option {
	return func(j *Job) { j.Env = env }
}

func WithEnvSnapshot(env map[string]string) Option {
	return func(j *Job) { j.EnvSnapshot = env }
}
func WithNice(n int) Option              { return func(j *Job) { j.Nice = n } }
func WithIOnice(s string) Option         { return func(j *Job) { j.IOnice = s } }
func WithRestart(p RestartPolicy) Option { return func(j *Job) { j.Restart = p } }

// WithRunAfter schedules the job's first start (#14).
func WithRunAfter(t time.Time) Option    { return func(j *Job) { j.RunAfter = t } }
func WithQueue(q string) Option          { return func(j *Job) { j.Queue = q } }
func WithPriority(p int) Option          { return func(j *Job) { j.Priority = p } }
func WithCron(schedule string) Option    { return func(j *Job) { j.CronSchedule = schedule } }
func WithServiceFile(path string) Option { return func(j *Job) { j.ServiceFile = path } }
func WithLogDir(dir string) Option       { return func(j *Job) { j.LogDir = dir } }
