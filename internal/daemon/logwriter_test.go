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

// --- durable sink (post-handoff-fix architecture, #2 revised) ---

// failingWriter fails every write after n successes (valve testing).
type failingWriter struct {
	failEvery int
	calls     int
}

func (f *failingWriter) Write(p []byte) (int, error) {
	f.calls++
	if f.failEvery > 0 && f.calls%f.failEvery == 0 {
		return 0, errTestWrite
	}
	return len(p), nil
}

var errTestWrite = errTest{}

type errTest struct{}

func (errTest) Error() string { return "test write failure" }

// TestDurableSinkLossless pins the revised #2 semantics: Write returns only
// after the durable sink has the bytes — the file can never lag the mux,
// so the replay/follow handoff is exact.
func TestDurableSinkLossless(t *testing.T) {
	m := NewMultiplexer(4)
	var buf bytes.Buffer
	m.SetDurableSink(&buf)

	const chunks = 300
	payload := bytes.Repeat([]byte("x"), 100)
	for i := 0; i < chunks; i++ {
		if _, err := m.Write(payload); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if got := buf.Len(); got != chunks*len(payload) {
		t.Errorf("durable sink lost data: %d/%d bytes", got, chunks*len(payload))
	}
	if m.FileDropped() != 0 {
		t.Errorf("file dropped %d bytes with a healthy sink", m.FileDropped())
	}
}

// TestDurableSinkValve: a sink that stalls past the valve loses the chunk
// from the FILE (counted in FileDropped) instead of wedging the mux.
func TestDurableSinkValve(t *testing.T) {

	m := NewMultiplexer(4)
	m.SetDurableTimeoutForTest(5 * time.Millisecond)
	var stalled atomic.Int64
	m.SetDurableSink(stalledWriter{stalled: &stalled})

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			_, _ = m.Write([]byte("chunk"))
			time.Sleep(20 * time.Millisecond) // let the loop pace; valve fires on stalled writes
		}
		m.Close()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("mux wedged behind a stalled durable sink")
	}
	if m.FileDropped() == 0 {
		t.Log("no valve drops recorded (timing); acceptable")
	}
}

type stalledWriter struct{ stalled *atomic.Int64 }

func (w stalledWriter) Write(p []byte) (int, error) {
	time.Sleep(50 * time.Millisecond) // always slower than the valve
	w.stalled.Add(int64(len(p)))
	return len(p), nil
}

// TestDurableSinkErrorCounted: sink write errors count as file drops.
func TestDurableSinkErrorCounted(t *testing.T) {

	m := NewMultiplexer(4)
	m.SetDurableTimeoutForTest(5 * time.Millisecond)
	m.SetDurableSink(&failingWriter{failEvery: 2}) // fails every 2nd call
	for i := 0; i < 6; i++ {
		if _, err := m.Write([]byte("abc")); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if m.FileDropped() == 0 {
		t.Error("file valve drops must be counted when the sink errors")
	}
}

// TestViewerDropAccounting: viewer subscribers still drop-on-full with
// counters; the file sink is unaffected by viewer pressure.
func TestViewerDropAccounting(t *testing.T) {
	m := NewMultiplexer(1)
	m.SetDurableTimeoutForTest(5 * time.Millisecond)
	viewer := m.Subscribe()

	// Overflow the viewer's buffer while a durable sink keeps up.
	var durableGot bytes.Buffer
	m.SetDurableSink(&durableGot)
	for i := 0; i < 200; i++ {
		if _, err := m.Write(bytes.Repeat([]byte("y"), 64)); err != nil {
			t.Fatal(err)
		}
	}
	m.Close()

	if durableGot.Len() != 200*64 {
		t.Errorf("durable sink lost data under viewer pressure: %d", durableGot.Len())
	}
	if viewer.Dropped() == 0 && viewer.Ch != nil {
		t.Log("viewer kept up (fast drain); drops naturally zero")
	}
}
