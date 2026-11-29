# agent + human workflow

The loop: an agent starts/drives background work; a human attaches
interactively anytime.

    # agent (no TTY)
    godo run --name srv ./server.sh
    godo wait srv --until "Listening" --timeout 30
    godo send srv "y"
    godo wait srv --timeout 5m

    # human (TTY)
    godo attach srv            # shared: both see output, input interleaves
    godo attach --steal srv    # or take over cleanly (agent's stream gets EOF)
    godo monit                 # dashboard; Enter attaches

Full version: docs/AGENT_WORKFLOW.md in the repo (or ~/.godo/docs/ once the
daemon has run). On-disk docs refresh on every daemon start.
