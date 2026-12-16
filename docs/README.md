# Documentation

Interim documentation for brrito until a dedicated documentation site exists.

- [Installation](installation.md): supported platforms, install script options, manual installation, system packages and `ca-certificates`.
- [Usage and commands](usage.md): running brrito, `brrito init`, multiple instances, variants, custom builds, failure handling and JSON output.
- [Upgrades and versions](upgrades.md): version constraints, `brrito upgrade`, disabled in-app updaters, database backups and Sonarr v4/v5.
- [Secrets](secrets.md): generated secrets, `brrito secret`, supplying your own secrets and first-visit web UI setup.
- [Proxies and TLS](proxies.md): nginx, Caddy, app routes, HTTP basic auth, TLS/ACME, certificate renewal and switching proxies.
- [Containers and Podman](containers.md): installing Podman, running apps with `--source image`, mounts, permissions and networking.
- [Configuration (`brrito.toml`)](config.md): `/etc/brrito/brrito.toml`, `brrito apply`, unattended setup and file security checks.
- [Exit status](exit-status.md): exit codes `0`, `1` and `2` for scripting.
