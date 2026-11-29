# godo v2 — design doc & implementation plan

Status: **DESIGN — nothing here is scheduled.** Every item ships only after the
v1.5.0 dogfooding window produces feedback that prioritizes it. Quick wins
flagged `v1.6-candidate` are small enough to ship without a decision; the rest
are gated.

This document is the single source of truth for what v2 contains, the prior
art each design leans on, the open decisions, and the build order. Tickets in
the tracker reference these section numbers.

---

## 1. Log rotation (`v1.6-candidate`)

**Problem.** `output.log` grows without bound for long-lived jobs. Retention
(#7) caps the number of *jobs*; nothing caps the *size of one job's log*.

**Prior art.** [natefinch/lumberjack](https://github.com/natefinch/lumberjack) —
the standard Go rotation writer: `io.WriteCloser` with `MaxSize` (MiB),
`MaxBackups`, `MaxAge`, `Compress`; rotates to time-stamped backup files;
explicitly assumes a single writer process (true for us: only the daemon's
log-writer goroutine touches the file). Hand-rolling rotation would re-implement
exactly this; using the library is the decision.

**Design.**
- The per-job `output.log` becomes a `*lumberjack.Logger` configured from
  `config.toml`:

  ```toml
  [log]
  max_mb     = 50    # rotate when output.log exceeds this
  max_files  = 5     # keep output.log + 4 numbered/timestamped segments
  compress   = false # gzip old segments
  ```

- The log-writer goroutine (block-policy subscriber, #2) writes to the
  lumberjack logger instead of a raw file. Backpressure semantics are
  unchanged — rotation happens inside the writer, and `Writes` to a rotating
  file are still sequential.
- **Reading**: `godo logs`, `logs -f`, and attach replay must read segments in
  order. Segments sort by filename timestamp; a `logSegments(logDir)` helper
  returns the ordered list (active file last) and every reader (one-shot
  stream, follow replay, `--tail`, readiness scan #14) iterates segments via
  that helper. This is the main code touch: today all readers assume one file.
- Retention interplay (#7): orphan sweep pattern-matches `output.log*` in each
  job dir, not just `output.log`.
- Old configs (no `[log]` section) keep today's behavior: one file, no
  rotation. Rotation is opt-in until dogfooding says otherwise.

**Tradeoffs / decisions.**
- Time-stamped vs numbered segment names: lumberjack is time-based — accepted
  (sorting is deterministic; humans read them fine).
- `godo logs --tail N` across segments: read newest segment backwards first,
  older segments only if N isn't satisfied. Implement with the existing
  backward-reading tail helper from #21.
- Sizing: **1–2 days** (writer swap, segment helper, reader changes, tests:
  rotation boundary, reassembly order, tail-across-segments, retention
  interplay).

**Dependencies.** None. Independent of everything else in this doc.

---

## 2. Distribution: Homebrew tap + shell completions (`v1.6-candidate`)

**Problem.** Install is `go install` (needs a toolchain) or manual artifact
download from a release page.

**Prior art.** goreleaser has first-class `brews:` support — on each release it
commits a formula (with the sha256 of every archive) to a tap repo. Cobra
generates completions for all shells via `GenZshCompletion()` etc.

**Design.**
- Create `github.com/uhryniuk/homebrew-tap`; add to `.goreleaser.yaml`:

  ```yaml
  brews:
    - tap: { owner: uhryniuk, name: homebrew-tap }
      description: "Process supervisor for agents and humans"
      homepage: "https://github.com/uhryniuk/godo"
      install: bin.install "godo"
      completions: [bash, zsh, fish]   # ships completions with the formula
  ```

- goreleaser injects `bash/zsh/fish` completion generation into the formula
  automatically when `completions:` is set (it runs the binary's completion
  command post-install) — cobra exposes this for free.
- README install section gains `brew install uhryniuk/tap/godo` as option #1.

**Tradeoffs / decisions.**
- The tap is a separate public repo Dylan must create once (only manual step).
- Completions also available at runtime: `godo completion zsh` (cobra default)
  — document in README.

**Dependencies.** None. Sizing: **half a day** including the tap repo.

---

## 3. Metrics: process-group aggregation (`v1.6-candidate`)

**Problem.** #17 samples the job's leader pid only. A job like
`npm run dev` shows npm's RSS while the actual work happens in children.

**Prior art.** systemd aggregates cgroup-wide. Without cgroups (we don't
require root/delegation), the portable approach is walking `/proc/<pid>/task/
<pid>/children` recursively on Linux; on macOS, `pgrep -P` recursion or
`proc_pidinfo`. ps's `%cpu` for a session leader does NOT include children.

**Design.**
- Sampler input stays pid-keyed; before sampling, expand each job's leader
  pid to its **process tree**: Linux reads `/proc/*/stat` ppid fields once per
  tick (single pass over `/proc` builds a pid→ppid map, then a DFS from the
  leader collects descendants — O(procs), no per-child execs). macOS: one
  `pgrep -g <pgid>` (the job's process group from Setsid is exactly the tree)
  — cheaper and group-exact.
- Metric semantics: `CPU%` = sum over tree; `RSS` = sum (double-counting
  shared pages accepted and documented — same as htop's tree mode).
- Aggregated trees with `GODO_*` env unchanged; `list --metrics` gains no new
  columns.

**Tradeoffs / decisions.**
- Dead children between ticks are lost (same as today) — acceptable.
- macOS `pgrep -g` counts the whole group; children that change groups escape
  (rare; documented).

**Dependencies.** None. Sizing: **1 day** including synthetic-tree tests
(spawn known child trees and assert sums).

---

## 4. ionice: real plumbing (`v1.6-candidate`, Linux-only)

**Problem.** `--ionice` is parsed and documented as a no-op.

**Prior art.** `ionice(1)` wraps `ioprio_set(2)`. golang.org/x/sys/unix
exposes Linux raw-syscall helpers; if `unix.IoprioSet` isn't available in the
pinned x/sys version, call `unix.Syscall(unix.SYS_IOPRIO_SET, ...)` directly —
no CGO either way (release stays CGO_ENABLED=0).

**Design.**
- At job start (after `Setpriority`), if `IOnice` is set:
  `ioprio_set(IOPRIO_WHO_PROCESS, pid, class<<13 | level)` where class/level
  parse from the existing flag (`--ionice 2:4` = class 2 (best-effort), level
  4; plain number = best-effort level).
- Best-effort only (classes 1–3); idle class (3) documented as "may starve".
- macOS: flag stays accepted-and-ignored (documented; macOS has no ionice).

**Dependencies.** None. Sizing: **half a day** with a syscall smoke test
 Linux CI.

---

## 5. Queue semantics (#18) — `v2, decision-gated`

**Problem.** Today every job starts immediately: 50 `godo rsync` invocations
run 50 concurrent rsyncs. pueue's core model — named queues with per-group
parallelism limits and pauseable groups — is the biggest missing primitive.

**Prior art.** pueue (groups, max_parallel, pauseable groups, priorities);
task-spooler (single sequential queue, `-S` slots); GNU parallel (job slots);
Slurm (far heavier than our needs).

**Design.** (full sketch in #18 — the parts that matter here)
- New job state `queued`; named queues in config with `max_parallel`; a
  scheduler assigns slots FIFO (`--priority` escape hatch) as running jobs
  exit; `godo queue ls|pause|resume`; groups pauseable as a unit.
- Persisted across daemon restart (queued jobs restore in order).
- Interactions decided in the ticket: cron enqueues into the service's queue;
  backoff stays per-job; a paused (SIGSTOP) job holds its slot.
- The state machine, scheduler, and queue RPCs are additive — attach/logs/
  send/attach-steal (#19/#20) untouched.

**Open decisions (needed before build).**
1. Do services participate in queues, or queues are ad-hoc-only? (Recommend:
   both — cron fires enqueue into the service's queue; free overlap control.)
2. Restart policy re-entry: respawn re-enters queue tail (ad-hoc) vs immediate
   (services)? (Recommend: tail for ad-hoc, immediate for services.)

**Dependencies.** Dogfood feedback that concurrent-start pain is real.
Sizing: **~1 week** (scheduler + state machine + RPCs + CLI + tests).

---

## 6. `godo pipe A B` — live job-to-job piping (`v2, decision-gated`)

**Problem.** Two jobs can't be wired together live: `A | B` dies with the
shell; `godo` jobs are independent.

**Prior art.** tmux `pipe-pane` (per-pane, shell-less), socat (processes but
not job-managed). The architecture has been ready since v1: the output
`Multiplexer` already fans one stream to N subscribers, and the `InputMerger`
accepts N input sources (`send` #19 uses one, attach uses one).

**Design.**
- `godo pipe A B` = register A's output multiplexer as a **new input source on
  B's InputMerger** (exactly the `send` path, but streaming): the daemon-side
  pump goroutine copies A-sub → B-source. `unpipe A B` (or `pipe --rm`) tears
  it down.
- **Cycle detection**: the pipe graph is a DAG over job hashes; refuse edges
  that close a cycle (DFS at pipe time — cheap, graphs are tiny).
- Persistence: pipes recorded in registry (`PipedFrom`/`PipedTo` job fields
  exist since v1); on daemon restart, re-arm pipes whose both endpoints
  exist. An endpoint that exits closes the pipe (EOF semantics) and the other
  side sees natural EOF.
- Backpressure: the pump uses the mux's block/drop policies — a pipe is a
  Block subscriber on the source and a normal Send on the sink, so a slow B
  backpressures A (no silent loss), matching the #2 semantics.
- `godo ps` gains a PIPES column (A→B edges).

**Open decisions.** Multi-sink (`pipe A B C` fans out)? (Recommend: v1 single
sink; fan-out is sugar later.)

**Dependencies.** Dogfood feedback. Sizing: **~3 days** (pump, cycle check,
persistence, unpiping, tests incl. restart re-arm).

---

## 7. Remote frontend — TCP + TLS + shared secret (`v2, decision-gated`)

**Problem.** The daemon listens on a local Unix socket only. Checking on jobs
from another machine (or letting a remote agent drive a server's godo) means
SSH-ing in first.

**Prior art.** pueue's remote mode is the closest match: daemon serves TLS
(self-signed cert generated at first start) with **shared-secret auth**;
the client **pins the daemon cert** (refuses unknown servers) and requires the
secret file copied to the client. Plus the escape hatch: keep the unix socket
and use SSH port/socket forwarding. process-compose validates a simpler
token (`PC_API_TOKEN`) for its REST API.

**Design.**
- The **wire protocol does not change** — frames are length-prefixed JSON
  over any `io.ReadWriteCloser`. The remote frontend is a transport swap:
  daemon optionally listens on TCP+TLS (in addition to the unix socket);
  client config gains `remote = { host, port, cert, secret }` and dials TLS
  with cert pinning + secret handshake as the first frame.
- Streams (attach, logs -f, logs-stream, send) work unchanged — same frames.
- The unix socket remains the default and always-on local path (permissions
  story unchanged). Remote is explicit opt-in.
- Security stance: pueue-style TLS + shared secret first; document SSH
  forwarding as the zero-config alternative; a full token/ACL model is
  explicitly out of scope until someone needs multi-user.

**Open decisions.**
1. Config surface: named remotes (`godo --remote prod list`) vs env var?
   (Recommend: config + `-R` flag shorthand.)
2. Attach across WAN: resize/input latency is fine, but the detach sequence
   over TLS needs the same byte-stream semantics — no change expected.

**Dependencies.** Dogfood feedback (is remote actually wanted, or is SSH
forwarding enough?). Sizing: **~1 week** (TLS listener, client dialer, secret
handshake, cert generation, config, tests over loopback).

---

## 8. Live upgrade — preserve running jobs across binary swaps (`v2, spike-gated`)

**Problem.** `godo daemon upgrade` kills every job. The single worst remaining
moment in the product.

**Prior art.** [cloudflare/tableflip](https://github.com/cloudflare/tableflip)
— graceful restarts via fork+exec with **SCM_RIGHTS fd passing**; works on
Linux **and macOS**; guarantees no old code survives, grace periods for init,
crash-safety mid-upgrade, single concurrent upgrade. Crucially, it supports
passing *arbitrary extra fds* to the new process.

**Design.**
- The insight that makes this tractable: **children hold the PTY slave side**.
  If the PTY *master* fd moves from the old daemon process to the new one
  (via `tableflip`'s fd table), children never notice — no SIGHUP, no EOF,
  output keeps flowing. Same for the registry (already on disk) and the
  listener (tableflip's first-class support).
- Upgrade flow: `godo daemon upgrade --live` → old daemon forks the new
  binary → passes: listener fd, one PTY-master fd per running job (labeled by
  job hash), metrics/dependency loop state (rebuilt from registry) → new
  daemon takes over: re-binds runners to the passed PTY masters, re-subscribes
  muxes (viewers get a brief gap + reconnect), writes a "upgraded" marker →
  old process exits. `--live` failing at any step falls back to today's
  stop-and-restart path.
- In-flight streams (attach, logs -f, send pipes) get a clean EOF + a
  "daemon upgraded — reconnect" banner; the #20 steal path makes re-attaching
  painless. Streams are the accepted casualty; *jobs* are the invariant.
- The mux/merger objects are rebuilt in the new daemon and re-wired to the
  passed master fds; the log-writer subscribers reopen the same files in
  append mode (in-flight bytes buffered in the old daemon's final writes are
  flushed before exit).

**Open decisions / risks.**
- fd count: one PTY master per running job — fine for our scale (dozens).
- tableflip pinned as a dependency (mature, Cloudflare-maintained) — accepted.
- A **spike** (1–2 days, throwaway branch) proves the PTY-master fd passing
  across tableflip on macOS before committing to the full build. This is the
  gate: if fd-passing a PTY master proves flaky on darwin, the fallback
  design is the architectural split (a tiny `godo-keeper` process owns PTYs;
  the daemon becomes swappable) — a much bigger v2 project, decided by the
  spike result.

**Dependencies.** Spike green. Sizing: spike 1–2 days; full build **~1–2
weeks** (fd table, runner re-binding, stream-handoff UX, upgrade tests).

---

## 9.5. `godo man` — embedded agent docs (SHIPPED v1.6.0-rc, #71)

**Problem.** Agents learn tools by reading files — but godo's docs lived in
a repo the agent doesn't have, and `--help` is a flag dump, not teaching
material.

**Prior art.** [llms.txt](https://llmstxt.org) — curated markdown index at a
predictable location, purpose-built for LLM readers; [agents.md](https://agents.md)
— "a README for agents: a dedicated, predictable place for context";
cobra's `doc` package generates per-command markdown (but as flag dumps,
not curated teaching docs — generation complements, never replaces,
curation).

**Design (shipped).**
- Curated markdown tree embedded via `go:embed` (`cmd/man_docs/`):
  top `INDEX.md` (what godo is, mental model, 5-command quickstart, doc
  map), `commands/` (one short file per command group + INDEX), `config/`
  (environment/hooks/retention + INDEX), `guides/` (agent-workflow,
  recipes + INDEX). INDEX-per-directory = progressive disclosure: agents
  read only what they need.
- `godo man [topic]` prints from the embedded tree (topics are file
  basenames; `--list` enumerates; unknown topics error with the list).
- **Materialization**: every daemon boot writes the tree to
  `~/.godo/docs/` (idempotent: create-missing, overwrite-changed), so
  agents read files directly from disk without executing godo — the
  llms.txt pattern applied to a CLI daemon. `godo man --sync` does the
  same from the CLI.
- Config `docs` dir derives from the config dir (same rule as services).

**Sizing.** ~1 day incl. tests (shipped: materialize e2e test, topic
resolution, config parse regression for all knobs — added after discovering
the #55-era config wiring gap for hooks).

---

## 9.6. v2.0: remove deprecated aliases (completes RFC #13)

**Problem.** `services/load/template/reload/shutdown/upgrade` exist as hidden
deprecated aliases (notice on stderr). v1.5's `service`/`daemon` families
replaced them.

**Design.** Delete the alias commands + their notice code; help output
shrinks; the RFC's migration contract (one release with both surfaces → one
minor with notices → removal at v2.0) completes. The `svc`/`svcs` aliases on
`service ls` may be kept at operator discretion.

**Dependencies.** v2.0 release + dogfood confirmation that nobody depends on
the old spellings. Sizing: **2 hours**.

---

## Implementation plan

| Phase | Items | Gate |
|---|---|---|
| **v1.6** (can ship without decisions) | §1 rotation, §2 tap+completions, §3 tree metrics, §4 ionice | none — all small, independent |
| **v2 spike** | §8 live-upgrade spike (tableflip + PTY fd passing on darwin) | spike report go/no-go |
| **v2** | §5 queues, §6 pipe, §7 remote | dogfood feedback + scope decision per item |
| **v2.0** | §9 alias removal | release |

Dependency notes: §6 pipe and §7 remote both touch the wire/transport layer —
sequence them (pipe first, it's daemon-internal). §5 queues touches the state
machine — land before or after §6/§7 but not concurrently. §1–§4 are fully
independent of everything.

## Ticket index

| Tracker | Design section | Gate |
|---|---|---|
| #60 | §1 log rotation | v1.6-candidate |
| #61 | §2 tap + completions | v1.6-candidate |
| #62 | §3 tree metrics | v1.6-candidate |
| #63 | §4 ionice | v1.6-candidate |
| #64 | §5 queues | v2 decision (ref #18) |
| #65 | §6 pipe | v2 decision |
| #66 | §7 remote | v2 decision |
| #67 | §8 live upgrade + spike | spike |
| #68 | §9 alias removal | v2.0 |
| #71 | §9.5 man + embedded agent docs | **SHIPPED v1.6.0-rc** |
