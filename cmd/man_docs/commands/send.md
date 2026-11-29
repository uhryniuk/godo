# send — write to a job's stdin (no TTY needed)

    godo send srv "y"                    # simulates typing (appends newline)
    godo send srv "print(1+1)"           # REPLs, prompts, anything reading stdin
    echo payload | godo send srv --stdin # pipe a payload (max 64KiB)
    godo send srv --no-newline "raw"     # raw bytes, no newline

- Errors if the job isn't running. Works while a human is attached —
  input interleaves (shared session).
- Sent bytes land in output.log via the PTY echo, so the log records the
  whole conversation — good for post-mortems.
- This is the agent-safe way to drive interactive jobs; humans use
  `godo attach` instead.
