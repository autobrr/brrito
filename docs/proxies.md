# Proxies and TLS

brrito supports two reverse proxies: **nginx** and **Caddy**. A machine can have only one proxy at a time because both bind the same ports.

> [!WARNING]
> Without a domain configured, the proxy serves routes over plain HTTP. Credentials and traffic cross the network unencrypted. Until a domain is configured, reach port 80 over an SSH tunnel or VPN, or terminate TLS in front.

## Routes and base URLs

Once a proxy is installed, every app with a route is served under `/<instance>/` (for example, `http://your-host/autobrr/`). Every app brrito installs has a route.

- Apps installed after the proxy receive their route during installation.
- Apps installed before the proxy receive their route on the next `sudo brrito apply`, which updates their base URL and restarts them.
- Each app continues to listen on its own port, but its web UI links use the base URL.

### App-specific route behavior

- **Sonarr, Radarr and Prowlarr**: redirect requests on their own port to the same path under the base URL.
- **qui**: does not redirect. Once qui has a route, its API and qBittorrent proxy on port `7476` move under `/qui/` (for example, `http://127.0.0.1:7476/qui/proxy/...` instead of `http://127.0.0.1:7476/proxy/...`), and move back when the proxy is removed.
- **qBittorrent**: new installs are configured for reverse proxying. An instance installed before routes were supported needs two changes in its web UI under **Options > Web UI**, otherwise it returns `401` to browsers reaching the proxy over a tunnel or non-80 port, and five failed logins through the route ban all clients for an hour:
  - Disable **Enable Host header validation**.
  - Enable **Enable reverse proxy support** and set `127.0.0.1` as the trusted proxy.

## HTTP basic auth

A single HTTP basic auth login sits in front of every route:

- The username defaults to `brrito`; override it with `--set user=<name>`.
- brrito generates the password at install time and stores it as a bcrypt hash. Print it with `sudo brrito secret nginx` or `sudo brrito secret caddy`.
- Each app keeps its own login behind basic auth.
- Pass `--set basic_auth=false` on an app install to disable basic auth on that app's route.

### API and feed exemptions

- The `/<instance>/api` endpoints of Sonarr, Radarr and Prowlarr, and the `/<instance>/feed` calendar feeds of Sonarr and Radarr, bypass basic auth because the app authenticates them with its API key.
- Prowlarr's indexer feeds stay behind basic auth. Apps on the same machine can reach them directly on Prowlarr's own port.

## nginx

nginx is installed from the distro's repositories once per machine under the package's systemd unit. It has no `--owner`, `--name` or `--version`, and `apt` upgrades it with the rest of the system. brrito considers nginx up when its unit is running.

```sh
sudo brrito install nginx
```

### TLS with Let's Encrypt

