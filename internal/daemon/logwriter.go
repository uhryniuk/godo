package daemon

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Multiplexer fans one byte stream out to many Subscribers. Used per job
// to tee the PTY master read loop into the on-disk log file plus any
// active `logs -f` clients (and, in v2, any piped-to job's input).
//
// Slow-subscriber policy: drop with a counter. Writers never block; a
// subscriber that doesn't drain its channel quickly enough simply loses
// data and increments its Dropped counter. This keeps the PTY reader at
// line rate and bounds memory.
type Multiplexer struct {
	bufSize int

	mu          sync.Mutex
	subscribers []*Subscriber
	closed      bool
	// closedDropped accumulates subscriber drop counts when Close clears
	// the subscriber list, so DroppedTotal stays meaningful after close.
	closedDropped uint64
}

// Subscriber receives chunks. Always read until Ch is closed; otherwise
// you'll cause drops. Cancel removes this subscriber from its parent
// Multiplexer.
type Subscriber struct {
	Ch      chan []byte
	policy  deliveryPolicy
	dropped uint64
	mux     *Multiplexer
}

// deliveryPolicy selects what happens when a subscriber's buffer is full
// (#2).
type deliveryPolicy int

const (
	// PolicyDrop: live viewers (logs -f, attach). Never blocks the
	// producer; missed bytes are counted in Dropped(). The durable log
	// file is unaffected.
	PolicyDrop deliveryPolicy = iota
	// PolicyBlock: the on-disk log writer. Applies backpressure to the PTY
	// reader — and through the kernel PTY buffer, to the child — instead
	// of losing data: the log file must be complete. A safety valve bounds
	// a single send's stall so a pathological disk can't wedge the daemon.
	PolicyBlock
)

// muxBlockTimeout bounds a single blocking send. Rarely hit: the block
// consumer is the log-writer goroutine, which always drains. Var (not
// const) so tests can shorten the valve.
var muxBlockTimeout = 5 * time.Second

// NewMultiplexer constructs a Multiplexer. bufSize controls the per-
// subscriber channel buffer (in chunks, not bytes).
func NewMultiplexer(bufSize int) *Multiplexer {
	if bufSize <= 0 {
		bufSize = 64
	}
	return &Multiplexer{bufSize: bufSize}
}

// Subscribe registers a new drop-policy subscriber (live viewers). The
// returned subscriber's Ch is closed on Cancel or when the Multiplexer is
// Closed.
func (m *Multiplexer) Subscribe() *Subscriber {
	return m.subscribe(PolicyDrop)
}

// SubscribeBlock registers a block-policy subscriber (durable writers).
// Sends apply backpressure to the producer instead of dropping data (#2).
func (m *Multiplexer) SubscribeBlock() *Subscriber {
	return m.subscribe(PolicyBlock)
}

func (m *Multiplexer) subscribe(policy deliveryPolicy) *Subscriber {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &Subscriber{
		Ch:     make(chan []byte, m.bufSize),
		policy: policy,
		mux:    m,
	}
	if m.closed {
		close(s.Ch)
		return s
	}
	m.subscribers = append(m.subscribers, s)
	return s
}

// SubscribeWithLockedSnapshot returns a subscriber along with a value
// captured under the same lock. Used by `logs -f` to atomically: take
// the current log-file size and start a subscription, with no race
// window where new writes could land in the file but not the channel.
func (m *Multiplexer) SubscribeWithLockedSnapshot(snapshot func() (any, error)) (*Subscriber, any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snap, err := snapshot()
	if err != nil {
		return nil, nil, err
	}
	s := &Subscriber{
		Ch:  make(chan []byte, m.bufSize),
		mux: m,
	}
	if m.closed {
		close(s.Ch)
		return s, snap, nil
	}
	m.subscribers = append(m.subscribers, s)
	return s, snap, nil
}

// Write fans p out to every subscriber. The bytes are copied so the
// caller may reuse p. Always returns len(p), nil — Multiplexer is
// effectively a sink, never an error source.
//
// Per-subscriber delivery follows the subscriber's policy (#2):
//   - PolicyDrop (viewers): non-blocking send, drop + count on a full
//     buffer.
//   - PolicyBlock (the log writer): blocking send — backpressure to the
//     producer instead of data loss. mu is held for the whole fanout, so
//     a stalled block-send delays Cancel/Close until the safety valve
//     (muxBlockTimeout) fires; that's bounded and rare (the consumer
//     always drains).
//
// Cancel and Subscribe take the same lock, so a subscriber's channel
// cannot be closed mid-send.
func (m *Multiplexer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	chunk := make([]byte, len(p))
	copy(chunk, p)

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return len(p), nil
	}
	for _, s := range m.subscribers {
		if s.policy == PolicyDrop {
			select {
			case s.Ch <- chunk:
			default:
				atomic.AddUint64(&s.dropped, uint64(len(chunk)))
			}
			continue
		}
		// PolicyBlock: hold the chunk until the consumer drains. The
		// valve drops + counts if the consumer is pathological, so the
		// daemon can never wedge forever on one slow disk.
		select {
		case s.Ch <- chunk:
		case <-time.After(muxBlockTimeout):
			atomic.AddUint64(&s.dropped, uint64(len(chunk)))
			slog.Warn("log writer stalled past valve; dropped chunk",
				"stalled_bytes", len(chunk), "total_dropped", atomic.LoadUint64(&s.dropped))
		}
	}
	return len(p), nil
}

// DroppedTotal returns the sum of bytes dropped across all subscribers
// (any policy). Used to surface viewer drops per job in `list` (#2).
func (m *Multiplexer) DroppedTotal() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	total := m.closedDropped
	for _, s := range m.subscribers {
		total += atomic.LoadUint64(&s.dropped)
	}
	return total
}

// Close terminates every subscriber and rejects future Subscribe calls.
// Idempotent.
func (m *Multiplexer) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for _, s := range m.subscribers {
		atomic.AddUint64(&m.closedDropped, atomic.LoadUint64(&s.dropped))
		close(s.Ch)
	}
	m.subscribers = nil
}

// Cancel removes the subscriber from its Multiplexer and closes its
// channel. Safe to call from any goroutine. Idempotent.
func (s *Subscriber) Cancel() {
	if s.mux == nil {
		return
	}
	s.mux.mu.Lock()
	defer s.mux.mu.Unlock()
	for i, sub := range s.mux.subscribers {
		if sub == s {
			s.mux.subscribers = append(s.mux.subscribers[:i], s.mux.subscribers[i+1:]...)
			close(s.Ch)
			s.mux = nil
			return
		}
	}
	// Not in the list — either already cancelled or the mux closed.
	s.mux = nil
}

// Dropped returns the count of bytes this subscriber has missed because
// its channel buffer was full at write time.
func (s *Subscriber) Dropped() uint64 {
	return atomic.LoadUint64(&s.dropped)
}
