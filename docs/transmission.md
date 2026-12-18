# Transmission

Transmission is a BitTorrent client with a web UI and an RPC that other programs drive it through. brrito runs `transmission-daemon` under systemd as the instance's owner.

```sh
sudo brrito install transmission
```

## The install compiles Transmission

Transmission publishes no Linux programs to download, so brrito builds it from Transmission's source release, which the recipe pins by sha256. A build takes three to five minutes on four CPUs. See [Building from source](builds.md) for the builders, the build log and your own patches.

- Without Podman, the build runs on the host builder against the release's curl and OpenSSL. This works on all five supported releases.
- With Podman installed, the build runs in an Alpine container and gives static programs. `--set builder=host` picks the host builder instead.
- In an LXC or Incus container the host builder usually refuses. Install Podman first there. Debian 12 and Ubuntu 22.04 have no Podman that brrito can use, so Transmission does not install in such a container on those two releases.
- There is no container image of Transmission, so `--source image` is refused.

`transmission-remote` is built with the daemon. It is at `/var/lib/brrito/instances/<owner>/transmission/current/bin/transmission-remote`. Give it the instance's address as a URL with no slash at the end, and the login:

```sh
transmission-remote http://127.0.0.1:9091/transmission --auth <owner>:<password> --list
```

## Login

The web UI and the RPC ask for a login, on every path:

- The username is the instance's owner.
- brrito generates the password. Print it with `sudo brrito secret transmission`.

Transmission's RPC can make it run a script as its owner. Its port is open to every user of the machine, and its route on a proxy to whoever reaches the proxy. The login is all that is in front of both, so brrito starts Transmission with `--auth`: the login stays on even when `rpc-authentication-required` is `false` in `settings.json`.

To choose the password yourself, see [Supplying your own secrets](secrets.md#supplying-your-own-secrets). Do not choose one that starts with `{` and is 41 characters or longer: Transmission reads such a value as an already hashed password, and no login matches it.

## Web UI and RPC addresses

Transmission listens on `127.0.0.1` only, on port `9091` unless `--set rpc_port=` names another. It serves everything under the instance's name:

| | Address |
|---|---|
| Web UI | `http://127.0.0.1:9091/transmission/web/` |
| RPC | `http://127.0.0.1:9091/transmission/rpc` |

A second instance named `transmission-racing` answers under `/transmission-racing/` on its own port.

In Sonarr, Radarr and other programs that ask for a **URL Base** for Transmission, enter `/<instance>/`, which is `/transmission/` for the first instance.

### Behind nginx or Caddy

With a proxy installed, the same paths are served on the proxy: `http://your-host/transmission/web/`. Transmission's path is the same with and without a proxy, so a proxy that is installed or removed does not restart it.

The proxy's HTTP basic auth is not in front of this route. Transmission's login is HTTP basic auth too, and a browser sends one such login per site, so the proxy passes Transmission's through and asks for none of its own. `--set basic_auth=` is refused for Transmission.

See [Proxies and TLS](proxies.md) before reaching the route from another machine: without a domain the login crosses the network unencrypted.

## Config and downloads

| Path | What it is |
|---|---|
| `~/.config/transmission/settings.json` | Every setting. brrito writes the file once and then leaves it to Transmission |
| `~/.config/transmission/torrents/`, `resume/` | Transmission's state for each torrent |
| `~/.config/transmission/downloads/` | Where data goes unless a torrent or your settings name another directory |

Transmission writes `settings.json` when it stops, over any change made while it ran. To edit the file by hand:

```sh
sudo systemctl stop brrito-transmission
# edit ~/.config/transmission/settings.json
sudo brrito restart transmission
```

brrito passes four settings on the command line, and they win over the file at every start: the RPC's address `127.0.0.1`, the RPC port, the peer port, and that the RPC asks for its login. Change the ports with `--set`, not in the file.

brrito's first `settings.json` turns port forwarding off (`port-forwarding-enabled`). Turn it on in the web UI if the machine is behind a router that speaks UPnP or NAT-PMP.

Before an upgrade brrito copies `settings.json`, and puts it back if the new version does not start.

## Peer port

The port for peers is the `peer_port` input. It is open on every address of the machine, and brrito picks a free one unless you set it:

```sh
sudo brrito install transmission --set peer_port=51413
```

## Limits

- A remove without `--purge` keeps the config directory, with the torrents and the downloads in it. `--purge` deletes them.
- brrito checks that Transmission is up by asking it without a login, and the `401` is the answer it counts as healthy. Transmission logs each such check as a failed authentication. Leave `anti-brute-force-enabled` off: with it on, those checks count toward the limit after which Transmission refuses every login until it restarts.
- A password changed in `settings.json` stays in the app, and `brrito secret transmission` goes on printing the one brrito generated.
