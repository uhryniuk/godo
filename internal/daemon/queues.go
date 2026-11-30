package daemon

import (
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/uhryniuk/godo/internal/job"
)

// Queue scheduler (#64): named concurrency domains with max_parallel
// slots. Jobs opt in (--queue / service spec queue); everything else
// runs immediately as today.
//
// Semantics:
//   - Slot = an admitted (started) job, held until terminal exit. A
//     paused (SIGSTOP) job keeps its slot — it is resident.
//   - Waiting line: FIFO by enqueue sequence; --priority N (higher
//     first) jumps ahead. Sequence is persisted (job.QueueSeq) so a
//     daemon restart restores order.
//   - Admission failure (exec error) marks the job Failed and keeps
//     draining — one bad job doesn't wedge the line.
//   - Queues are config-defined; a job naming an undefined queue is
//     rejected at submit. A queued job restored from disk whose queue
//     vanished from config is admitted immediately (fail open toward
//     running — never silently held by dead config).
//   - Pause/resume is runtime state (documented: resets on restart).
//
// Locking: mu guards all maps; drain admissions run under it (spawns
// are ms-scale; serialized admission keeps slot accounting exact).
// runner.Start never calls back into the scheduler synchronously — its
// onExit fires from a watch goroutine, so OnExit -> drain is the only
// re-entry and it is the lock holder.
type queueScheduler struct {
	mu sync.Mutex

	maxParallel map[string]int             // queue -> resolved cap (>=1)
	running     map[string]map[string]bool // queue -> admitted hashes
	waiting     map[string][]*queueEntry   // queue -> ordered line (best first)
	paused      map[string]bool            // queue -> runtime pause

	seq int64 // enqueue sequence (monotonic)

	// Injected by the daemon:
	startFn        func(*job.Job) error              // = runner.Start
	isShuttingDown func() bool                       // ErrShuttingDown gate
	fetch          func(hash string) (job.Job, bool) // registry re-read for admission
	markQueued     func(hash string, seq int64)      // persist Queued state + seq
	markFailed     func(hash string, err error)      // admission failure -> Failed
}

type queueEntry struct {
	hash     string
	priority int
	seq      int64
}

func newQueueScheduler(
	startFn func(*job.Job) error,
	isShuttingDown func() bool,
	fetch func(hash string) (job.Job, bool),
	markQueued func(hash string, seq int64),
	markFailed func(hash string, err error),
) *queueScheduler {
	return &queueScheduler{
		maxParallel:    map[string]int{},
		running:        map[string]map[string]bool{},
		waiting:        map[string][]*queueEntry{},
		paused:         map[string]bool{},
		startFn:        startFn,
		isShuttingDown: isShuttingDown,
		fetch:          fetch,
		markQueued:     markQueued,
		markFailed:     markFailed,
	}
}

// Configure installs resolved definitions and drops bookkeeping for
// queues that vanished (their running jobs keep running; their waiting
// jobs are handled by Restore/drain fail-open).
func (q *queueScheduler) Configure(defs map[string]int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.maxParallel = defs
	for name := range q.running {
		if _, ok := defs[name]; !ok {
			delete(q.running, name)
			delete(q.waiting, name)
			delete(q.paused, name)
		}
	}
}

// Defined reports whether the queue exists in config.
func (q *queueScheduler) Defined(name string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, ok := q.maxParallel[name]
	return ok
}

// LookupDef returns the resolved cap and whether the queue is defined.
func (q *queueScheduler) LookupDef(name string) (int, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	mp, ok := q.maxParallel[name]
	return mp, ok
}

// Submit enqueues a job for its queue. Returns (startedNow, error).
// Caller has validated that the queue is defined.
func (q *queueScheduler) Submit(j *job.Job) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.isShuttingDown() {
		return false, ErrShuttingDown
	}
	q.seq++
	j.QueueSeq = q.seq
	return q.admitOrQueueLocked(j), nil
}

// admitOrQueueLocked starts the job now if a slot is free and the queue
// isn't paused; otherwise parks it in the waiting line.
func (q *queueScheduler) admitOrQueueLocked(j *job.Job) bool {
	name := j.Queue
	if q.paused[name] || len(q.running[name]) >= q.maxParallel[name] {
		q.enqueueLocked(j)
		return false
	}
	if q.startAdmittedLocked(j, name) {
		return true
	}
	// Start failed -> marked Failed; slot accounting never grew. Drain
	// so one bad job doesn't leave slots idle.
	q.drainLocked()
	return false
}

// enqueueLocked parks the job (best-first order) and persists Queued.
func (q *queueScheduler) enqueueLocked(j *job.Job) {
	entry := &queueEntry{hash: j.Hash, priority: j.Priority, seq: j.QueueSeq}
	line := q.waiting[j.Queue]
	pos := sort.Search(len(line), func(i int) bool {
		if line[i].priority != entry.priority {
			return line[i].priority < entry.priority
		}
		return line[i].seq > entry.seq
	})
	line = append(line, nil)
	copy(line[pos+1:], line[pos:])
	line[pos] = entry
	q.waiting[j.Queue] = line

	j.State = job.Queued
	j.QueuedAt = time.Now()
	if q.markQueued != nil {
		q.markQueued(j.Hash, j.QueueSeq)
	}
	slog.Info("job queued", "name", j.Name, "queue", j.Queue,
		"priority", j.Priority, "position", pos+1)
}

