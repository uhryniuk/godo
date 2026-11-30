package daemon

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
)

// Pipe engine (#65): live job-to-job wiring. A pipe is A's output mux
// feeding B's input merger — the send path, but streaming. The pump
// subscribes to A with BLOCK policy (a slow B backpressures A: the PTY
// buffer fills, the child's writes block — no silent loss), with a
// valve so a wedged sink drops+counts instead of freezing the daemon.
//
// Lifecycle:
//   - Pipe A B persists the edge (A.PipedTo / B.PipedFrom) and arms the
//     pump if both endpoints are live.
//   - Either endpoint exiting tears the pipe down: A's exit closes the
//     subscriber channel = natural EOF into B; B's exit closes the
//     source and the pump stops.
//   - Lazy re-arm: when a piped job starts and its peer is live, the
//     pump re-arms — covers service autostarts, job restarts, and boot
//     (each starting half re-arms against whatever is already running).
//   - Cycle detection at pipe time: the edge graph must stay a DAG.
type pipeEngine struct {
	mu   sync.Mutex
	live map[string]*activePipe // key "from->to"
	// injected runner accessors
	muxFor    func(hash string) *Multiplexer
	mergerFor func(hash string) *InputMerger
	// injected registry accessors
	edgesFrom func(hash string) []string // persisted PipedTo of a job
	isLive    func(hash string) bool     // endpoint has a live proc
}

type activePipe struct {
	from string
	to   string
	sub  *Subscriber  // A's mux subscription (block policy)
	src  *InputSource // B's merger source
}

func newPipeEngine(
	muxFor func(string) *Multiplexer,
	mergerFor func(string) *InputMerger,
	edgesFrom func(string) []string,
	isLive func(string) bool,
) *pipeEngine {
	return &pipeEngine{
		live:      map[string]*activePipe{},
		muxFor:    muxFor,
		mergerFor: mergerFor,
		edgesFrom: edgesFrom,
		isLive:    isLive,
	}
}

func pipeKey(from, to string) string { return from + "->" + to }

// shortHash is a panic-safe prefix for logs.
func shortHash(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

func splitKey(k string) (string, string) {
	i := strings.Index(k, "->")
	return k[:i], k[i+2:]
}

// Pipe wires A's output into B's input and arms it. fromHash/toHash are
// resolved job hashes (caller resolved names); persistence of the edge
// on both jobs is handled by the caller (handlePipe) after validation.
// Returns an error for self-pipes, duplicates, and cycles.
func (p *pipeEngine) Pipe(fromHash, toHash string) error {
	if fromHash == toHash {
		return fmt.Errorf("cannot pipe a job into itself")
	}
	p.mu.Lock()
	if _, ok := p.live[pipeKey(fromHash, toHash)]; ok {
		p.mu.Unlock()
		return fmt.Errorf("pipe already exists")
	}
	// Cycle check: piping from->to closes a loop iff `from` is reachable
	// FROM `to` following existing edges (persisted + live). Graphs are
	// tiny; DFS is fine.
	if p.reachableLocked(toHash, fromHash, map[string]bool{}) {
		p.mu.Unlock()
		return fmt.Errorf("pipe would create a cycle")
	}
	p.mu.Unlock()

	if !p.Arm(fromHash, toHash) {
		// Edge validated + persisted by the caller; the pump arms lazily
		// when both endpoints are live. Not an error.
		slog.Info("pipe registered (waiting for both endpoints)", "from", shortHash(fromHash), "to", shortHash(toHash))
	}
	return nil
}

// reachableLocked DFS: is target reachable from start via edgesFrom.
func (p *pipeEngine) reachableLocked(start, target string, seen map[string]bool) bool {
	if start == target {
		return true
	}
	if seen[start] {
		return false
	}
	seen[start] = true
	for _, next := range p.edgesFrom(start) {
		if p.reachableLocked(next, target, seen) {
			return true
		}
	}
	return false
}

// Arm starts the pump for an edge. Idempotent. Returns false when an
// endpoint isn't live (the lazy re-arm will retry on starts).
func (p *pipeEngine) Arm(fromHash, toHash string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := pipeKey(fromHash, toHash)
	if _, ok := p.live[key]; ok {
		return true
	}
	if !p.isLive(fromHash) || !p.isLive(toHash) {
		return false
	}
	mux := p.muxFor(fromHash)
	merger := p.mergerFor(toHash)
	if mux == nil || merger == nil {
		return false
	}
	sub := mux.SubscribeBlock()
	src := merger.AddSource()
	ap := &activePipe{from: fromHash, to: toHash, sub: sub, src: src}
	p.live[key] = ap
	go apPump(ap, p)
	slog.Info("pipe armed", "from", shortHash(fromHash), "to", shortHash(toHash))
	return true
}

// apPump copies A-sub -> B-source until the pipe goes away. A-exit:
// mux closes sub.Ch -> loop ends -> src closed (EOF into B).
// B-exit: src.Send errors -> teardown.
func apPump(ap *activePipe, p *pipeEngine) {
	for chunk := range ap.sub.Ch {
		if err := ap.src.Send(chunk); err != nil {
			p.Teardown(ap.from, ap.to)
			return
		}
	}
	ap.src.Close()
}

// Teardown disarms a pipe (endpoint exit or unpipe). Idempotent.
func (p *pipeEngine) Teardown(fromHash, toHash string) {
	p.mu.Lock()
	ap, ok := p.live[pipeKey(fromHash, toHash)]
	if ok {
		delete(p.live, pipeKey(fromHash, toHash))
	}
	p.mu.Unlock()
	if !ok {
		return
	}
	ap.sub.Cancel() // closes Ch -> pump exits -> src closed (A-exit path)
	ap.src.Close()
	slog.Info("pipe torn down", "from", shortHash(fromHash), "to", shortHash(toHash))
}

// TeardownAllFor drops every pipe touching hash (either endpoint).
func (p *pipeEngine) TeardownAllFor(hash string) {
	p.mu.Lock()
	var pairs [][2]string
	for key := range p.live {
		from, to := splitKey(key)
		if from == hash || to == hash {
			pairs = append(pairs, [2]string{from, to})
		}
	}
	p.mu.Unlock()
	for _, pair := range pairs {
		p.Teardown(pair[0], pair[1])
	}
}

// ArmEdgesFor lazily re-arms every persisted edge of a job whose peer is
// live. Called after a job starts (#65 re-arm).
func (p *pipeEngine) ArmEdgesFor(hash string) {
	for _, to := range p.edgesFrom(hash) {
		p.Arm(hash, to)
	}
}

// Edges lists live pipes (for ps/display): [from, to] pairs.
func (p *pipeEngine) Edges() [][2]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out [][2]string
	for key := range p.live {
		from, to := splitKey(key)
		out = append(out, [2]string{from, to})
	}
	return out
}
