# log size & scheduling knobs

    [log]
    max_mb    = 0    # rotate output.log at this size (0 = never rotate)
    max_files = 5    # segments kept when rotating
    compress  = false

    # scheduling / replay
    attach_replay_lines = 1000   # history replayed on attach (0 = unlimited)

Restart backoff knobs: restart_max (default 20) and backoff_reset_secs
(default 60) — see `godo man run` and README "Restart backoff".
