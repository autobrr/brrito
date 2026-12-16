# nginx

nginx is one of the two reverse proxies brrito installs. See [Proxies and TLS](proxies.md) for routes, basic auth and switching to [Caddy](caddy.md).

nginx is installed from the distro's repositories once per machine under the package's systemd unit. It has no `--owner`, `--name` or `--version`, and `apt` upgrades it with the rest of the system. brrito considers nginx up when its unit is running.

```sh
sudo brrito install nginx
```

## TLS with Let's Encrypt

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

## Certificate renewal and storage

A systemd timer (`brrito-renew.timer`) runs `brrito renew` twice daily. It renews a certificate once one-third of its lifetime remains (30 days for a 90-day certificate) and reloads nginx without restarting it.

- Run `sudo brrito renew` to renew manually.
- `brrito doctor` reports when a certificate is due for renewal.
- `sudo brrito repair nginx` replaces a missing certificate or key.
- `brrito-renew.timer` invokes the `brrito` binary from the path that configured it. Run `sudo brrito apply` if you move the binary.

Files:

- Certificate and key: `/var/lib/brrito/certificates/<domain>/` (key readable by root only)
- ACME account: `/var/lib/brrito/acme/`

These files are kept when nginx is removed and after an install that fails following certificate issuance, to avoid hitting CA rate limits. The next install with the same domain reuses the existing certificate. `--purge` deletes them.

## nginx configuration files

brrito writes:

- `/etc/nginx/conf.d/brrito.conf`
- `/etc/nginx/brrito/`
- `/etc/nginx/conf.d/brrito-tls.conf` (when a domain is set)

brrito disables the package's default site because its own server handles unmatched requests on port 80. Your own sites in `sites-enabled` or `conf.d` continue to be served alongside it.

Every change is validated with `nginx -t` before reloading, and rejected changes are rolled back so an error in your own config stops brrito without breaking nginx. Removal is the exception: it proceeds even if nginx rejects the config, and nginx picks up the result once the config loads again.

An nginx installed by an earlier brrito gets this layout on the next `sudo brrito apply`, which also disables the package's default site. If you serve content from the package's default site on port 80, move it to your own site config first.

## Removing nginx

Removing nginx (with `sudo brrito remove nginx` or by removing it from `brrito.toml` and running `sudo brrito apply`):

1. Removes all app routes and restarts each app on its own port. If an app fails to come back up, it keeps its route and aborts the removal; repair or remove that app first.
2. Removes brrito's server config and basic auth login.
3. Re-enables the package's default site, stops nginx and disables it at boot.
4. Marks the nginx package for `apt autoremove` unless it was installed before brrito.
5. Leaves the rest of `/etc/nginx` untouched, even with `--purge`.
