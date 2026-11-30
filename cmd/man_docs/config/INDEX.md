# Config

Config file: ~/.godo/config.toml (created on first use). Service files:
~/.godo/services/*.toml. State (registry + logs): ~/.godo/state/.
Runtime docs (this tree): ~/.godo/docs/ — refreshed on every daemon start;
agents can read these files directly instead of running `godo man`.

| File | Topic |
|---|---|
| [environment.md](environment.md) | shell-env capture, --env, --env-daemon |
| [hooks.md](hooks.md) | on_exit/on_fail/on_success, tokens, only_final |
| [retention.md](retention.md) | job/log retention, prune, orphan sweep |
| [log-and-scheduling.md](log-and-scheduling.md) | log size caps, attach replay cap |
| [queues.md](queues.md) | [queues.NAME] domains, max_parallel, service queue= |
| [remote.md](remote.md) | TCP+TLS frontend, secrets, cert pinning, -R |
