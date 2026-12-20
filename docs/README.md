# Documentation

Interim documentation for brrito until a dedicated documentation site exists.

- [Installation](installation.md): supported platforms, install script options, manual installation, system packages and `ca-certificates`.
- [Usage and commands](usage.md): running brrito, `brrito init`, multiple instances, variants, custom builds, failure handling and JSON output.
- [Upgrades and versions](upgrades.md): version constraints, `brrito upgrade`, disabled in-app updaters, database backups and Sonarr v4/v5.
- [Secrets](secrets.md): generated secrets, `brrito secret`, supplying your own secrets and first-visit web UI setup.
- [Proxies and TLS](proxies.md): app routes, HTTP basic auth and switching proxies.
  - [nginx](nginx.md): install, Let's Encrypt certificates, renewal, config files and removal.
  - [Caddy](caddy.md): install, system user, automatic HTTPS, Caddyfile and admin socket.
- [Containers and Podman](containers.md): installing Podman, running apps with `--source image`, mounts, permissions and networking.
- [Building from source](builds.md): `--source build`, the container and host builders, your own patches, and upgrades of a patched build.
- [Freeing disk space (`brrito gc`)](gc.md): what gc removes, keeps and leaves alone, and images pulled before gc existed.
- [rTorrent](rtorrent.md): the download and other sources, the XML-RPC socket and who can reach it, config, session and downloads.
- [ruTorrent](rutorrent.md): pairing it with an rTorrent, the login it cannot go without, PHP per release, the profile and plugins.
- [Transmission](transmission.md): the download and the build, the login, the web UI and RPC addresses behind a proxy, config and downloads.
- [Deluge](deluge.md): the bundle built at install, the libtorrent line, the web UI's password, the daemon port and who can reach it, config and downloads.
- [netronome](netronome.md): the owner's sign-up, the web UI behind a proxy, the tests that run a program and the raw socket, config.
- [Jellyfin](jellyfin.md): the download and jellyfin-ffmpeg, the setup wizard brrito finishes, the port and base URL it sets at each start, apps behind a proxy, config and data.
- [Configuration (`brrito.toml`)](config.md): `/etc/brrito/brrito.toml`, `brrito apply`, unattended setup and file security checks.
- [Exit status](exit-status.md): exit codes `0`, `1` and `2` for scripting.
- [Building an artifact (`brrito build`)](build-command.md): compiling a recipe's build with no instance, the archive, checksum and manifest it writes, and `--arch`.
