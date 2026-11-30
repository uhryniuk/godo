# Queues config — [queues.NAME]

Queues are named concurrency domains (#64). Define them once, opt jobs in
with `--queue` (ad-hoc) or `queue = "name"` (service specs). Jobs without
a queue are untouched: they start immediately, byte-for-byte v1.7 behavior.

    # ~/.godo/config.toml
    [queues.builds]
    max_parallel = 2

    [queues.deploys]
    max_parallel = 1

Rules:

- `max_parallel` <= 0 resolves to 1 (a queue exists because you want
  control; unlimited = don't queue).
- Unknown queue names are rejected at submit (`--queue typo` fails fast;
  a service spec with a bad queue fails at start with a clear error).
- Definitions are read at daemon boot and stay fixed for its lifetime.
  Pause/resume (`godo queue pause|resume`) is runtime state and resets
  on restart.
- Waiting lines persist: a daemon restart restores queued jobs in submit
  order, respecting priority.
- A queue deleted from config while jobs still wait: those jobs start
  immediately on next boot (fail open toward running).

Service-side knob: `queue = "name"` in `~/.godo/services/*.toml`. Cron
fires for that service enqueue into the queue — max_parallel=1 on a
cron'd service = tick-skip semantics (no concurrent stacking).

Related: [commands/queue.md](../commands/queue.md).
