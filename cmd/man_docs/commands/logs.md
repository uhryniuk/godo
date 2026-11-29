# logs — read job output

    godo logs web          # full log (streams any size)
    godo logs web --tail 50
    godo logs -f web       # replay + live stream (Ctrl+C stops viewing)

stdout and stderr are merged (jobs run under a PTY). The on-disk log is
lossless: under burst output the writer applies backpressure instead of
dropping. `logs -f` viewers may drop on a slow terminal — the exit footer
reports any missed bytes. Attach history replay is capped by
`attach_replay_lines` (default 1000); `godo logs` is always complete.
