# netronome

[netronome](https://netrono.me) runs network speed tests, traceroutes, packet loss monitors and DNS monitors on a schedule, and keeps their history. brrito runs it under systemd as the instance's owner.

```sh
sudo brrito install netronome
```

brrito downloads netronome's own Linux release, pinned by sha256. `--source image` runs netronome's own image, `ghcr.io/autobrr/netronome`, under Podman instead. See [Containers and Podman](containers.md).

## Login

netronome has one user, and opens its sign-up page to whoever visits first while it has none. brrito signs the owner up as soon as netronome first answers:

- The username is the instance's owner.
- brrito generates the password. Print it with `sudo brrito secret netronome webui_password`.

For a second or two during the first install, between netronome's first answer and the sign-up, anyone who reaches netronome could sign up first. netronome listens on `127.0.0.1` unless `--set host=` overrides it, and its route is already on the proxy, so that is the users of the machine and anyone who has the proxy's login, or anyone at all with `--set basic_auth=false`.

If the sign-up finds a user already there, it leaves that user alone and the install still succeeds, so that an install over an earlier instance's database keeps its login. A user someone else signed up in that window stays too, and the owner cannot sign in. After the first install, check that you can sign in as the owner.

To choose the password yourself, see [Supplying your own secrets](secrets.md#supplying-your-own-secrets). netronome takes 72 bytes at most, and the install fails on a longer one.

netronome's own `change-password` command changes it later. Run it as the owner, with the password on its standard input:

```sh
# from the download
sudo -u <owner> /var/lib/brrito/instances/<owner>/netronome/current/bin/netronome change-password <owner> --config /home/<owner>/.config/netronome/config.toml
# from the image
sudo podman exec -i brrito-netronome netronome change-password <owner> --config /data/config.toml
```

`brrito secret` goes on printing the password brrito generated.

brrito also generates the secret netronome signs its session cookies with, so a sign-in outlives a restart.

## Web UI address

netronome listens on `127.0.0.1`, on port `7575` unless `--set port=` names another: `http://127.0.0.1:7575/`.

### Behind nginx or Caddy

With a proxy installed, netronome is served at `http://your-host/netronome/`, behind the proxy's login and then netronome's own. netronome does not redirect: once it has a route, its web UI and API on port `7575` move under `/netronome/` as well, and move back when the proxy is removed.

Leave `auth.whitelist` in `config.toml` without loopback. Every request through the proxy comes from `127.0.0.1`, and netronome lets a request from a whitelisted network in without a login.

## Tests that run a program

netronome runs a program for some of its tests, and finds it on its `PATH`:

| Test | Program | Native install | Image |
|---|---|---|---|
| Speedtest.net | None | Works | Works |
| iperf3 | `iperf3`, and `ping` for the latency | brrito installs `iperf3` and `iputils-ping` from `apt` | In the image |
| LibreSpeed | `librespeed-cli` | No release ships it. Put it in `/usr/local/bin` yourself | In the image |
| Traceroute | `traceroute` | brrito installs it from `apt` | In the image |
| Packet loss | `mtr`, or netronome's own ICMP without it | brrito installs `mtr-tiny` from `apt` | In the image |

MTR and ping want a raw socket, which root or the `CAP_NET_RAW` capability opens. brrito gives an owner's app no capability:

- **Native.** `mtr-packet` brings its own privilege on every supported release, so packet loss monitors run MTR. `ping` brings its own too, except on Debian 13, where it sends ICMP only for the groups in `net.ipv4.ping_group_range`. Debian's `linux-sysctl-defaults` package sets the range to every group. brrito does not install it, since it changes settings of the whole machine.
- **Image.** MTR in the image has no privilege of its own, and fails for the owner. ping, and a packet loss monitor without MTR, send ICMP without a raw socket, which works where `net.ipv4.ping_group_range` on the machine covers the owner's group. The container shares the machine's network, and so its setting.

## Config

| Path | What it is |
|---|---|
| `~/.config/netronome/config.toml` | Every setting. brrito writes the file once and then leaves it to you |
| `~/.config/netronome/db/netronome.db` | The login, the schedules, the monitors and every result. netronome opens `db/` to other users at each start, and `~/.config/netronome` keeps them out |

brrito sets these on the service, and they win over the file at every start: the address, the port, and `check_for_updates`, which is off. While a proxy serves the instance the base URL is set there too, and without one `base_url` in the file counts. Change the address and the port with `--set`, not in the file, and restart netronome after editing the file:

```sh
sudo brrito restart netronome
```

netronome migrates its database the first time a new version starts. Before an upgrade brrito copies `netronome.db`, and puts it back if the new version does not start.

## Limits

- A remove without `--purge` keeps the config directory, with the database in it. `--purge` deletes it.
- netronome's agents, Tailscale discovery and OIDC sign-in are left to `config.toml`. An agent listens on a port of its own, which brrito does not manage.
- `netronome update` cannot replace the program brrito installed. Change versions with `brrito upgrade`.
