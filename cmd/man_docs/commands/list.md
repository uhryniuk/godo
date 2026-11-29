# list / ls / ps — show jobs

    godo list            # table: ID NAME STATE PID UPTIME EXIT WHEN
    godo ls              # same (alias)
    godo list --all      # include every finished job (default: 20 newest)
    godo list --metrics  # add CPU% and MEM columns (live jobs, 2s samples)
    godo list -o json    # full records for scripting

JSON extras per job: `blocked_on` (service dependency waiting), `fail_streak`,
`restarts_exhausted` (restart budget hit — `godo restart <name>` clears it),
`dropped_bytes` (viewer loss; the on-disk log is always complete), and top-level
`attached` + `metrics` maps.

States: pending → running → paused → completed | failed | cancelled.
A scheduled job is `pending` with a WHEN time; a dependent service is
`pending` with `blocked_on: <dep>` (see service.md).
