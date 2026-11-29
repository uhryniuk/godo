package daemon

import (
	"bytes"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// drain reads from sub.Ch into a single buffer until close, with a
// timeout that fails the test if the channel never closes.
func drain(t *testing.T, sub *Subscriber, timeout time.Duration) []byte {
	t.Helper()
	var got bytes.Buffer
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case chunk, ok := <-sub.Ch:
			if !ok {
				return got.Bytes()
			}
			got.Write(chunk)
		case <-deadline.C:
			t.Fatalf("subscriber channel did not close within %s", timeout)
		}
	}
}

func TestMultiplexerFanOutPreservesOrder(t *testing.T) {
	m := NewMultiplexer(64)
	a := m.Subscribe()
	b := m.Subscribe()
	c := m.Subscribe()

	chunks := []string{"alpha", "beta", "gamma", "delta", "epsilon"}
	for _, s := range chunks {
		if _, err := m.Write([]byte(s)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	m.Close()

	want := "alphabetagammadeltaepsilon"
	for i, sub := range []*Subscriber{a, b, c} {
		if got := string(drain(t, sub, time.Second)); got != want {
			t.Errorf("subscriber %d: got %q, want %q", i, got, want)
		}
	}
}

func TestMultiplexerSubscribeMidStreamSkipsPriorBytes(t *testing.T) {
	m := NewMultiplexer(64)

	if _, err := m.Write([]byte("before")); err != nil {
		t.Fatalf("write: %v", err)
	}

	late := m.Subscribe()
	if _, err := m.Write([]byte("after")); err != nil {
		t.Fatalf("write: %v", err)
	}
	m.Close()

	if got := string(drain(t, late, time.Second)); got != "after" {
		t.Errorf("late subscriber: got %q, want %q", got, "after")
	}
}

func TestMultiplexerCancelStopsDelivery(t *testing.T) {
	m := NewMultiplexer(64)
	keep := m.Subscribe()
	gone := m.Subscribe()

	if _, err := m.Write([]byte("first")); err != nil {
		t.Fatalf("write: %v", err)
	}
	gone.Cancel()
	if _, err := m.Write([]byte("second")); err != nil {
		t.Fatalf("write: %v", err)
	}
	m.Close()

	if got := string(drain(t, keep, time.Second)); got != "firstsecond" {
		t.Errorf("keep: got %q, want %q", got, "firstsecond")
	}
	if got := string(drain(t, gone, time.Second)); got != "first" {
		t.Errorf("gone (after cancel): got %q, want %q", got, "first")
	}
}

func TestMultiplexerCancelIsIdempotent(t *testing.T) {
	m := NewMultiplexer(64)
	s := m.Subscribe()
	s.Cancel()
	s.Cancel() // must not panic / double-close
	m.Close()  // must not panic on already-cancelled sub
}

func TestMultiplexerCloseClosesAllChannels(t *testing.T) {
	m := NewMultiplexer(64)
	a := m.Subscribe()
	b := m.Subscribe()
	m.Close()

	for _, sub := range []*Subscriber{a, b} {
		select {
		case _, ok := <-sub.Ch:
			if ok {
				t.Errorf("expected closed channel, got value")
			}
		default:
			t.Errorf("expected closed channel, got block")
		}
	}
}

func TestMultiplexerWriteAfterCloseIsNoop(t *testing.T) {
	m := NewMultiplexer(64)
	m.Close()
	n, err := m.Write([]byte("anything"))
	if err != nil {
		t.Fatalf("write after close: %v", err)
	}
	if n != len("anything") {
		t.Errorf("write returned %d, want %d", n, len("anything"))
	}
}

func TestMultiplexerSlowSubscriberDoesNotBlockWriter(t *testing.T) {
	// Bug we are guarding against: a subscriber that never drains its
	// channel must not stall the PTY reader. With drop-on-full policy,
	// 100 writes through a tiny buffer must complete in microseconds
	// and the slow subscriber's Dropped counter should rise.
	m := NewMultiplexer(2)
	slow := m.Subscribe()
	defer slow.Cancel()
	// Slow is never drained.

	start := time.Now()
	for i := 0; i < 100; i++ {
		if _, err := m.Write([]byte{byte(i)}); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	elapsed := time.Since(start)
	m.Close()

	if elapsed > 100*time.Millisecond {
		t.Errorf("100 writes took %s — slow subscriber appears to be blocking the writer", elapsed)
	}
	if d := slow.Dropped(); d == 0 {
		t.Errorf("slow subscriber should have non-zero Dropped, got 0")
	}
}

func TestMultiplexerConcurrentWritesAndSubscribes(t *testing.T) {
	// Race-detector smoke: many writers, many subscribers, many
	// add/cancel cycles. Just check no panics and no -race violations.
	m := NewMultiplexer(64)

	var wg sync.WaitGroup
	const writers = 8
	const writes = 200
	var totalWritten uint64

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < writes; i++ {
				if _, err := m.Write([]byte{byte(i)}); err != nil {
					t.Errorf("write: %v", err)
				}
				atomic.AddUint64(&totalWritten, 1)
			}
		}()
	}

	for s := 0; s < 4; s++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				sub := m.Subscribe()
				go func() {
					for range sub.Ch {
					}
				}()
				time.Sleep(time.Microsecond)
				sub.Cancel()
			}
		}()
	}

	wg.Wait()
	m.Close()
}

