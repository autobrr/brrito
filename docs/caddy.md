# Caddy

Caddy is the other reverse proxy brrito installs. See [Proxies and TLS](proxies.md) for routes, basic auth and switching to [nginx](nginx.md).

Caddy serves the same routes behind the same basic auth login and accepts the same `--set` options (`domain`, `email`, `acme_server`, `https_redirect`, `user`), while obtaining and renewing certificates itself.

```sh
sudo brrito install caddy --set domain=box.example.com --set email=me@example.com
sudo brrito secret caddy
```

## Binary, unit and system user

- brrito downloads Caddy from Caddy's releases, so `--version` and `sudo brrito upgrade` work on it. It has no `--owner`.
- It runs under `brrito-caddy.service` as a system user `caddy` created by brrito with no shell and no password.
- The systemd unit grants only the capability to bind ports below 1024 and prevents gaining further privileges.
- An existing `caddy` user is reused if its home directory is `/var/lib/caddy`; brrito refuses an existing `caddy` user with a different home directory.
- A `caddy` group can outlive the `caddy` user if another user was added to it (for example after `--purge` removes the user). brrito refuses to install Caddy in that case because members of the group could read the login password hash. Inspect it with `getent group caddy` and remove it with `sudo groupdel caddy`.

## TLS and certificate storage

- With a domain set, Caddy requests the certificate after starting. The install finishes before HTTPS answers a few seconds later.
- The CA validates the domain on port 80 or 443.
- If the domain does not resolve to the machine yet, the install still succeeds. Caddy keeps retrying, `sudo brrito logs caddy` shows the CA's responses, and HTTPS starts working once DNS resolves.
- brrito keeps no certificates for Caddy, installs no renewal timer, and `sudo brrito renew` does nothing.
- Caddy stores certificates, keys and its ACME account in `/var/lib/caddy`. A remove keeps `/var/lib/caddy` and the `caddy` user so a reinstall reuses existing certificates. `--purge` removes `/var/lib/caddy`, and removes the `caddy` user if brrito created it.

## Caddy configuration and admin API

- brrito writes `/etc/caddy/Caddyfile` in full and places route configs under `/etc/caddy/brrito/`. Manual edits to `/etc/caddy/Caddyfile` are overwritten on the next apply.
- Every change is checked with `caddy validate` before reloading, and rejected changes are rolled back.
- Caddy's admin API does not listen on a TCP port; it uses a Unix socket at `/run/brrito-caddy/admin.sock` accessible only to root and the `caddy` user.