// startAdmittedLocked promotes a job to running via the uniform
// Pending -> Running path. Returns false on failure (marked Failed).
func (q *queueScheduler) startAdmittedLocked(j *job.Job, queue string) bool {
	if j.State == job.Queued {
		j.State = job.Pending
	}
	if err := q.startFn(j); err != nil {
		if errors.Is(err, ErrShuttingDown) {
			// Shutdown won the race: park it back (kept queued; boot
			// reconcile restores the line next start).
			q.enqueueLocked(j)
			return false
		}
		if q.markFailed != nil {
			q.markFailed(j.Hash, err)
		}
		slog.Warn("queue admission failed", "name", j.Name, "queue", queue, "err", err)
		return false
	}
	if q.running[queue] == nil {
		q.running[queue] = map[string]bool{}
	}
	q.running[queue][j.Hash] = true
	return true
}

// OnExit frees the exiting job's slot (if queue-admitted) and drains
// waiting jobs into freed slots. Called from onJobExit.
func (q *queueScheduler) OnExit(hash, queue string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if set, ok := q.running[queue]; ok {
		delete(set, hash)
	}
	q.drainLocked()
}

// drainLocked fills every free slot across all queues, best-entry first.
func (q *queueScheduler) drainLocked() {
	if q.isShuttingDown() {
		return
	}
	for name := range q.maxParallel {
		if q.paused[name] {
			continue
		}
		for len(q.waiting[name]) > 0 && len(q.running[name]) < q.maxParallel[name] {
			entry := q.waiting[name][0]
			q.waiting[name] = q.waiting[name][1:]
			j, ok := q.fetch(entry.hash)
			if !ok {
				continue // job vanished (rm while queued); slot not consumed
			}
			if !q.startAdmittedLocked(&j, name) {
				continue // admission failure; keep draining
			}
		}
	}
}

// Pause stops draining a queue. Waiting jobs stay parked; running jobs
// unaffected. Runtime-only state (documented).
func (q *queueScheduler) Pause(name string) { q.setPaused(name, true) }

// Resume restarts draining and immediately fills freed slots.
func (q *queueScheduler) Resume(name string) { q.setPaused(name, false) }

func (q *queueScheduler) setPaused(name string, v bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.paused[name] = v
	if !v {
		q.drainLocked()
	}
}

// Remove drops a job from the waiting line (stop/rm of a queued job).
func (q *queueScheduler) Remove(hash, queue string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	line := q.waiting[queue]
	for i, e := range line {
		if e.hash == hash {
			q.waiting[queue] = append(line[:i], line[i+1:]...)
			return
		}
	}
}

// QueueInfo is one row of `godo queue ls`.
type QueueInfo struct {
	Name        string
	MaxParallel int
	Running     int
	Waiting     int
	Paused      bool
}

func (q *queueScheduler) List() []QueueInfo {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []QueueInfo
	for name, mp := range q.maxParallel {
		out = append(out, QueueInfo{
			Name:        name,
			MaxParallel: mp,
			Running:     len(q.running[name]),
			Waiting:     len(q.waiting[name]),
			Paused:      q.paused[name],
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Restore rebuilds waiting lines from persisted registry state at boot.
// Jobs whose queue no longer exists are returned for immediate
// admission (fail open toward running — never silently held by dead
// config).
func (q *queueScheduler) Restore(snaps []job.Job) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var admitNow []string
	for _, snap := range snaps {
		if snap.State != job.Queued {
			continue
		}
		if _, defined := q.maxParallel[snap.Queue]; !defined {
			admitNow = append(admitNow, snap.Hash)
			continue
		}
		q.waiting[snap.Queue] = append(q.waiting[snap.Queue], &queueEntry{
			hash:     snap.Hash,
			priority: snap.Priority,
			seq:      snap.QueueSeq,
		})
	}
	// Keep the fresh counter ahead of every restored seq.
	for _, line := range q.waiting {
		for _, e := range line {
			if e.seq > q.seq {
				q.seq = e.seq
			}
		}
	}
	// Order each line best-first (priority DESC, seq ASC).
	for name, line := range q.waiting {
		sort.Slice(line, func(i, j int) bool {
			if line[i].priority != line[j].priority {
				return line[i].priority > line[j].priority
			}
			return line[i].seq < line[j].seq
		})
		q.waiting[name] = line
	}
	q.drainLocked()
	return admitNow
}

// Position reports a waiting job's 1-based line position (0 = not waiting).
func (q *queueScheduler) Position(hash, queue string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, e := range q.waiting[queue] {
		if e.hash == hash {
			return i + 1
		}
	}
	return 0
}
