# Transmission

Transmission is a BitTorrent client with a web UI and an RPC that other programs drive it through. brrito runs `transmission-daemon` under systemd as the instance's owner.

```sh
sudo brrito install transmission
```

Transmission publishes no Linux programs, so brrito downloads ones it built itself: static programs and the web UI from Transmission's source release, published in [autobrr/brrito-builds](https://github.com/autobrr/brrito-builds) and pinned by sha256. They run on all five supported releases, in an LXC or Incus container too, and the install compiles nothing.

- `--source build` compiles Transmission on your machine instead, for your own patches. See [Building from source](builds.md).
- There is no container image of Transmission, so `--source image` is refused.
- A Transmission that brrito compiled at install, before the download existed, stays on its build and compiles again at each upgrade. To move it to the download, run `sudo brrito remove transmission` without `--purge` and install it again. It keeps its settings and its torrents.

`transmission-remote` comes with the daemon. It is at `/var/lib/brrito/instances/<owner>/transmission/current/bin/transmission-remote`. Give it the instance's address as a URL with no slash at the end, and the login:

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
