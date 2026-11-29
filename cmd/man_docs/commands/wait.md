# wait — script around jobs (agent-safe)

    godo wait web --timeout 5m          # block until terminal; prints summary
    godo wait a b --any --timeout 1h    # first terminal state decides
    godo wait srv --until "Listening" --timeout 30   # readiness: log regex

Exit codes: 0 success · 1 failure/cancel · 124 timeout · 2 usage error.
`--timeout` accepts bare seconds (`--timeout 10`) or durations (`500ms`).

The canonical agent loop:

    godo run --name srv ./server.sh
    godo wait srv --until "Listening on" --timeout 30 && curl :8080/health
    godo send srv "y"        # if it asks something
    godo wait srv --timeout 5m && godo logs srv | tail -20
