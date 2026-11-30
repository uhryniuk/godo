# Commands

One file per command group — read only what you need.

| File | Commands | Read when you want to |
|---|---|---|
| [run.md](run.md) | `godo <cmd>`, `godo run`, `--delay/--at` | start jobs, schedule starts |
| [list.md](list.md) | `list` / `ls` / `ps`, `-o json`, `--metrics` | see jobs, CPU/RSS, blocked state |
| [lifecycle.md](lifecycle.md) | `stop` `restart` `pause` `resume` `rm` | manage running jobs |
| [logs.md](logs.md) | `logs`, `logs -f`, `--tail` | read job output |
| [send.md](send.md) | `send` | write to a job's stdin (agent-safe) |
| [attach.md](attach.md) | `attach`, `--steal` | interactive PTY takeover (human) |
| [wait.md](wait.md) | `wait`, `--until`, `--any`, `--timeout` | script around jobs, readiness |
| [queue.md](queue.md) | `queue ls/pause/resume`, `--queue`, `--priority` | cap concurrency per domain |
| [service.md](service.md) | `service ls/add/new/rm/reload/up/down` | declarative services, dependencies |
| [daemon.md](daemon.md) | `daemon status/shutdown/upgrade/run` | daemon lifecycle, binary swaps |

Related: config knobs live in [../config/INDEX.md](../config/INDEX.md)
(hooks, environment, log rotation via [../config/retention.md](../config/retention.md)).
