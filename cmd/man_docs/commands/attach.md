# attach — take over the job's PTY (human-side, needs a TTY)

    godo attach web            # join the session (shared by default)
    godo attach --steal web    # take over: other clients get clean EOF
    # detach: Ctrl+X then d    (override: GODO_DETACH="Ctrl+B,d")

- Shared sessions: output goes to every client, input interleaves. The
  daemon warns when joining a session someone else holds.
- Detaching NEVER stops the job — output keeps streaming to logs.
- Resize is forwarded (SIGWINCH); the job sees a real terminal.
- `godo monit` (or `godo -i`) is the dashboard: Enter attaches a running
  job, ⏺ marks attached ones, K kills, d removes (y confirms).
