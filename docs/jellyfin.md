# Jellyfin

Jellyfin is a media server: it streams your movies, shows and music to a browser or to its apps for phones and TVs. brrito runs it under `brrito-jellyfin.service`.

```sh
sudo brrito install jellyfin
```

## Downloads and FFmpeg

The install downloads two archives and pins both by sha256 in the recipe's lock:

- Jellyfin's tarball from `repo.jellyfin.org`, with the server, its .NET runtime and the web UI.
- [jellyfin-ffmpeg](https://github.com/jellyfin/jellyfin-ffmpeg)'s portable build for the machine's architecture. Jellyfin transcodes with this FFmpeg and not with the release's `ffmpeg` package. Jellyfin is tested against this build and checks its version.

brrito unpacks both into its store, and `brrito gc` removes them once no instance uses that version. A new Jellyfin version in the lock comes with the newest jellyfin-ffmpeg at the time it was pinned. A version that is already pinned keeps its FFmpeg.

Jellyfin publishes no checksum file and signs nothing. Its mirror reports a hash of each file, but from the same server as the file, so it adds nothing to a download over TLS. The pin is the hash of the tarball as it was downloaded when the version was pinned. jellyfin-ffmpeg's pin is also checked against GitHub's digest of the release asset.

`--source image` runs Jellyfin from upstream's `ghcr.io/jellyfin/jellyfin` image, which brings its own jellyfin-ffmpeg. See [Containers and Podman](containers.md).

## First user and the setup wizard

Jellyfin starts with a setup wizard. Until the wizard is finished, anyone who reaches the server can sign in as the first administrator, who has no password yet, or set that password and finish the wizard. Jellyfin has no config file that skips the wizard. Its first user exists only in its database.

brrito finishes the wizard itself, right after Jellyfin has started for the first time:

- The first user is an administrator named after the app's owner. Its password is generated:

  ```sh
  sudo brrito secret jellyfin
  ```

- The library, language and remote access steps keep Jellyfin's defaults. Add libraries in the web UI under **Dashboard > Libraries**.
- Change the password in the web UI under your user's **Profile**. brrito does not learn the new one, and `brrito secret jellyfin` keeps printing the first.

There is a window of a few seconds between Jellyfin's first start and the end of the wizard. Who can reach Jellyfin in it:

- Every user of the machine, on `127.0.0.1`.
- Anyone on the network, with `--set host=0.0.0.0`.
- Behind a proxy, whoever has the proxy's login, or anyone with `--set basic_auth=false`.

After the wizard, brrito signs in as the owner and checks that no one else got in first: the owner is the only user, and Jellyfin has no other signed-in device and no API key. If anything else is there, or someone else finished the wizard, the install fails and takes the instance and its database away. Someone who got in during the window could also browse the owner's directories through the wizard, which leaves no trace.

An install over the config directory of an earlier instance finds the wizard finished. brrito then only checks that the owner can sign in with the password it has, and leaves the users as they are. If you changed the password in Jellyfin, give it to brrito as the secret, or the install fails:

```sh
sudo brrito install jellyfin --secret-file webui_password=/root/jellyfin-password
```

## Port, address and base URL

The server listens on `127.0.0.1`, on the `port` input, `8096` unless you set it. To let other machines and Jellyfin's apps reach it directly, listen on every address:

```sh
sudo brrito install jellyfin --set host=0.0.0.0
```

`host` takes these two values only. Jellyfin would quietly listen on every address when told an address the machine does not have, so brrito's start script refuses any other value, and Jellyfin does not start.

Jellyfin keeps these settings in `config/network.xml` with its other network settings, and has no command-line option for them. brrito's start script sets them in that file before every start:

- The port, from `--set port=`.
- The address it listens on, from `--set host=`.
- The base URL, which is `/jellyfin` behind a proxy and empty without one.

A change to these three under **Dashboard > Networking** is undone at the next start. Everything else in that file is Jellyfin's to keep.

The first `network.xml` brrito writes also:

- turns off auto discovery, which answers Jellyfin's apps that look for servers on the local network.
- lists `127.0.0.1` as a known proxy, so that Jellyfin sees the client's address that nginx or Caddy passes on and not the proxy's own.

## Behind a proxy

Behind nginx or Caddy, Jellyfin is at `/jellyfin/`. The proxy's login comes first and Jellyfin's own after it. See [Proxies and TLS](proxies.md).

Jellyfin's apps for phones, TVs and media players cannot give the proxy's login. For them, turn the proxy's login off on this instance. Jellyfin's own login then stands alone:

```sh
sudo brrito install jellyfin --set basic_auth=false
```

In the app, give the server's address with the path, such as `https://seedbox.example.com/jellyfin`.

## Config and data

| Path | What it is |
|---|---|
| `~/.config/jellyfin/config/` | Jellyfin's settings: `system.xml`, `network.xml`, `encoding.xml` and more |
| `~/.config/jellyfin/data/` | The database `jellyfin.db`, with the users, the libraries and what Jellyfin knows of each item |
| `~/.config/jellyfin/metadata/` | Images and metadata Jellyfin fetched for the libraries |
| `~/.config/jellyfin/plugins/` | Plugins installed from Jellyfin's catalog |
| `~/.config/jellyfin/root/` | Jellyfin's own record of the libraries' folders |
| `~/.config/jellyfin/cache/` | Images and transcodes in progress |
| `~/.config/jellyfin/log/` | Jellyfin's own logs. `brrito logs jellyfin` shows the service's |
| `~/.config/jellyfin/brrito-start.sh` | The script that sets the port, address and base URL and starts Jellyfin. brrito writes it again on every apply |
| `~/.config/jellyfin/.aspnet/`, `.cache/`, `.config/` | What Jellyfin keeps in its home, which is the config directory: ASP.NET's data protection keys, fontconfig's cache and subtitle dictionaries |

A second instance named `jellyfin-kids` has its files in `~/.config/jellyfin-kids/`.

The config directory has mode `0700`. Jellyfin reads your media as the owner, so the owner needs read access to the libraries' directories.

Before changing the version, brrito stops Jellyfin and copies `jellyfin.db` and the config files `system.xml`, `network.xml` and `encoding.xml`, and restores them if the new version fails to start. See [Upgrades and versions](upgrades.md).

## Limits

- Hardware transcoding is not set up: brrito adds the owner to no `render` or `video` group and passes no device into the container. Jellyfin transcodes in software.
- Jellyfin does not update its server itself, and only brrito changes its version. Plugins install and update from Jellyfin's plugin catalog as usual.
- A remove without `--purge` keeps the config directory, with the database and the users. `--purge` deletes all of it.
