# rTorrent

rTorrent is a BitTorrent client without a web UI of its own. Other programs drive it over XML-RPC. brrito runs it as a daemon under systemd, with no `screen` or `tmux` around it.

```sh
sudo brrito install rtorrent
```

## The install compiles rTorrent

rTorrent publishes no programs to download, so brrito builds it from rTorrent's and libtorrent's source releases, which the recipe pins by sha256. A build takes about five minutes on four CPUs. See [Building from source](builds.md) for the builders, the build log and your own patches.

- Without Podman, the build runs on the host builder against the release's curl and OpenSSL. This works on all five supported releases.
- With Podman installed, the build runs in an Alpine container and gives one static program. `--set builder=host` picks the host builder instead.
- In an LXC or Incus container the host builder usually refuses. Install Podman first there. Debian 12 and Ubuntu 22.04 have no Podman that brrito can use, so rTorrent does not install in such a container on those two releases.
- `--source image` runs rTorrent from the `ghcr.io/swizzin/rtorrent` image and compiles nothing. See [Containers and Podman](containers.md).

## The XML-RPC socket

rTorrent listens for XML-RPC as SCGI on a Unix socket in its config directory:

```text
~/.config/rtorrent/rpc.socket
```

A second instance named `rtorrent-racing` has its socket in `~/.config/rtorrent-racing/`.

- XML-RPC has no login. Whoever can connect to the socket can make rTorrent run any command as its owner.
- The config directory has mode `0700`, so only the owner and root can reach the socket. Do not loosen the directory's mode, and do not move the socket to a TCP port with `network.scgi.open_port`.
- rTorrent has no HTTP port, so brrito gives it no route behind nginx or Caddy. A client that speaks SCGI to a Unix socket connects directly.
- [ruTorrent](rutorrent.md) is such a client. Install it for a web UI.
- brrito counts the instance as healthy when the socket accepts a connection.

## Config, session and downloads

| Path | What it is |
|---|---|
| `~/.config/rtorrent/rtorrent.rc` | Your settings. brrito writes the file once and then leaves it to you |
| `~/.config/rtorrent/session/` | rTorrent's state for each torrent |
| `~/.config/rtorrent/downloads/` | Where data goes unless a torrent or your config names another directory |
| `~/.config/rtorrent/rutorrent/` | The profile of a [ruTorrent](rutorrent.md) that drives this rTorrent. Without one it holds an empty `torrents` directory |
| `~/.config/rtorrent/php/environment.ini` | A PHP setting for the scripts ruTorrent has rTorrent run. brrito rewrites it on every apply |

brrito passes the settings that belong to the instance on rTorrent's command line and does not read `~/.rtorrent.rc`. The comments at the top of `rtorrent.rc` list them:

- The session and downloads directories are set before `rtorrent.rc` is read. A line in the file changes them.
- The daemon mode, the socket and the peer port are set after it. A line in the file has no effect on them.

Run `sudo brrito restart rtorrent` after editing the file.

rTorrent's unit also carries a few `RU_*` environment variables and `PHP_INI_SCAN_DIR`. They tell the PHP scripts of ruTorrent's plugins, which rTorrent runs itself, where the socket and the profile are. They do nothing on a machine without ruTorrent.

rTorrent opens one SCGI socket. A second `network.scgi.open_local` or a `network.scgi.open_port` in `rtorrent.rc` keeps it from starting.

## Peer port

The port for peers is the `peer_port` input. It is open on every address of the machine, and brrito picks a free one unless you set it:

```sh
sudo brrito install rtorrent --set peer_port=51413
```

## Limits

- The config directory's path cannot contain a comma, and the socket's path cannot be longer than 107 bytes. brrito refuses a path that is too long before it changes anything.
- A remove without `--purge` keeps the config directory, with the session, the downloads and ruTorrent's profile in it. `--purge` deletes all of it.
- brrito refuses to remove an rTorrent that a ruTorrent instance names.
