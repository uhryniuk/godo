package daemon

import (
	"sync"
	"testing"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
)

// queueHarness builds a scheduler with a fake runner: started jobs are
// recorded, OnExit frees slots manually (like watch would).
type queueHarness struct {
	t       *testing.T
	q       *queueScheduler
	started []string
	failed  map[string]error
	mu      sync.Mutex
	shut    bool
	jobs    map[string]*job.Job // hash -> job (registry stand-in)
}

func newQueueHarness(t *testing.T, defs map[string]int) *queueHarness {
	t.Helper()
	h := &queueHarness{
		t:      t,
		failed: map[string]error{},
		jobs:   map[string]*job.Job{},
	}
	q := newQueueScheduler(
		func(j *job.Job) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if !j.State.CanTransition(job.Running) {
				return errTestState(j.State)
			}
			j.State = job.Running
			// The real runner persists Running via the registry; mirror
			// that so callers holding registry copies see the transition.
			if stored, ok := h.jobs[j.Hash]; ok {
				stored.State = job.Running
			}
			h.started = append(h.started, j.Hash)
			return nil
		},
		func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.shut },
		func(hash string) (job.Job, bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			j, ok := h.jobs[hash]
			if !ok {
				return job.Job{}, false
			}
			return *j, true
		},
		func(hash string, seq int64) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if j, ok := h.jobs[hash]; ok {
				j.State = job.Queued
				j.QueueSeq = seq
			}
		},
		func(hash string, err error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if j, ok := h.jobs[hash]; ok {
				j.State = job.Failed
			}
			h.failed[hash] = err
		},
	)
	q.Configure(defs)
	h.q = q
	return h
}

type stateErr struct{ s job.State }

func (e stateErr) Error() string { return "cannot start in state " + string(e.s) }

func errTestState(s job.State) error { return stateErr{s} }

func (h *queueHarness) add(name string, queue string, priority int) *job.Job {
	h.t.Helper()
	j := job.New("/bin/true", nil, job.WithName(name))
	j.State = job.Pending
	j.Queue = queue
	j.Priority = priority
	h.mu.Lock()
	h.jobs[j.Hash] = j
	h.mu.Unlock()
	return j
}

func (h *queueHarness) submit(j *job.Job) bool {
	h.t.Helper()
	started, err := h.q.Submit(j)
	if err != nil {
		h.t.Fatalf("submit %s: %v", j.Name, err)
	}
	return started
}

func (h *queueHarness) exit(j *job.Job) {
	h.t.Helper()
	h.q.OnExit(j.Hash, j.Queue)
}

func (h *queueHarness) startedList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.started...)
}

// TestQueueImmediateWhenSlotFree: submit into an open slot starts now.
func TestQueueImmediateWhenSlotFree(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"builds": 2})
	j := h.add("one", "builds", 0)
	if !h.submit(j) {
		t.Fatal("slot free: job should start immediately")
	}
	if j.State != job.Running {
		t.Errorf("state = %s, want running", j.State)
	}
}

// TestQueueWaitsAndDrainsFIFO: two slots, three jobs — the third waits;
// an exit admits it in FIFO order.
func TestQueueWaitsAndDrainsFIFO(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"builds": 2})
	a := h.add("a", "builds", 0)
	b := h.add("b", "builds", 0)
	c := h.add("c", "builds", 0)
	if !h.submit(a) || !h.submit(b) {
		t.Fatal("first two should start")
	}
	if h.submit(c) {
		t.Fatal("queue full: third job must wait")
	}
	if c.State != job.Queued {
		t.Errorf("state = %s, want queued", c.State)
	}
	if pos := h.q.Position(c.Hash, "builds"); pos != 1 {
		t.Errorf("position = %d, want 1", pos)
	}
	// One exits -> c admitted.
	a.State = job.Completed
	h.exit(a)
	got := h.startedList()
	if len(got) != 3 || got[2] != c.Hash {
		t.Fatalf("after exit: %v (want c admitted third)", got)
	}
	if c.State != job.Running {
		t.Errorf("c state = %s, want running", c.State)
	}
}

// TestQueuePriorityJumpsLine: higher priority runs first when a slot
// frees, beating earlier FIFO arrivals.
func TestQueuePriorityJumpsLine(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"builds": 1})
	running := h.add("running", "builds", 0)
	low := h.add("low", "builds", 0)
	high := h.add("high", "builds", 5)
	h.submit(running)
	h.submit(low)  // seq 2
	h.submit(high) // seq 3, priority 5

	running.State = job.Completed
	h.exit(running)

	got := h.startedList()
	if len(got) != 2 || got[1] != high.Hash {
		t.Fatalf("priority should jump the line: %v", got)
	}
	if low.State != job.Queued {
		t.Errorf("low should still wait, state=%s", low.State)
	}
}

// TestQueuePauseResume: paused queue parks new submits and admits
// nothing; resume drains up to capacity.
func TestQueuePauseResume(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"deploys": 1})
	h.q.Pause("deploys")

	a := h.add("a", "deploys", 0)
	if h.submit(a) {
		t.Fatal("paused queue must park even with free slots")
	}
	if a.State != job.Queued {
		t.Errorf("state = %s, want queued (parked)", a.State)
	}
	b := h.add("b", "deploys", 0)
	h.submit(b)

	h.q.Resume("deploys") // drains: a then b... but cap 1, so only a
	got := h.startedList()
	if len(got) != 1 || got[0] != a.Hash {
		t.Fatalf("resume should admit a only (cap 1): %v", got)
	}
	a.State = job.Completed
	h.exit(a)
	got = h.startedList()
	if len(got) != 2 || got[1] != b.Hash {
		t.Fatalf("after a exits b must start: %v", got)
	}
}

