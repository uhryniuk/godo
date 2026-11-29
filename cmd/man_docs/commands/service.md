# service — declarative services with dependencies

Files live in ~/.godo/services/*.toml.

    godo service ls              # installed services + status
    godo service add FILE        # install from anywhere
    godo service new NAME        # scaffold + $EDITOR
    godo service rm NAME         # remove file + stop job (--yes for agents)
    godo service reload          # rescan dir (added start, removed stop)
    godo service up [names]      # start services + their whole dependency graph
    godo service down [names]    # stop in reverse dependency order

Example with dependencies and health:

    name = "web"
    command = "node"
    args = ["server.js"]
    autostart = true
    depends_on = ["db"]
    depends_conditions = { db = "exited" }   # started (default) | healthy | exited
    [health]
    log = "Listening on"                     # or tcp = "127.0.0.1:3000"

Unmet dependencies leave the job `pending` with `blocked_on: db` until the
daemon promotes it (re-checked every 500ms). Cycles/unknown deps are
reported at boot and by `service ls`. `reload` applies file edits to the
in-memory spec; `godo restart <name>` picks them up.