Set a domain pointing to the machine to obtain a certificate from [Let's Encrypt](https://letsencrypt.org), serve routes over HTTPS on port 443, and redirect port 80 to 443:

```sh
sudo brrito install nginx --set domain=box.example.com --set email=me@example.com
sudo brrito install autobrr --owner me
sudo brrito secret nginx
```

Requirements and behavior:

- Let's Encrypt validates domain ownership over HTTP on port 80 using a file brrito serves there. The domain must resolve to the machine and port 80 must be reachable from the internet at install time and at every renewal.
- Port 443 must be free: brrito's server handles requests on 443 not matched by another site, so no other site can be `default_server` on 443.
- Setting `domain` agrees to the [Let's Encrypt terms of service](https://letsencrypt.org/repository/).
- `email` is optional and is the address the authority may write to about the certificate.
- If the domain does not resolve to the machine, the install fails and rolls back; an existing nginx stays on plain HTTP.

Options:

- `--set https_redirect=false`: keep serving routes on port 80 alongside port 443.
- `--set acme_server=<url>`: use another ACME authority supporting HTTP-01 (such as Let's Encrypt staging). Replaces any certificate from the previous authority immediately.
- `--set domain=`: remove the domain and return to plain HTTP.

### Certificate renewal and storage

A systemd timer (`brrito-renew.timer`) runs `brrito renew` twice daily. It renews a certificate once one-third of its lifetime remains (30 days for a 90-day certificate) and reloads nginx without restarting it.

- Run `sudo brrito renew` to renew manually.
- `brrito doctor` reports when a certificate is due for renewal.
- `sudo brrito repair nginx` replaces a missing certificate or key.
- `brrito-renew.timer` invokes the `brrito` binary from the path that configured it. Run `sudo brrito apply` if you move the binary.

Files:

- Certificate and key: `/var/lib/brrito/certificates/<domain>/` (key readable by root only)
- ACME account: `/var/lib/brrito/acme/`

These files are kept when nginx is removed and after an install that fails following certificate issuance, to avoid hitting CA rate limits. The next install with the same domain reuses the existing certificate. `--purge` deletes them.

### nginx configuration files

brrito writes:

- `/etc/nginx/conf.d/brrito.conf`
- `/etc/nginx/brrito/`
- `/etc/nginx/conf.d/brrito-tls.conf` (when a domain is set)

brrito disables the package's default site because its own server handles unmatched requests on port 80. Your own sites in `sites-enabled` or `conf.d` continue to be served alongside it.

Every change is validated with `nginx -t` before reloading, and rejected changes are rolled back so an error in your own config stops brrito without breaking nginx. Removal is the exception: it proceeds even if nginx rejects the config, and nginx picks up the result once the config loads again.

An nginx installed by an earlier brrito gets this layout on the next `sudo brrito apply`, which also disables the package's default site. If you serve content from the package's default site on port 80, move it to your own site config first.

### Removing nginx

Removing nginx (with `sudo brrito remove nginx` or by removing it from `brrito.toml` and running `sudo brrito apply`):

1. Removes all app routes and restarts each app on its own port. If an app fails to come back up, it keeps its route and aborts the removal; repair or remove that app first.
2. Removes brrito's server config and basic auth login.
3. Re-enables the package's default site, stops nginx and disables it at boot.
4. Marks the nginx package for `apt autoremove` unless it was installed before brrito.
5. Leaves the rest of `/etc/nginx` untouched, even with `--purge`.

## Caddy

Caddy serves the same routes behind the same basic auth login and accepts the same `--set` options (`domain`, `email`, `acme_server`, `https_redirect`, `user`), while obtaining and renewing certificates itself.

```sh
sudo brrito install caddy --set domain=box.example.com --set email=me@example.com
sudo brrito secret caddy
```

### Binary, unit and system user

- brrito downloads Caddy from Caddy's releases, so `--version` and `sudo brrito upgrade` work on it. It has no `--owner`.
- It runs under `brrito-caddy.service` as a system user `caddy` created by brrito with no shell and no password.
- The systemd unit grants only the capability to bind ports below 1024 and prevents gaining further privileges.
- An existing `caddy` user is reused if its home directory is `/var/lib/caddy`; brrito refuses an existing `caddy` user with a different home directory.
- A `caddy` group can outlive the `caddy` user if another user was added to it (for example after `--purge` removes the user). brrito refuses to install Caddy in that case because members of the group could read the login password hash. Inspect it with `getent group caddy` and remove it with `sudo groupdel caddy`.

### TLS and certificate storage

- With a domain set, Caddy requests the certificate after starting. The install finishes before HTTPS answers a few seconds later.
- The CA validates the domain on port 80 or 443.
- If the domain does not resolve to the machine yet, the install still succeeds. Caddy keeps retrying, `sudo brrito logs caddy` shows the CA's responses, and HTTPS starts working once DNS resolves.
- brrito keeps no certificates for Caddy, installs no renewal timer, and `sudo brrito renew` does nothing.
- Caddy stores certificates, keys and its ACME account in `/var/lib/caddy`. A remove keeps `/var/lib/caddy` and the `caddy` user so a reinstall reuses existing certificates. `--purge` removes `/var/lib/caddy`, and removes the `caddy` user if brrito created it.

### Caddy configuration and admin API

- brrito writes `/etc/caddy/Caddyfile` in full and places route configs under `/etc/caddy/brrito/`. Manual edits to `/etc/caddy/Caddyfile` are overwritten on the next apply.
- Every change is checked with `caddy validate` before reloading, and rejected changes are rolled back.
- Caddy's admin API does not listen on a TCP port; it uses a Unix socket at `/run/brrito-caddy/admin.sock` accessible only to root and the `caddy` user.

## Switching proxies

brrito refuses to install a second proxy while one is installed and names the active proxy.

To switch proxies:

- **Declarative**: replace the proxy in `/etc/brrito/brrito.toml` and run `sudo brrito apply`, or pick the other proxy in `sudo brrito init`. brrito removes the old proxy, installs the new one and moves every app's route over.
- **Manual**: run `sudo brrito remove nginx`, `sudo brrito install caddy`, then `sudo brrito apply`.

The new proxy generates its own basic auth password. The old proxy's password and certificates stay on disk (as with any non-purge remove), so switching back reuses them.

brrito plans the new proxy before removing the old one. If planning fails (for example, an uppercase domain), nothing changes and `brrito apply --dry-run` reports the same error. If the new proxy fails later during installation (for example, its unit fails to start), the machine is left with no proxy until the next `sudo brrito apply`. brrito does not restore the old proxy because both use the same ports.
