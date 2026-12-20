# Secrets

## Generated secrets

brrito generates an app's secrets on its first install:

- Web UI passwords for qBittorrent, Transmission, Sonarr, Radarr, Prowlarr, netronome and Jellyfin (with the app's `--owner` as the username)
- The web UI password for Deluge, which has no username
- API keys for Sonarr, Radarr and Prowlarr
- The encryption secret qui uses to store qBittorrent passwords
- The secret netronome signs its session cookies with
- HTTP basic auth passwords for nginx and Caddy (see [Proxies and TLS](proxies.md#http-basic-auth))

Secrets are stored readable by root only. Print them with `brrito secret`:

```sh
sudo brrito secret qbittorrent
```

## Supplying your own secrets

To provide a secret yourself instead of letting brrito generate one, pass it in a file or through the environment as `BRRITO_SECRET_<NAME>`. Never pass secrets as command-line values.

```sh
sudo brrito install qbittorrent --secret-file webui_password=/root/qbittorrent-password
```

`sudo` drops environment variables unless `--preserve-env` names them.

## Persistence and app changes

- An instance keeps its secrets across updates and across `brrito remove` without `--purge`.
- brrito writes these apps' config files (and sets the logins of Prowlarr and netronome, and Jellyfin's first user, through their API) once at first install and then leaves them to the app. If you later change a password in qBittorrent's, Deluge's or Jellyfin's web UI or reset an API key in Sonarr, Radarr or Prowlarr, the change stays in the app while `brrito secret` continues to print the original value brrito generated.

## First-visit sign-up (autobrr and qui)

autobrr and qui have no user account until the first visit to their web UI, and whoever visits first creates it. Both listen on `127.0.0.1` only unless `--set host=` overrides it. Sign up first (for example over an SSH tunnel) before exposing them to the network.
