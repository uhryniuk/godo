# queue — named concurrency domains

`godo queue ls|pause|resume` — control how many jobs in a domain run at once.

## The model

Queues are defined in `~/.godo/config.toml`:

    [queues.builds]
    max_parallel = 2      # concurrently RUNNING jobs (paused jobs hold slots)

Submit into a queue with any of:

    godo --queue builds -- make all        # bare form
    godo run --queue builds -- make all    # explicit run
    godo --queue builds --priority 5 -- make hotfix   # jump the line

Jobs without `--queue` are untouched — they start immediately, exactly as
before. Queues are opt-in per job.

## Drain order

FIFO by submit order. `--priority N` (higher first, default 0) jumps ahead
of earlier submissions with lower priority. Equal priority = FIFO.

A paused (SIGSTOP) job **holds its slot** — it is resident even though
frozen. Slot = admitted job, released only at terminal exit.

## Commands

    godo queue ls              # table: QUEUE RUNNING WAITING CAP STATE
    godo queue pause builds    # stop draining; new submits park
    godo queue resume builds   # drain again, fills slots immediately

Pause is runtime state: it resets when the daemon restarts (definitions
themselves are config-static for the daemon's lifetime).

## Lifecycle facts

- A queued job shows state `queued` in `godo list`; it has no PID yet.
- `godo stop <queued-id>` cancels the line entry (no process is killed).
- `godo restart <queued-id>` re-submits through the queue.
- `godo send` / `godo attach` on a queued job report its line position.
- A crash restart re-enqueues at the queue TAIL (ad-hoc jobs). Services
  bypass the queue on restart — their daemon comes back immediately.
- Waiting lines survive daemon restarts (order preserved via persisted
  submit sequence). A job whose queue vanished from config starts
  immediately on boot (fail open — dead config never silently holds work).

## Services + cron

Service specs accept `queue = "name"` (see
[../config/queues.md](../config/queues.md)). Cron fires enqueue into the
service's queue — the overlap funnel: a backup service on
`max_parallel = 1` firing every 15m SKIPS ticks while a backup runs,
instead of stacking concurrent backups.
