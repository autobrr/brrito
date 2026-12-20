# Proxies and TLS

brrito supports two reverse proxies: [nginx](nginx.md) and [Caddy](caddy.md). This page covers what they share. A machine can have only one proxy at a time because both bind the same ports.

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
- **netronome**: does not redirect. Once netronome has a route, its web UI and API on port `7575` move under `/netronome/`, and move back when the proxy is removed. See [netronome](netronome.md#behind-nginx-or-caddy).
- **Deluge**: does not redirect. Once Deluge has a route, its web UI and JSON API on port `8112` move under `/deluge/` (for example, `http://127.0.0.1:8112/deluge/json`), and move back when the proxy is removed. Deluge asks for its own password after the proxy's login.
- **qBittorrent**: new installs are configured for reverse proxying. An instance installed before routes were supported needs two changes in its web UI under **Options > Web UI**, otherwise it returns `401` to browsers reaching the proxy over a tunnel or non-80 port, and five failed logins through the route ban all clients for an hour:
  - Disable **Enable Host header validation**.
  - Enable **Enable reverse proxy support** and set `127.0.0.1` as the trusted proxy.
- **Transmission**: answers under `/<instance>/` on its own port too, so a proxy changes nothing for it and does not restart it. Its route has no basic auth of the proxy's. See [Transmission](transmission.md#behind-nginx-or-caddy).

## HTTP basic auth

A single HTTP basic auth login sits in front of every route but Transmission's:

- The username defaults to `brrito`; override it with `--set user=<name>`.
- brrito generates the password at install time and stores it as a bcrypt hash. Print it with `sudo brrito secret nginx` or `sudo brrito secret caddy`.
- Each app keeps its own login behind basic auth.
- Pass `--set basic_auth=false` on an app install to disable basic auth on that app's route. [ruTorrent](rutorrent.md) has no login of its own and refuses this.
- Transmission's own login is HTTP basic auth, and a request carries one such login. Its route passes Transmission's login through and has none of the proxy's, and Transmission asks for its login on every path.

### API and feed exemptions

- The `/<instance>/api` endpoints of Sonarr, Radarr and Prowlarr, and the `/<instance>/feed` calendar feeds of Sonarr and Radarr, bypass basic auth because the app authenticates them with its API key.
- Prowlarr's indexer feeds stay behind basic auth. Apps on the same machine can reach them directly on Prowlarr's own port.

## Switching proxies

brrito refuses to install a second proxy while one is installed and names the active proxy.

To switch proxies:

- **Declarative**: replace the proxy in `/etc/brrito/brrito.toml` and run `sudo brrito apply`, or pick the other proxy in `sudo brrito init`. brrito removes the old proxy, installs the new one and moves every app's route over.
- **Manual**: run `sudo brrito remove nginx`, `sudo brrito install caddy`, then `sudo brrito apply`.

The new proxy generates its own basic auth password. The old proxy's password and certificates stay on disk (as with any non-purge remove), so switching back reuses them.

brrito plans the new proxy before removing the old one. If planning fails (for example, an uppercase domain), nothing changes and `brrito apply --dry-run` reports the same error. If the new proxy fails later during installation (for example, its unit fails to start), the machine is left with no proxy until the next `sudo brrito apply`. brrito does not restore the old proxy because both use the same ports.
