# godo — what it is and how to learn it

godo runs commands as supervised background processes that survive shell
logout. Every job runs under a real PTY owned by a daemon, so output and
input keep flowing no matter who's watching. Multiple clients can watch and
drive the same job — which is what makes the agent + human workflow work:
an agent starts and drives tasks, a human attaches interactively anytime.

## Mental model (30 seconds)

- `godo <command>` starts a supervised job and returns an ID immediately.
- One daemon owns all jobs, their PTYs, and their logs (survives logout,
  `~/.godo/state/` on disk).
- `godo list` shows jobs; `godo logs <id> -f` streams output;
  `godo send <id> "text"` writes to a job's stdin without a TTY;
  `godo attach <id>` hands you the PTY interactively.
- `godo stop <id>` stops; `godo rm <id>` deletes. Detaching never stops a job.

## Docs map

- [commands/INDEX.md](commands/INDEX.md) — one file per command group
- [config/INDEX.md](config/INDEX.md) — config.toml knobs (hooks, log, queues, remote, retention, env)
- [guides/INDEX.md](guides/INDEX.md) — workflows and recipes (start here for examples)

## The 5-command quickstart

    godo run --name myjob ./server.sh     # start (returns an id instantly)
    godo wait myjob --until "Listening" --timeout 30
    godo send myjob "y"                   # answer a prompt without a TTY
    godo logs myjob -f                    # stream output (Ctrl+C to stop)
    godo stop myjob                       # stop; godo rm myjob deletes it

Human-side: `godo attach myjob` (interactive PTY, detach Ctrl+X then d)
and `godo monit` (dashboard). Details: [commands/attach.md](commands/attach.md).
