//go:build !linux

package daemon

// ionice plumbing (#63) is Linux-only (ioprio_set(2)). On macOS the
// --ionice flag is accepted and ignored: accepted so service specs and
// shared command lines stay portable; documented no-op.

func applyIOnice(pid int, spec string) error { return nil }