func TestMultiplexerCopyIsolatesCallerBuffer(t *testing.T) {
	// If the caller reuses its slice, the subscriber should still see
	// the original bytes.
	m := NewMultiplexer(64)
	sub := m.Subscribe()

	buf := []byte{1, 2, 3, 4, 5}
	if _, err := m.Write(buf); err != nil {
		t.Fatalf("write: %v", err)
	}
	// Mutate the caller buffer.
	for i := range buf {
		buf[i] = 0
	}
	m.Close()

	got := drain(t, sub, time.Second)
	want := []byte{1, 2, 3, 4, 5}
	if !bytes.Equal(got, want) {
		t.Errorf("got %v, want %v (caller mutation leaked through)", got, want)
	}
}

// TestBlockSubscriberNoLoss pins #2: a block-policy subscriber must never
// lose data, no matter how fast the producer writes, as long as the
// consumer eventually drains (that's the log-writer contract). A
// drop-policy subscriber sharing the same mux drops freely instead.
func TestBlockSubscriberNoLoss(t *testing.T) {
	m := NewMultiplexer(4) // tiny buffer to force contention
	block := m.SubscribeBlock()
	drop := m.Subscribe()

	const chunks = 500
	payload := bytes.Repeat([]byte("x"), 100)

	var blockGot atomic.Int64
	blockDone := make(chan struct{})
	go func() {
		defer close(blockDone)
		for range block.Ch {
			blockGot.Add(100)
		}
	}()

	var dropGot atomic.Int64
	dropDone := make(chan struct{})
	go func() {
		defer close(dropDone)
		for range drop.Ch {
			dropGot.Add(100)
		}
	}()

	for i := 0; i < chunks; i++ {
		if _, err := m.Write(payload); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	// Close ends both subscriber channels; buffered chunks remain
	// readable, then the channels report closed.
	m.Close()
	<-blockDone
	<-dropDone

	if got := blockGot.Load(); got != chunks*100 {
		t.Errorf("block subscriber lost data: got %d/%d bytes", got, chunks*100)
	}
	if d := block.Dropped(); d != 0 {
		t.Errorf("block subscriber must never drop, dropped %d", d)
	}
	if dropGot.Load() >= chunks*100 {
		t.Logf("note: drop subscriber kept everything (consumer was fast enough)")
	}
}

// TestBlockValveDropsWhenConsumerIsPathological: the 5s valve is
// overridable at construction time via a tiny buffer + direct field poke;
// here we verify the drop accounting path directly by exhausting the
// buffer against a parked consumer with the real valve replaced by a
// short deadline through a test hook.
func TestBlockValveDropsWhenConsumerIsPathological(t *testing.T) {
	old := muxBlockTimeout
	muxBlockTimeout = 5 * time.Millisecond
	t.Cleanup(func() { muxBlockTimeout = old })

	m := NewMultiplexer(1)
	block := m.SubscribeBlock()

	// Fill the buffer; consumer never drains.
	if _, err := m.Write([]byte("fill")); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := m.Write([]byte("stalled")); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 4*time.Millisecond {
		t.Errorf("write returned before valve fired: %v", elapsed)
	}
	if d := block.Dropped(); d != uint64(len("stalled")) {
		t.Errorf("valve should have dropped %d bytes, dropped %d", len("stalled"), d)
	}
}

// TestDropSubscriberCountsAndTotal: drop policy counts per subscriber and
// DroppedTotal sums them (#2 surfacing).
func TestDropSubscriberCountsAndTotal(t *testing.T) {
	old := muxBlockTimeout
	muxBlockTimeout = 5 * time.Millisecond
	t.Cleanup(func() { muxBlockTimeout = old })

	m := NewMultiplexer(1)
	s1 := m.Subscribe()
	s2 := m.Subscribe()

	// Fill both buffers, then overflow both.
	if _, err := m.Write([]byte("aaa")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Write([]byte("bbb")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond) // valve window for any block subs (none here)

	m.Close()
	t1, t2 := s1.Dropped(), s2.Dropped()
	if t1 != 3 || t2 != 3 {
		t.Errorf("each drop subscriber should have dropped 3 bytes, got %d/%d", t1, t2)
	}
	if m.DroppedTotal() != 6 {
		t.Errorf("DroppedTotal = %d, want 6", m.DroppedTotal())
	}
}

// TestMuxCloseUnblocksBlockedWriter: Close while a block subscriber has a
// full buffer must not deadlock — the valve bounds the stall, then Close
// completes and the subscriber channel closes.
func TestMuxCloseUnblocksBlockedWriter(t *testing.T) {
	old := muxBlockTimeout
	muxBlockTimeout = 20 * time.Millisecond
	t.Cleanup(func() { muxBlockTimeout = old })

	m := NewMultiplexer(1)
	block := m.SubscribeBlock()
	if _, err := m.Write([]byte("fill")); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = m.Write([]byte("will-stall-then-drop"))
		m.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close deadlocked behind a stalled block subscriber")
	}
	// Drain buffered chunk first, then the channel must report closed.
	<-block.Ch
	if _, ok := <-block.Ch; ok {
		t.Error("block subscriber channel should be closed after mux Close")
	}
}
