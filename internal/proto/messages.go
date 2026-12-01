package proto

import (
	"encoding/json"
	"time"

	"github.com/uhryniuk/godo/internal/job"
)

// Op identifies an RPC method on the daemon.
type Op string

const (
	OpPing           Op = "Ping"
	OpRun            Op = "Run"
	OpList           Op = "List"
	OpStop           Op = "Stop"
	OpRestart        Op = "Restart"
	OpRemove         Op = "Remove"
	OpPause          Op = "Pause"
	OpQueueList      Op = "QueueList"
	OpAuth           Op = "Auth"
	OpPipe           Op = "Pipe"
	OpUpgradeLive    Op = "UpgradeLive"
	OpRemoveAll      Op = "RemoveAll"
	OpUnpipe         Op = "Unpipe"
	OpQueuePause     Op = "QueuePause"
	OpQueueResume    Op = "QueueResume"
	OpResume         Op = "Resume"
	OpLogs           Op = "Logs"       // one-shot, returns full content (legacy, <= MaxFrameSize)
	OpLogsStream     Op = "LogsStream" // one-shot, streams content as DataFrames + EOF (#1: no size cap)
	OpLogsFollow     Op = "LogsFollow" // streaming: replays then follows
	OpAttach         Op = "Attach"     // streaming bidir: PTY proxy
	OpSend           Op = "Send"       // stdin injection without a TTY (#19)
	OpLoadService    Op = "LoadService"
	OpReloadServices Op = "ReloadServices"
	OpListServices   Op = "ListServices"
	OpStartService   Op = "StartService"
	OpShutdown       Op = "Shutdown"
	OpPrune          Op = "Prune" // retention sweep; default dry-run (#7)
)

// Request is the envelope for every CLI->daemon RPC.
type Request struct {
	Op   Op              `json:"op"`
	Body json.RawMessage `json:"body,omitempty"`
}

// Response is the envelope for every daemon->CLI RPC reply.
type Response struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Body  json.RawMessage `json:"body,omitempty"`
}

// PingResponse is the body of an OpPing reply. Version is the wire/
// behaviour version (gates protocol compatibility); BuildVersion is
// the git short rev the daemon binary was built from (drives the
// upgrade-mismatch notice). BuildVersion is empty when talking to a
// pre-upgrade-aware daemon.
type PingResponse struct {
	Version      string `json:"version"`
	BuildVersion string `json:"build_version,omitempty"`
	PID          int    `json:"pid"`
	// UptimeSecs is how long the daemon has been running (0 from older
	// daemons, #13 PR C).
	UptimeSecs int64 `json:"uptime_secs,omitempty"`
}

