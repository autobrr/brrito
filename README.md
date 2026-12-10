# bale

A seedbox app installer for Debian and Ubuntu. bale installs, upgrades, repairs and removes apps such as qBittorrent, Sonarr and autobrr from declarative recipes, natively under systemd or in containers.

bale is a successor to [swizzin](https://github.com/swizzin/swizzin)'s `box`, written in Go.

> [!WARNING]
> bale is in early development. It installs two apps, autobrr and qBittorrent, and its commands and file layout will still change.

## Goals

- One CLI to install, upgrade, repair and remove seedbox apps.
- Native and container installs from the same recipe.
- Unattended installs from a single config file.
- Several versions and instances of an app side by side.
- An end-to-end test for every recipe.
- Import of an existing swizzin install.

## Usage

bale runs as root. An app runs as the user named with `--owner`, which defaults to the user who ran `sudo`.

```sh
sudo bale install autobrr --owner ze0s   # install, or change an installed app
sudo bale install autobrr --dry-run      # print what would change
sudo bale list                           # installed apps
sudo bale status autobrr                 # one app, and whether it answers
sudo bale logs autobrr                   # its last log lines
sudo bale doctor                         # check every app and change nothing
sudo bale repair autobrr                 # put back what doctor reports
sudo bale remove autobrr                 # remove, keeping config and data
sudo bale remove autobrr --purge         # remove config and data too
```

A second instance of an app takes a name of its own, and bale picks a free port for it.

```sh
sudo bale install autobrr --name autobrr2
```

Some apps come in variants, such as the libtorrent line qBittorrent is built against. `--set` picks one, and `--version` picks the version.

```sh
sudo bale install qbittorrent --name qbittorrent-racing --version 5.3.0 --set libtorrent=1.2
```

`--url` installs a build of your own in place of the one the recipe pins, from an https URL or an absolute path on the machine. It needs `--sha256`, and `--version` names it. The instance keeps the build until `--url` names another one or `--version` picks one the recipe pins.

```sh
sudo bale install qbittorrent --name qbittorrent-racing --url /root/qbittorrent-nox --sha256 <sha256> --version 5.3.1-own
```

An install that fails puts back everything it changed. Every command runs without a terminal, and `--output=json` prints JSON in place of text.

## Building

bale needs the Go version named in `go.mod`.

```sh
make build
./bin/bale version
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

AGPL-3.0-or-later. See [LICENSE](LICENSE).
