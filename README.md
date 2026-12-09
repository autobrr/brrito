# bale

A seedbox app installer for Debian and Ubuntu. bale installs, upgrades, repairs and removes apps such as qBittorrent, Sonarr and autobrr from declarative recipes, natively under systemd or in containers.

bale is a successor to [swizzin](https://github.com/swizzin/swizzin)'s `box`, written in Go.

> [!WARNING]
> bale is in early development and cannot install anything yet. The only command is `bale version`.

## Goals

- One CLI to install, upgrade, repair and remove seedbox apps.
- Native and container installs from the same recipe.
- Unattended installs from a single config file.
- Several versions and instances of an app side by side.
- An end-to-end test for every recipe.
- Import of an existing swizzin install.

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
