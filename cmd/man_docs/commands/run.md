# run — start a supervised job

Bare form (flags pass through to the child):

    godo node server.js --port 8080        # runs `node server.js --port 8080`
    godo --name web node server.js         # --name BEFORE the command labels it

Explicit form (godo flags, `--` separates the child's):

    godo run --name web --restart on-failure -- node server.js --port 8080

Flags: `--name`, `--restart no|on-failure|always`, `--nice`, `--env K=V`,
`--working-dir`, `--env-daemon`, `--delay 30m` / `--at 03:00` (scheduled
start — job sits pending, survives daemon restarts, `stop` cancels).

Behavior:
- Returns `<id>  pid=<pid>  <name>` immediately; the job runs under a PTY.
- Target it later by name or id prefix: `godo stop web`, `godo logs web`.
- Environment: the job captures YOUR shell's env at launch (sudo -E style),
  not the daemon's stale env. `--env K=V` layers on top.
- Same command twice: works — implicit names suffix `-2`, `-3`…
- Output: stdout+stderr merge into one log (PTY).
- Fast-failing jobs print their captured output inline.

Restart policies: `--restart on-failure` respawns crashes with exponential
backoff (100ms→30s) and a budget; `always` respawns even on success.
