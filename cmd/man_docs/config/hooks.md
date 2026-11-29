# hooks — run commands on job exit

    [hooks]
    on_exit    = "~/bin/notify-godo %n %s %e"   # every terminal state
    on_fail    = "osascript -e 'display notification \"%n failed\"'"
    on_success = "~/bin/deploy-next %n"
    only_final = true   # skip while a restart policy respawns (default true)

Tokens: `%n` name · `%h` hash · `%e` exit code · `%s` state · `%L` log path.
Same values export as GODO_JOB_NAME, GODO_JOB_HASH, GODO_EXIT_CODE,
GODO_STATE, GODO_LOG_PATH. Hooks run via `sh -c` with a 10s timeout;
failures are logged, never fatal. `godo stop` fires on_exit but never
on_fail. Services override per event in their own [hooks] table. With
only_final=true a crash loop notifies once (at backoff exhaustion).