// RunRequest is the body of an OpRun.
type RunRequest struct {
	Command    string            `json:"command"`
	Args       []string          `json:"args,omitempty"`
	Name       string            `json:"name,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	// EnvSnapshot is the launching shell's environment copied at add time
	// (pueue-style sudo -E semantics, #8). The child sees snapshot + Env
	// overlay instead of the daemon's env. Old daemons ignore the field.
	EnvSnapshot map[string]string `json:"env_snapshot,omitempty"`
	// RunAfter schedules the job's first start (#14). Zero = immediately.
	RunAfter time.Time `json:"run_after,omitempty"`
	Nice     int       `json:"nice,omitempty"`
	Restart  string    `json:"restart,omitempty"`
	// Queue membership (#64). Empty = start immediately (v1 behavior).
	Queue string `json:"queue,omitempty"`
	// Priority escapes FIFO within the queue: HIGHER runs first. 0 = default.
	Priority int `json:"priority,omitempty"`
}

// RunResponse is the body of an OpRun reply.
type RunResponse struct {
	Job job.Job `json:"job"`
}

// AuthRequest is the first frame on every remote connection (#66):
// shared-secret auth over TLS. The server rejects all other ops until
// this succeeds on that connection.
type AuthRequest struct {
	Secret string `json:"secret"`
}

// UpgradeLiveResponse is the (empty) OpUpgradeLive reply: reaching it
// means the new daemon is Ready and the old one is exiting (#67).
type UpgradeLiveResponse struct{}

// PipeRequest targets OpPipe/OpUnpipe (#65). From/To are job targets
// (id|name|hash-prefix) resolved by the daemon.
type PipeRequest struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// PipeResponse is the body of OpPipe/OpUnpipe replies (#65).
type PipeResponse struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Armed bool   `json:"armed,omitempty"`
}

// QueueNameRequest targets OpQueuePause/OpQueueResume (#64).
type QueueNameRequest struct {
	Name string `json:"name"`
}

// QueueInfo is one row of a QueueListResponse (#64).
type QueueInfo struct {
	Name        string `json:"name"`
	MaxParallel int    `json:"max_parallel"`
	Running     int    `json:"running"`
	Waiting     int    `json:"waiting"`
	Paused      bool   `json:"paused"`
}

// QueueListResponse is the body of an OpQueueList reply (#64).
type QueueListResponse struct {
	Queues []QueueInfo `json:"queues"`
}

// QueueOpResponse is the body of OpQueuePause/OpQueueResume (#64).
type QueueOpResponse struct {
	Name   string `json:"name"`
	Paused bool   `json:"paused"`
}

// ListResponse is the body of an OpList reply.
// ListResponse carries the jobs plus per-job viewer-drop byte counts
// (hash → bytes; absent = no drops) for running jobs (#2).
type ListResponse struct {
	Jobs []job.Job `json:"jobs"`
	// Dropped maps running-job hash → bytes its live viewers missed
	// (buffers full). The on-disk log is always complete (#2).
	Dropped map[string]uint64 `json:"dropped,omitempty"`
	// Attached maps running-job hash → number of live attach clients
	// (#20) — agents and humans can see who's watching before they
	// attach.
	Attached map[string]int `json:"attached,omitempty"`
	// Metrics maps running-job hash → CPU/memory sample (#17). Absent for
	// terminal jobs.
	Metrics map[string]JobMetric `json:"metrics,omitempty"`
}

// JobMetric is one CPU/RSS sample for a running job (#17).
type JobMetric struct {
	CPUPercent float64 `json:"cpu_percent"` // whole-process, 100 = one full core
	RSSKB      int64   `json:"rss_kb"`      // resident set size in KiB
}

// TargetRequest is shared by Stop, Restart, and Logs. Target is either a
// job name or a hash prefix.
type TargetRequest struct {
	Target string `json:"target"`
}

// LogsStreamRequest targets OpLogsStream. TailLines > 0 asks the daemon
// to stream only the last N lines (plus a truncation marker when the
// history was cut) — used by attach replay and the TUI viewer (#21).
// Older daemons that only understand the plain TargetRequest JSON still
// decode this fine (target is present; tail is ignored).
type LogsStreamRequest struct {
	Target    string `json:"target"`
	TailLines int    `json:"tail_lines,omitempty"`
}

// AttachRequest opens a bidirectional PTY-proxy stream. Steal closes any
// existing attach clients for the job cleanly first (EOF frame + conn
// close), handing the session over — a handoff, not a kill: the job keeps
// running (#20).
type AttachRequest struct {
	Target string `json:"target"`
	Steal  bool   `json:"steal,omitempty"`
}

// SendRequest injects bytes into a running job's stdin (registered as an
// InputSource on the job's merger — the same path attach input uses).
// The bytes are copied; Send is fire-and-forget: success means the bytes
// were queued for the PTY, and they also land in output.log via the PTY
// echo, so the log records what was injected (#19).
type SendRequest struct {
	Target string `json:"target"`
	Data   []byte `json:"data,omitempty"`
}

// SendResponse echoes how many bytes were queued.
type SendResponse struct {
	Bytes int `json:"bytes"`
}

// PruneRequest runs the retention + orphan sweep. Apply=false (default)
// is a dry run: it reports what would go without touching anything (#7).
type PruneRequest struct {
	Apply bool `json:"apply,omitempty"`
}

// PruneResponse reports sweep results. Jobs includes cron-fired entries;
// CronJobs is the subset of Jobs matching cron rules.
type PruneResponse struct {
	DryRun     bool     `json:"dry_run"`
	OrphanDirs int      `json:"orphan_dirs"`
	Jobs       int      `json:"jobs"`
	CronJobs   int      `json:"cron_jobs"`
	Samples    []string `json:"samples,omitempty"` // up to 20 names/hashes
}

// RemoveRequest removes a job from the registry and deletes its log dir.
// Running/Paused jobs are refused unless Force is set, which stops the
// live process (TERM, then KILL escalation) before removing (#4).
type RemoveRequest struct {
	Target string `json:"target"`
	Force  bool   `json:"force,omitempty"`
}

// StopResponse, RestartResponse, RemoveResponse all carry the affected job
// snapshot for display.
type StopResponse struct {
	Job job.Job `json:"job"`
}

type RestartResponse struct {
	Job job.Job `json:"job"`
}

type RemoveResponse struct {
	ID string `json:"id"`
}

// PauseResponse / ResumeResponse carry the affected job snapshot so the
// CLI can render the post-transition state in one round-trip.
type PauseResponse struct {
	Job job.Job `json:"job"`
}

type ResumeResponse struct {
	Job job.Job `json:"job"`
}

// LogsResponse carries the contents of a job's combined output.log.
// The PTY merges stdout and stderr at the kernel level, so we have one
// stream rather than two.
type LogsResponse struct {
	Output string `json:"output"`
}

// DataFrame is the streaming chunk type used by OpLogsFollow and OpAttach.
// EOF is set on the final frame so the client can return cleanly without
// polling for connection close. Resize is set instead of Data when the
// frame carries a window-size update (Attach only).
type DataFrame struct {
	Data   []byte `json:"data,omitempty"` // base64 in JSON
	Resize *Size  `json:"resize,omitempty"`
	EOF    bool   `json:"eof,omitempty"`
	// Dropped (EOF frames only, logs -f): bytes this viewer's subscription
	// missed because its buffer was full. The durable log file is complete;
	// this is viewer loss only (#2).
	Dropped uint64 `json:"dropped,omitempty"`
}

// Size is a terminal window size in cells. Cols is across, Rows is down.
type Size struct {
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// ServiceInfo is the on-wire summary of a declarative service spec.
// Smaller than the full Spec; just what the CLI renders.
type ServiceInfo struct {
	DependsOn []string `json:"depends_on,omitempty"`
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Command   string   `json:"command"`
	Autostart bool     `json:"autostart"`
	Restart   string   `json:"restart,omitempty"`
	Cron      string   `json:"cron,omitempty"`
}

// LoadServiceRequest asks the daemon to import a TOML file from Path
// into ~/.godo/services/ and register it.
type LoadServiceRequest struct {
	Path string `json:"path"`
}

type LoadServiceResponse struct {
	Service ServiceInfo `json:"service"`
}

type ReloadServicesResponse struct {
	Added    []ServiceInfo `json:"added,omitempty"`
	Removed  []string      `json:"removed,omitempty"`
	Modified []ServiceInfo `json:"modified,omitempty"`
	Errors   []string      `json:"errors,omitempty"`
}

type ListServicesResponse struct {
	Services []ServiceInfo `json:"services"`
}

// StartServiceRequest asks the daemon to start a registered service by name.
type StartServiceRequest struct {
	Name string `json:"name"`
}

// StartServiceResponse carries the job spawned for the service.
type StartServiceResponse struct {
	Job job.Job `json:"job"`
}

// ShutdownResponse is empty; the body exists for symmetry.
type ShutdownResponse struct{}

// RemoveAllRequest targets OpRemoveAll (#dogfood): force=true also
// stops + removes live (running/paused/queued-admitted) jobs; false
// removes terminal jobs only (completed/failed/cancelled) plus queued
// line entries (no process to kill).
type RemoveAllRequest struct {
	Force bool `json:"force"`
}

// RemoveAllResponse reports how many jobs were removed.
type RemoveAllResponse struct {
	Removed int `json:"removed"`
}
