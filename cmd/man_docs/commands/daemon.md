# daemon — manage the supervisor itself

    godo daemon status      # PID, uptime, protocol, daemon + CLI builds
    godo daemon shutdown    # stop daemon + all jobs (also: godo shutdown)
    godo daemon upgrade     # stop daemon so the next call spawns the new binary
    godo daemon run --fg    # foreground supervisor (debug)

- Auto-spawn: any godo command starts the daemon if it's not running
  (flock-guarded, exactly one).
- Jobs do NOT survive daemon shutdown/restart yet (live upgrade is a v2
  design; see docs/ROADMAP_V2.md §8).
- CLI/daemon build mismatch prints a notice — `daemon upgrade --yes`
  swaps it.
