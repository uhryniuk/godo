# Spike #67: tableflip PTY-master fd passing on darwin — **GO**

**Date:** 2026-11-30 · **Branch:** `spike/67-tableflip-pty` (throwaway)
**Runs:** 3/3 clean passes, `go run spike_main.go`

## The question
Does a PTY **master** fd survive a tableflip upgrade handoff on macOS
(SCM_RIGHTS via `Fds.AddFile`/`Fds.File`), with the child — holding the
slave via Setsid+Setctty, exactly godo's runner setup — completely
unaware: same pid, I/O flowing before and after?

## Result: YES. All pass criteria met, every run.

| Criterion | Evidence |
|---|---|
| P1 gen1 baseline roundtrip | `"hello-from-gen-1"` echoed |
| P2 master arrives in gen2 | `master-fd=3` → `inherited-master-fd=7` (SCM_RIGHTS dup, not a reopen) |
| P3 **I/O flows across handoff** | `"hello-from-gen-2"` echoed through the *passed* master |
| P4 **child pid unchanged** | childpid identical across gens (96672 / 96684 / 96696), pid-file diff clean, no `CHILD-PID-CHANGED` |
| P5 gen1 exits cleanly | `upg.Exit()` fires, no fd leaks pinning it |

## Why it works (mechanism)
- The master is an ordinary file descriptor; SCM_RIGHTS duplication is
  a kernel fd-table operation. The PTY pair doesn't care who holds the
  master — the slave's line discipline keeps flowing.
- tableflip v1.2.3 ships `Fds.AddFile(name, *os.File)` /
  `Fds.File(name)` for exactly this — no forking of the library needed.
- The old process exits only after `Ready()`; `Exit()` semantics keep
  one live daemon at all times.

## What this de-risks for the real build (#67 Phase 2)
1. **`godo daemon upgrade --live` is viable on darwin** — the hardest
   platform (no /proc, quirky ptys) passes. Linux will follow the same
   path (SCM_RIGHTS is older/boring there).
2. Streams (attach / logs -f) still need the planned UX: clean EOF +
   "daemon upgraded — reconnect" banner + #20 steal reattach. The spike
   did NOT carry stream sockets — but those are plain unix listeners,
   tableflip's native case (README examples).
3. Repeated handoffs are the same mechanism per generation; accumulated
   risk lives in godo's fd bookkeeping (label each PTY master by job
   hash), not in the kernel.

## Open items for Phase 2 (the 1–2 week build)
- fd table: listener + one labeled PTY master per running job
  (`upg.AddFile("pty:"+hash, master)`)
- runner re-bind: `runningProc.ptmx` swaps to the inherited fd
- in-flight output bytes: mux durable sink is synchronous (#76) so the
  file never lags; the NEW daemon replays from disk — no output lost
  across upgrade by construction
- registry save timing vs handoff (jobs must be persisted pre-exit)
- upgrade tests + automatic fallback to stop-and-restart on any error

## Verdict
**GO.** File Phase 2 as the full `daemon upgrade --live` ticket.
