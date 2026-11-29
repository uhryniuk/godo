# ROADMAP — current state & pickup guide

**Last updated:** 2026-11-29 · **Current release:** [v1.5.0](https://github.com/uhryniuk/godo/releases/tag/v1.5.0) · **main:** all 31 cycle PRs merged, CI green, `-race` clean

This file is the *pickup guide* — read it and you know exactly where the
project stands and what to do next. The full designs live in
[docs/ROADMAP_V2.md](docs/ROADMAP_V2.md). The execution ledger (every PR of
the Nov 2026 cycle, phase by phase) is in
[issue #23](https://github.com/uhryniuk/godo/issues/23).

---

## Where things stand

**v1.5.0 shipped (Nov 29, 2026).** The entire Nov cycle landed: every audit
bug fixed with regression tests (issues #1–#22), pre-submit CI (tidy +
golangci-lint + actionlint, releases gated on tests), and three feature
waves:

- **Hardening** — lossless logs, restart backoff, rm-guards, name suffixing,
  restart-race fix, retention/prune, env-copy-at-add, attach replay cap
- **Agent loop** — `godo send` (stdin, no TTY), attach shared/steal,
  `godo wait --until` readiness, `--delay/--at` scheduling,
  [docs/AGENT_WORKFLOW.md](docs/AGENT_WORKFLOW.md) with an executable verifier
- **Phase 3** — service/daemon noun families, universal `godo start`
  (re-runs finished jobs), exit hooks, CPU/RSS metrics,
  `depends_on` + health + `service up/down`

The old top-level spellings (`services/load/template/reload/shutdown/
upgrade`) still work as hidden deprecated aliases — removal scheduled for
v2.0.

## What's next (in order)

1. **Dogfood v1.5.0.** Run real background work through it — especially the
   agent loop (`send`/`wait --until`/`attach --steal`). Feedback from actual
   use is the gate for everything below.
2. **v1.6 candidates** — small, decision-free, shippable anytime. Tickets
   #60 (log rotation via lumberjack), #61 (Homebrew tap + completions),
   #62 (process-tree metrics), #63 (real ionice). Pick any subset.
3. **v2 spike** — #67: prove PTY-master fd passing through tableflip on
   darwin (1–2 days, throwaway branch). Go/no-go for live upgrade.
4. **v2 bets** — need a scope decision each: #64 queues, #65 pipe, #66
   remote frontend. Sequencing: pipe before remote; queues not concurrent
   with either.
5. **v2.0** — remove deprecated aliases (#68), completing the RFC #13
   migration.

Full designs (problem/prior-art/design/tradeoffs/sizing for all nine items):
[docs/ROADMAP_V2.md](docs/ROADMAP_V2.md) §1–§9.

## Decisions still needed

| Decision | Ticket | Recommendation (from design phase) |
|---|---|---|
| Queues: services participate? | #64 | Both — cron enqueues into the service's queue |
| Queues: respawn re-entry | #64 | Tail for ad-hoc, immediate for services |
| Pipe: multi-sink fan-out? | #65 | Single sink first |
| Remote: named remotes vs env var | #66 | Config + `-R` shorthand |
| Live upgrade: spike result | #67 | If darwin fd-passing flaky → `godo-keeper` split (bigger project) |

## Known leftovers / debt

- `.zshrc` in the dotfiles repo has a literal secret pushed to GitHub —
  rotate + move to an untracked env file (operator action)
- Metrics count the job's leader pid only — process-tree aggregation is
  #62
- TUI log viewer buffers whole files (readers paginate; TUI doesn't yet)
- macOS `ps`-state reads proved unreliable on CI runners — pause/resume
  tests are behavioral (output quiescence) by design
- Deprecated aliases' removal is the v2.0 breaking change; nothing else in
  the pipeline is breaking

## Engineering notes for the next session

- Every command with real logic has pinned regression tests; `go test -race
  ./...` must stay green (CI enforces on both OSes)
- Pure functions live untagged (`psSample`, `procSampleLinux`) — OS IO lives
  in `//go:build darwin|linux` files. Keep it that way or linux test
  typechecks break
- Pre-1.1 daemons/CLIs mixed environments are handled by explicit fallbacks
  (see `client.Logs`, `logsLegacy`) — don't remove them until v2.0
- The `blocked_on` / `WHEN` / `attached` fields in `ListResponse` are
  additive; keep wire changes additive until v2.0
- `docs/verify_agent_workflow.sh` must stay exit-0 — it *is* the docs
