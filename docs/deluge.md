# Deluge

Deluge is a BitTorrent client made of two programs: `deluged`, the daemon that holds the torrents, and `deluge-web`, the web UI, which is a client of the daemon. brrito runs both under one systemd unit, `brrito-deluge.service`.

```sh
sudo brrito install deluge
```

## The install builds Deluge

Deluge publishes no program for a server to download, so brrito builds a bundle on the machine. A build takes about seven minutes on four CPUs and the bundle is about 200 MB in brrito's store. See [Building from source](builds.md) for the build log and your own patches.

The bundle holds:

- A Python of its own, [python-build-standalone](https://github.com/astral-sh/python-build-standalone)'s CPython 3.12. The release's Python is not used and no package is installed into it.
- Deluge and the Python packages it imports, as the wheels the recipe pins by sha256. brrito fetches each one itself and `pip` looks nothing up.
- libtorrent's Python binding, compiled from libtorrent's and Boost's source releases. It uses the release's OpenSSL and C++ runtime.

Where it builds:

- The build runs on the host builder, on all five supported releases. Deluge has no container builder, so an installed Podman changes nothing.
- In an LXC or Incus container the host builder usually refuses. Use `--source image` there.
- `--source image` runs Deluge from the `ghcr.io/swizzin/deluge` image and compiles nothing. See [Containers and Podman](containers.md).

A patch of your own applies to the `libtorrent` or `boost` source, in `/etc/brrito/patches/deluge/libtorrent/` or `/etc/brrito/patches/deluge/boost/`. Deluge itself and its Python packages are wheels, which brrito does not unpack, so brrito refuses a patch for them.

## libtorrent line

Deluge runs on libtorrent 2.1 unless you pick 1.2, which some private trackers require:

```sh
sudo brrito install deluge --set libtorrent=1.2
```

Changing the line of an installed instance builds the other bundle, or pulls the other image, and keeps the config and the torrents.

## Web UI and password

The web UI listens on `127.0.0.1`, on the `web_port` input, `8112` unless you set it. Deluge's web UI has a password and no user name. brrito generates the password and writes its hash into `web.conf` before Deluge starts for the first time, so the instance never accepts Deluge's default password `deluge`.

```sh
sudo brrito secret deluge
```

- Change the password in the web UI under **Preferences > Interface**. brrito does not learn the new one, and `brrito secret deluge` keeps printing the first.
- Behind nginx or Caddy the web UI is at `/deluge/`. The proxy's login comes first and Deluge's own after it. See [Proxies and TLS](proxies.md).
- The web UI connects to its own daemon at every start. The Connection Manager lists it as `brrito`. That list is the file `hostlist.conf`, which brrito writes, so a daemon you add there is gone after the next `brrito apply`.

## Daemon port

The daemon listens for clients on `127.0.0.1`, on the `daemon_port` input, `58846` unless you set it. A client such as Deluge's desktop app or autobrr logs in with a user from the `auth` file in the config directory.

- Add a user of your own as a line `name:password:10` in `~/.config/deluge/auth`, then run `sudo brrito restart deluge`. Leave the `localclient` line, which the web UI uses.
- The config directory has mode `0700`, so another user of the machine cannot read `auth`. Do not loosen it: whoever has a login can make Deluge run any program as its owner, through the Execute plugin.
- To let other machines reach the daemon, turn on **Preferences > Daemon > Allow Remote Connections** and restart. The daemon then listens on every address, and its logins are all that protects it.

## Peer port

The port for peers is the `peer_port` input. It is open on every address of the machine, and brrito picks a free one unless you set it:

```sh
sudo brrito install deluge --set peer_port=51413
```

brrito refuses a port that is in use when you install. If another program takes the port later, Deluge starts without it and reports nothing, and `brrito status` still says healthy.

## Config and downloads

| Path | What it is |
|---|---|
| `~/.config/deluge/core.conf` | The daemon's settings. brrito writes the file once and then leaves it to Deluge |
| `~/.config/deluge/web.conf` | The web UI's settings, with the password's hash. Written once as well |
| `~/.config/deluge/auth` | The daemon's logins, which Deluge creates |
| `~/.config/deluge/hostlist.conf` | The daemon the web UI connects to. brrito writes it again on every apply |
| `~/.config/deluge/brrito-start.sh` | The script that starts both programs. brrito writes it again on every apply |
| `~/.config/deluge/state/` | Deluge's state for each torrent |
| `~/.config/deluge/downloads/` | Where data goes unless a torrent or your settings name another directory |

A second instance named `deluge-racing` has its files in `~/.config/deluge-racing/`.

brrito passes the settings that belong to the instance at every start, so these have no effect when you change them in the web UI or in the files:

- The three ports. Change them with `--set web_port=`, `--set daemon_port=` and `--set peer_port=`.
- The address the web UI listens on, which is `127.0.0.1`, and the path it is served under.

Everything else is yours to set in the web UI. brrito turns off UPnP, NAT-PMP and the check for a new Deluge release in the `core.conf` it writes first.

## Limits

- The ten plugins that come with Deluge are in the bundle. A plugin of your own has to be an `.egg` built for Python 3.12.
- The bundle uses the OpenSSL and C++ runtime of the release it was built on, and belongs to that release.
- If either program ends, the unit ends and systemd starts both again.
- A remove without `--purge` keeps the config directory, with the torrents' state and the downloads in it. `--purge` deletes all of it.
