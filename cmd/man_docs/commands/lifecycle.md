# lifecycle — stop, restart, pause, resume, rm

Targets accept a name or id prefix everywhere.

    godo stop web        # SIGTERM the process group; state → cancelled
    godo restart web     # stop (TERM→3s→KILL), then start with the same spec
    godo pause web       # SIGSTOP: process frozen, holds memory/ports
    godo resume web      # SIGCONT
    godo rm web          # delete entry + log dir (finished jobs only)
    godo rm --force web  # stop a running/paused job first, then remove

Notes:
- stop sends SIGCONT before SIGTERM so paused jobs still receive it.
- restart waits for real exit (not just state) before respawning; manual
  restarts clear the crash-backoff budget.
- `godo start <name>` also re-runs a finished job with its recorded spec —
  handy as a named alias for one-shot commands.
