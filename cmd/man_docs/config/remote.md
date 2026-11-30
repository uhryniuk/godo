# Remote config — [remote] (server) / [remotes.NAME] (client)

Drive one godo daemon from other machines over TCP+TLS with a shared
secret (#66). The unix socket stays default+always-on — remote is
additive and off by default.

## Server side (~/.godo/config.toml on the daemon machine)

    [remote]
    listen = "127.0.0.1:7700"   # omit or empty = remote off

On first boot with a listen address the daemon generates:
- `remote-cert.pem` + `remote-key.pem` in the state dir (self-signed,
  10 years) — clients pin this cert
- `remote-secret` (0600) — copy this to client machines

Every remote connection must authenticate its FIRST frame with the
secret; anything else is rejected. Bind to a specific interface (or
front an SSH tunnel) unless you want LAN exposure.

## Client side (~/.godo/config.toml on your machine)

    [remotes.buildbox]
    address = "buildbox.lan:7700"
    secret = "<same secret as the daemon>"
    # fingerprint added automatically on first connect (TOFU)

Then:

    godo -R buildbox list
    godo -R buildbox run --name ci ./ci.sh
    godo -R buildbox wait ci --until "done" --timeout 60

`-R`/`--remote` works on every command. The first successful connection
pins the server certificate fingerprint into the config; a later
mismatch is a loud refusal (possible MITM — re-pin only if you actually
re-trusted the daemon).

Wire protocol is unchanged (frames over TLS), so streams work: attach,
logs -f, send, wait all function against remotes.
