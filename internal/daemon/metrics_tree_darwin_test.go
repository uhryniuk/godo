//go:build darwin

package daemon

import "testing"

// TestPsTreeSampleDarwin pins the macOS tree parser (#62): per-group
// sums, leader pgid resolution, garbage tolerance, dead leaders skipped.
func TestPsTreeSampleDarwin(t *testing.T) {
	out := "" +
		"  100     100   1.5  5120\n" + // leader A (own group 100)
		"  101     100   2.5  1024\n" + // A's child
		"  200     200   4.0 40960\n" + // leader B
		"  300     300   9.0     8\n" + // unrelated job
		"\ngarbage row\n"
	got, err := psTreeSampleDarwin(out, []int{100, 200, 999})
	if err != nil {
		t.Fatal(err)
	}
	a := got[100]
	if a.CPUPercent != 4.0 || a.RSSKB != 6144 { // 1.5+2.5, 5120+1024
		t.Errorf("tree A: %+v", a)
	}
	if b := got[200]; b.CPUPercent != 4.0 || b.RSSKB != 40960 {
		t.Errorf("tree B: %+v", b)
	}
	if _, ok := got[999]; ok {
		t.Error("dead leader (999) should be skipped, not zero-reported")
	}
	if _, ok := got[300]; ok {
		t.Error("non-leader pid must not appear as its own tree")
	}
}