// TestQueueRemoveWaiting: stop/rm of a queued job drops it from the
// line; its slot never existed.
func TestQueueRemoveWaiting(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"builds": 1})
	running := h.add("running", "builds", 0)
	waiter := h.add("waiter", "builds", 0)
	h.submit(running)
	h.submit(waiter)

	h.q.Remove(waiter.Hash, "builds")
	waiter.State = job.Cancelled

	running.State = job.Completed
	h.exit(running)

	if got := h.startedList(); len(got) != 1 {
		t.Fatalf("removed job must not be admitted: %v", got)
	}
}

// TestQueueAdmissionFailureContinues: a job that fails to start is
// marked Failed and the next waiting job takes the slot.
func TestQueueAdmissionFailureContinues(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"builds": 1})
	running := h.add("running", "builds", 0)
	bad := h.add("bad", "builds", 0)
	good := h.add("good", "builds", 0)
	h.submit(running)
	h.submit(bad)
	h.submit(good)

	// Make "bad" fail at admission time: poison its state so the fake
	// runner's CanTransition check rejects it after we flip it to a
	// terminal state (simulates exec error path).
	h.mu.Lock()
	bad.State = job.Failed
	h.mu.Unlock()

	running.State = job.Completed
	h.exit(running)

	got := h.startedList()
	if len(got) != 2 || got[1] != good.Hash {
		t.Fatalf("drain must skip failed admission and start good: %v", got)
	}
	if h.failed[bad.Hash] == nil {
		t.Error("admission failure should be recorded")
	}
}

// TestQueueRestoreOrderAndFailOpen: persisted queued jobs restore in
// (priority, seq) order; jobs from vanished queues are returned for
// immediate admission.
func TestQueueRestoreOrderAndFailOpen(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"builds": 2})
	// Pre-occupy one slot so restore can only admit one.
	occ := h.add("occ", "builds", 0)
	h.submit(occ)

	keep1 := h.add("keep1", "builds", 0)
	keep1.State = job.Queued
	keep1.QueueSeq = 10
	keep2 := h.add("keep2", "builds", 3)
	keep2.State = job.Queued
	keep2.QueueSeq = 11
	gone := h.add("gone", "oldqueue", 0)
	gone.State = job.Queued
	gone.QueueSeq = 12

	h.mu.Lock()
	h.jobs[keep1.Hash] = keep1
	h.jobs[keep2.Hash] = keep2
	h.jobs[gone.Hash] = gone
	h.mu.Unlock()

	admitNow := h.q.Restore([]job.Job{*keep1, *keep2, *gone})
	if len(admitNow) != 1 || admitNow[0] != gone.Hash {
		t.Fatalf("vanished-queue job should fail open: %v", admitNow)
	}
	// Restore drained 1 slot: priority keeper first.
	got := h.startedList()
	if len(got) != 2 || got[1] != keep2.Hash {
		t.Fatalf("restore should admit keep2 (priority 3) first: %v", got)
	}
	if keep1.State != job.Queued {
		t.Errorf("keep1 should stay queued, state=%s", keep1.State)
	}
}

// TestQueueSeqContinuesAfterRestore: fresh submits never reuse restored
// seq numbers.
func TestQueueSeqContinuesAfterRestore(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"builds": 8})
	old := h.add("old", "builds", 0)
	old.State = job.Queued
	old.QueueSeq = 500
	h.mu.Lock()
	h.jobs[old.Hash] = old
	h.mu.Unlock()
	h.q.Restore([]job.Job{*old})

	fresh := h.add("fresh", "builds", 0)
	h.submit(fresh)
	if fresh.QueueSeq <= 500 {
		t.Errorf("fresh seq %d must exceed restored seq 500", fresh.QueueSeq)
	}
}

// TestQueueStateMachine: queued transitions are legal exactly where the
// lifecycle says.
func TestQueueStateMachine(t *testing.T) {
	if !job.Pending.CanTransition(job.Queued) {
		t.Error("pending -> queued must be legal")
	}
	if !job.Queued.CanTransition(job.Pending) {
		t.Error("queued -> pending (admission) must be legal")
	}
	if !job.Queued.CanTransition(job.Cancelled) {
		t.Error("queued -> cancelled (stop while queued) must be legal")
	}
	if job.Queued.CanTransition(job.Running) {
		t.Error("queued -> running must go through pending (uniform Start path)")
	}
	if job.Queued.IsExited() {
		t.Error("queued is not an exited state — no restart policy on a job that never ran")
	}
}

// TestQueueShutdownGate: submits during shutdown are rejected; drain
// never admits into a dying daemon.
func TestQueueShutdownGate(t *testing.T) {
	h := newQueueHarness(t, map[string]int{"builds": 1})
	h.mu.Lock()
	h.shut = true
	h.mu.Unlock()
	j := h.add("x", "builds", 0)
	if _, err := h.q.Submit(j); err == nil {
		t.Fatal("submit during shutdown must be rejected")
	}
}

// TestQueueResolveValidation: config resolution rejects garbage.
func TestQueueResolveValidation(t *testing.T) {
	rq, err := resolveQueuesForTest(map[string]int{"a": 2, "b": 0})
	if err != nil {
		t.Fatal(err)
	}
	if rq.ByName["a"] != 2 || rq.ByName["b"] != 1 {
		t.Errorf("resolve: %+v (0 must default to 1)", rq.ByName)
	}
	if _, ok := rq.Lookup("nope"); ok {
		t.Error("unknown queue must not resolve")
	}
}

func resolveQueuesForTest(m map[string]int) (config.ResolvedQueues, error) {
	qc := config.QueuesConfig{}
	for k, v := range m {
		qc[k] = config.QueueConfig{MaxParallel: v}
	}
	return config.ResolveQueues(qc)
}
