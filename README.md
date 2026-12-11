# bale

A seedbox app installer for Debian and Ubuntu. bale installs, upgrades, repairs and removes apps such as qBittorrent, Sonarr and autobrr from declarative recipes, natively under systemd or in containers.

bale is a successor to [swizzin](https://github.com/swizzin/swizzin)'s `box`, written in Go.

> [!WARNING]
> bale is in early development. It installs seven apps, autobrr, qBittorrent, Sonarr, Radarr, Prowlarr, qui and nginx, and its commands and file layout will still change.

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
sudo bale apply                          # make the machine match bale.toml
```

A second instance of an app takes a name of its own, and bale picks a free port for it.

```sh
sudo bale install autobrr --name autobrr2
```

Some apps come in variants, such as the libtorrent line qBittorrent is built against. `--set` picks one, and `--version` picks the version.

```sh
sudo bale install qbittorrent --name qbittorrent-racing --version 5.3.0 --set libtorrent=1.2
```

Only bale changes the version of an app it downloads. Sonarr's, Radarr's, Prowlarr's and qui's web UIs offer no updates: bale turns their updaters off, and none of them can write to where bale keeps the program.

Sonarr installs its version 5 pre-release, and `--version 4.0.20.3014` picks version 4. An instance keeps its version until `--version` names another. Sonarr, Radarr and Prowlarr migrate their database at the first start of a new version, and bale makes no backup before it changes a version, so back up first, from System, Backup in the app's web UI. Don't move a Sonarr instance from 5 back to 4: bale does it and reports it healthy, but Sonarr 4 then fails to save some settings to the database 5 migrated.

`--url` installs a build of your own in place of the one the recipe pins, from an https URL or an absolute path on the machine. It needs `--sha256`, and `--version` names it. The instance keeps the build until `--url` names another one or `--version` picks one the recipe pins.

```sh
sudo bale install qbittorrent --name qbittorrent-racing --url /root/qbittorrent-nox --sha256 <sha256> --version 5.3.1-own
```

bale makes an app's secrets at its first install, such as the passwords of qBittorrent's, Sonarr's, Radarr's and Prowlarr's web UIs, whose user is the owner, the API keys of Sonarr, Radarr and Prowlarr, and the secret qui encrypts the qBittorrent passwords it stores with. They are kept for root alone, and `bale secret` prints them. To pick one yourself, put it in a file or in the environment as `BALE_SECRET_<NAME>`, never on the command line. sudo leaves the environment behind unless `--preserve-env` names the variable. An instance keeps its secrets, and a remove without `--purge` keeps them with the config. bale writes these apps' configs, and sets Prowlarr's login through its API, once and leaves them to the app, so a password changed in qBittorrent's web UI, or a key reset in Sonarr's, Radarr's or Prowlarr's, stays with the app, and `bale secret` goes on printing the one bale made.

```sh
sudo bale secret qbittorrent
sudo bale install qbittorrent --secret-file webui_password=/root/qbittorrent-password
```

autobrr and qui have no user until the first visit to their web UI, and whoever visits first makes it. Both listen on 127.0.0.1 alone unless `--set host=` says otherwise, so sign up, through an SSH tunnel for one, before you open them to the network.

Some apps need packages from the distro's repos, such as a library. bale installs the missing ones with apt and never removes a package. Once no app needs a package bale installed, bale marks it as installed automatically, and `apt autoremove` takes it when nothing else depends on it. A package someone installed by hand before bale stays as it was.

nginx is itself a package from the distro's repos. bale installs it once for the machine, under the unit the package ships, so it has no owner, takes no `--name` or `--version`, and apt upgrades it with the rest of the machine. bale takes nginx as up when its unit runs, and asks it for no page, since what it serves is yours to set. A remove stops nginx and keeps it off at boot, leaves its config under `/etc/nginx`, with `--purge` too, and hands the package to `apt autoremove` unless it was installed before bale.

```sh
sudo bale install nginx
```

An install that fails puts back everything it changed, short of removing a package it installed, which it marks as installed automatically. One exception: when the hook that runs once an app answers fails on an app that was installed before, the rest of the change stays, since the app may have moved its data on to the new version, and the next install or repair runs the hook again. Every command runs without a terminal, and `--output=json` prints JSON in place of text.

### bale.toml

`/etc/bale/bale.toml` lists the apps a machine should have, as `bale install` was asked for them: the recipe, the owner, and any name, version, custom build and `--set` values. An app with no owner, as nginx, has none in the file. It holds no secret. `bale install` and `bale remove` write it, and the first of them writes it from what is installed. A remove that fails partway leaves the app out of the file and says how to finish it, and until then the next apply removes the rest, keeping config and data. When bale changes the file it writes all of it again, and a comment in it does not survive.

```toml
schema = 1

[[instance]]
recipe = "autobrr"
owner  = "ze0s"

[[instance]]
recipe  = "qbittorrent"
owner   = "ze0s"
name    = "qbittorrent-racing"
version = "5.3.0"

[instance.set]
libtorrent = "1.2"

[[instance]]
recipe = "nginx"
```

`bale apply` makes the machine match the file. It installs each app the file lists as `bale install` would, then removes, keeping config and data, each app the file no longer lists. If an app fails, it is put back as it was, the others still run, and the removes wait for an apply where every app succeeds. So a typo in a name never removes an app, and an app that takes the port or the name of one the file drops needs a `bale remove` of that one first. A hook that fails on an app that was installed before leaves the rest of its change in place, and runs again at the next apply. A second apply with nothing changed changes nothing. `--config` applies another file and keeps it as `/etc/bale/bale.toml`, which sets up a new machine in one command:

```sh
sudo bale apply --config /root/bale.toml --dry-run
sudo bale apply --config /root/bale.toml
```

The environment gives secrets, as `BALE_SECRET_<NAME>`, that an app does not have yet. An app keeps the secrets it has, through a remove without `--purge` too.

bale applies the file as root, so it reads the file only when root owns it and no one else can write it, and refuses a symlink, since it writes the file whole. It checks the file and not `/etc/bale`, so keep that directory root's too. When bale writes the file for the first time, from what is installed, an input or variant goes in only where it is not the recipe's default.

### Exit status

A script can tell input it has to fix from a failure on the machine:

| Status | Meaning |
|---|---|
| 0 | Done. |
| 1 | Failed on the machine, or bale could not finish, such as when another bale holds the lock. A retry may get past it. |
| 2 | bale refused the input: a command, flag or argument, `bale.toml`, or a value the recipe or the machine does not take, such as a version the recipe does not have, a port in use, or an owner who is not there. bale changes nothing for what it refuses. |

`bale apply` exits 2 when every app that failed was refused for what the file asks, and 1 when any failed on the machine. The apps that applied stay applied either way. `bale repair` and `bale status` read what they need from state, so they exit 1 when the machine changed under an app, such as an owner whose home moved.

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
