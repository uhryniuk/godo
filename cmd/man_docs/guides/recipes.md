# recipes

## Server + readiness + report (agent-safe)

    godo run --name api -- ./api.sh
    godo wait api --until "listening" --timeout 30
    # ... do work ...
    godo wait api --timeout 10m && godo logs api | tail -20

## Nightly backup (scheduled + notified)

    godo service new backup    # then: autostart=false, [cron] @daily,
                               # [hooks] on_fail = "notify..."
    godo service reload

## Chain a migration before a deploy

    # migration.toml (oneshot) + deploy.toml depends_on migration (exited)
    godo service up

## Parallel fan-out with tracking

    for host in $(cat hosts.txt); do godo run --name "rsync-$host" -- rsync -a . "$host":/srv; done
    godo wait "rsync-$host1" "rsync-$host2" --timeout 30m
    godo list -o json | jq '.[] | select(.state=="running")'

## Answer a prompt from a script

    printf 'y\n' | godo send installer --stdin
