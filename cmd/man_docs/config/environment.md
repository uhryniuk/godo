# environment

Jobs capture YOUR shell's environment at `godo run` time (sudo -E style),
so `export API_KEY=... && godo python job.py` works even if the daemon was
spawned days ago. `--env K=V` layers on top.

Opt-outs: `godo run --env-daemon` (legacy daemon env) or
`copy_env = false` in config.toml. Shell function exports and >64KiB
variables are scrubbed; the snapshot caps at 256KiB. Restarting a job
reuses its recorded environment (deterministic). Services record the
daemon env + their `[env]` overlay at start.
