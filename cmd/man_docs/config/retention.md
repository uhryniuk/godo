# retention & pruning

    [retention]
    max_jobs = 0            # finished jobs kept (0 = unlimited)
    max_age_days = 0        # finished jobs older than this go
    cron_keep = 0           # cron-fired entries kept (0 = default 500)
    cron_max_age_days = 0   # cron entries older than this go (0 = default 14)

    godo prune              # dry run: shows what would go
    godo prune --apply      # execute

Running/paused/pending jobs are never touched. Orphaned log dirs (no
registry entry) sweep at boot. `godo list` shows live jobs + 20 newest
finished; `godo list --all` shows everything.
