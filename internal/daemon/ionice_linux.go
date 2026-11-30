//go:build linux

package daemon

import (
	"fmt"
	"golang.org/x/sys/unix"
)

// ionice plumbing (#63): ioprio_set(2), best-effort classes 1-3, no CGO.
// Spec forms: "level" (best-effort class assumed) or "class:level",
// e.g. "4" or "2:4". Children inherit ioprio from the leader, so setting
// it once at start covers the whole job tree.
//
// ioprio value layout: class << IOPRIO_CLASS_SHIFT (13) | level.
// Classes: 0 none, 1 realtime, 2 best-effort, 3 idle. Best-effort level
// 0-7 (lower = more priority); realtime requires CAP_SYS_NICE.

const (
	ioprioClassShift = 13
	ioprioWhoProcess = 1 // IOPRIO_WHO_PROCESS
)

// parseIOnice converts "--ionice" spec into the raw ioprio_set value.
func parseIOnice(spec string) (uintptr, error) {
	var class, level int
	if _, err := fmt.Sscanf(spec, "%d:%d", &class, &level); err != nil {
		// plain number = best-effort level
		if _, err := fmt.Sscanf(spec, "%d", &level); err != nil {
			return 0, fmt.Errorf("invalid ionice %q: want \"level\" or \"class:level\"", spec)
		}
		class = 2 // IOPRIO_CLASS_BE
	}
	if class < 1 || class > 3 {
		return 0, fmt.Errorf("invalid ionice class %d: want 1 (rt), 2 (be), 3 (idle)", class)
	}
	if class == 2 && (level < 0 || level > 7) {
		return 0, fmt.Errorf("invalid ionice level %d: best-effort wants 0-7", level)
	}
	return uintptr(class<<ioprioClassShift | level), nil
}

// applyIOnice sets the job leader's I/O priority after start. Failures
// are surfaced to the caller (logged, never fatal — same posture as
// setpriority).
func applyIOnice(pid int, spec string) error {
	val, err := parseIOnice(spec)
	if err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(pid), val); errno != 0 {
		return fmt.Errorf("ioprio_set pid=%d val=%d: %v", pid, val, errno)
	}
	return nil
}

// queryIOnice reads back a pid's ioprio (verification in tests).
func queryIOnice(pid int) (int, int, error) {
	res, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, ioprioWhoProcess, uintptr(pid), 0)
	if errno != 0 {
		return 0, 0, errno
	}
	class := int(uintptr(res) >> ioprioClassShift)
	level := int(uintptr(res) & ((1 << ioprioClassShift) - 1))
	return class, level, nil
}
