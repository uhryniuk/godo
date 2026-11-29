package job

import (
	"strings"
	"sync"
	"testing"
)

// TestGenerateHashNoCollisionsUnderRapidIdenticalAdds pins the macOS
// clock-granularity bug: 200 same-command adds must all get distinct
// hashes (previously two same-tick adds could produce identical input and
// overwrite each other in the registry map).
func TestGenerateHashNoCollisionsUnderRapidIdenticalAdds(t *testing.T) {
	const n = 200
	seen := make(map[string]bool, n)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j := New("cmd", []string{"-n", "x"})
			mu.Lock()
			defer mu.Unlock()
			if seen[j.Hash] {
				t.Errorf("duplicate hash: %s", j.Hash)
			}
			seen[j.Hash] = true
		}()
	}
	wg.Wait()
	if len(seen) != n {
		t.Errorf("got %d distinct hashes, want %d", len(seen), n)
	}
}

// TestGenerateHashStableShape: hashes stay 64-char lowercase hex (state
// dir naming + orphan sweep regex depend on it, #7).
func TestGenerateHashStableShape(t *testing.T) {
	h := generateHash("cmd", nil)
	if len(h) != 64 || strings.ToLower(h) != h {
		t.Errorf("hash should be 64-char lowercase hex, got %q", h)
	}
}
