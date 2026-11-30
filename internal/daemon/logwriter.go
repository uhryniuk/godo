package daemon

import (
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Multiplexer fans one byte stream out to a durable sink (the job's
// output.log) plus N live subscribers (`logs -f`, attach viewers).
//
// Delivery semantics (#2, revised by the handoff fix):
//   - The DURABLE SINK is written SYNCHRONOUSLY inside Write: when
//     Write returns, the bytes are in the file. This is what makes the
//     replay/follow handoff (#14 readiness, attach replay) exact — the
//     file never lags the mux, so a snapshot of the file size taken under
//     the mux lock contains every byte ever mux'd. Backpressure on a slow
//     disk propagates to the PTY reader (and through the kernel buffer to
//     the child) instead of losing data — the file is lossless by design.
//     A safety valve bounds a single write's stall so a pathological disk
//     can't wedge the daemon; a valve drop IS data loss from the file and
//     is counted in FileDropped (surfaced) + logged.
//   - Live SUBSCRIBERS are drop-on-full: a slow viewer loses bytes (counted
//     in its Dropped counter, surfaced on `logs -f` exit) but never blocks
//     the producer.
//
// Writes are serialized by mu, which also guards subscribe/cancel/close —
// a subscriber's channel can't be closed mid-send.
type Multiplexer struct {
	bufSize int

	mu          sync.Mutex
	subscribers []*Subscriber
	closed      bool
	durable     io.Writer     // the job's output.log; nil = no durable sink
	fileDropped uint64        // bytes lost from the FILE via valve (worst case)
	blockValve  time.Duration // per-chunk valve for block subscribers (0 = default)

	// durableTimeout bounds one synchronous sink write; 0 = 5s default
	// (tests shorten it via SetDurableTimeoutForTest).
	durableTimeout time.Duration
}

// SetDurableTimeoutForTest shortens the sink-write valve. Test-only.
func (m *Multiplexer) SetDurableTimeoutForTest(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.durableTimeout = d
}

const defaultDurableTimeout = 5 * time.Second

// Subscriber receives chunks. Always read until Ch is closed; otherwise
// you'll cause drops. Cancel removes this subscriber from its parent
// Multiplexer.
type Subscriber struct {
	Ch      chan []byte
	dropped uint64
	mux     *Multiplexer
	block   bool // block-on-full (backpressure) vs drop-on-full
}

const defaultBlockValve = 5 * time.Second

// NewMultiplexer constructs a Multiplexer. bufSize controls the per-
// subscriber channel buffer (in chunks, not bytes).
func NewMultiplexer(bufSize int) *Multiplexer {
	if bufSize <= 0 {
		bufSize = 64
	}
	return &Multiplexer{
		bufSize: bufSize,
	}
}

// SetDurableSink installs the job's output.log as the synchronous durable
// sink. Call once at job start, before any Write (#2).
func (m *Multiplexer) SetDurableSink(w io.Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.durable = w
}

// Subscribe registers a new live viewer. The returned subscriber's Ch is
// closed on Cancel or when the Multiplexer is Closed.
func (m *Multiplexer) Subscribe() *Subscriber {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &Subscriber{
		Ch:  make(chan []byte, m.bufSize),
		mux: m,
	}
	if m.closed {
		close(s.Ch)
		return s
	}
	m.subscribers = append(m.subscribers, s)
	return s
}

// SubscribeBlock registers a BLOCK-policy viewer: channel sends block
// until the consumer drains, giving end-to-end backpressure (a slow
// pipe sink slows the producer — no silent loss, #65). A valve bounds
// the stall: past it the chunk is dropped AND counted (surfaced via
// Dropped), so a wedged consumer can never wedge the daemon. Tests
// shorten the valve via SetBlockValveForTest.
func (m *Multiplexer) SubscribeBlock() *Subscriber {
	m.mu.Lock()
	defer m.mu.Unlock()
	sub := &Subscriber{
		Ch:    make(chan []byte, m.bufSize),
		mux:   m,
		block: true,
	}
	if m.closed {
		close(sub.Ch)
		return sub
	}
	m.subscribers = append(m.subscribers, sub)
	return sub
}

// SetBlockValveForTest shortens the block-send valve. Test-only.
func (m *Multiplexer) SetBlockValveForTest(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blockValve = d
}

// SubscribeWithLockedSnapshot returns a subscriber along with a value
// captured under the same lock. Used by `logs -f` to atomically: take
// the current log-file size and start a subscription, with no race
// window where new writes could land in the file but not the channel.
// (Exact since the durable sink writes synchronously under the same
// lock.)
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

// Write fans p out to the durable sink (synchronously) and every live
// subscriber (drop-on-full). Always returns len(p), nil.
func (m *Multiplexer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	chunk := make([]byte, len(p))
	copy(chunk, p)

	m.mu.Lock()
	defer m.mu.Unlock()
	valve := m.durableTimeout
	if valve == 0 {
		valve = defaultDurableTimeout
	}
	if m.closed {
		return len(p), nil
	}

	// Durable sink first, synchronously: Write returning means the bytes
	// are in the file. Valve bounds a pathological stall.
	if m.durable != nil {
		done := make(chan error, 1)
		go func() {
			_, werr := m.durable.Write(chunk)
			done <- werr
		}()
		select {
		case werr := <-done:
			if werr != nil {
				atomic.AddUint64(&m.fileDropped, uint64(len(chunk)))
				slog.Warn("durable log write failed; file chunk lost",
					"bytes", len(chunk), "err", werr)
			}
		case <-time.After(valve):
			atomic.AddUint64(&m.fileDropped, uint64(len(chunk)))
			slog.Warn("durable log write stalled past valve; file chunk lost",
				"bytes", len(chunk), "after", m.durableTimeout)
		}
	}

	bValve := m.blockValve
	if bValve == 0 {
		bValve = defaultBlockValve
	}
	for _, s := range m.subscribers {
		if !s.block {
			// Drop-policy viewer: never blocks the producer.
			select {
			case s.Ch <- chunk:
			default:
				atomic.AddUint64(&s.dropped, uint64(len(chunk)))
			}
			continue
		}
		// Block-policy (pipe sink): backpressure with a valve.
		select {
		case s.Ch <- chunk:
		case <-time.After(bValve):
			atomic.AddUint64(&s.dropped, uint64(len(chunk)))
			slog.Warn("block subscriber stalled past valve; chunk dropped",
				"bytes", len(chunk), "after", bValve)
		}
	}
	return len(p), nil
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

// FileDropped returns bytes lost from the durable file via the valve
// (should be ~always zero; surfaced for honesty, #2).
func (m *Multiplexer) FileDropped() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fileDropped
}

// DroppedTotal returns the sum of viewer-drop bytes across all
// subscribers (#2 surfacing).
func (m *Multiplexer) DroppedTotal() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var total uint64
	for _, s := range m.subscribers {
		total += atomic.LoadUint64(&s.dropped)
	}
	return total + atomic.LoadUint64(&m.fileDropped)
}
