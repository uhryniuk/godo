# Agent + human workflow

The loop this documents: **an agent starts background work, watches it,
drives it programmatically — and a human can attach interactively at any
moment to take over.** Every command below works from a non-TTY agent
channel except `attach`/`monit`, which are the human-side (TTY) tools.

## The loop

```sh
# ── agent side (no TTY required) ──────────────────────────────
godo run --name migrate ./migrate.sh --env prod
godo wait migrate --until "Applying migration" --timeout 30   # readiness
godo send migrate "y"                                          # answer a prompt
godo wait migrate --timeout 5m                                 # block until done
godo logs migrate | tail -50                                   # report results

# ── human side (TTY) ─────────────────────────────────────────
godo attach migrate        # take over interactively (shared: both see output)
godo attach --steal migrate  # or take over cleanly; agent's stream gets EOF
godo monit                 # dashboard: Enter attaches, ⏺ marks attached jobs
```

## Command roles

| Command | Agent-safe (no TTY) | Notes |
|---|---|---|
| `godo run` | ✅ | use `--name` so humans can target it later |
| `godo list` / `list -o json` | ✅ | `attached` field shows live attach clients |
| `godo logs [-f]` | ✅ | `-f` streams; exit code 0 |
| `godo send` | ✅ | stdin injection; bytes land in output.log too |
| `godo wait [--until]` | ✅ | exit 0 success / 1 failure / 124 timeout |
| `godo stop` / `restart` | ✅ |  |
| `godo attach` | ❌ TTY | raw-mode PTY proxy; humans only |
| `godo monit` | ❌ TTY | full-screen dashboard |

## Handoff etiquette

- Attaching is **shared by default**: the agent's `logs -f` keeps flowing
  and your keystrokes interleave with `send`s. `godo attach` warns when
  someone else is attached; `--steal` hands the session over instead —
  the other client gets a clean EOF and its terminal restores itself.
  The job keeps running either way.
- Prefer `godo send` over attach for anything an agent does repeatedly;
  prefer `attach` when judgement is needed. The `attached` count in
  `godo list -o json` (and the TUI ⏺) tells you who's watching before
  you type.
- Detach is Ctrl+X then `d` (override with `GODO_DETACH="Ctrl+B,d"` for
  the tmux convention). Detaching never stops the job.
- Long-running jobs: attach replay is capped to the last
  `attach_replay_lines` (default 1000) — you see recent history, then
  live output; `godo logs <id>` always has everything.

## Why this works

Jobs run under a real PTY owned by the daemon — not your shell. The PTY
merges stdout+stderr into one log, stdin comes from N registered sources
(agent `send`s, human attaches), and detaching disconnects the viewer,
never the job. That's the piece `nohup`, `&`, and screen-style tools
never got right for the agent+human pair.
