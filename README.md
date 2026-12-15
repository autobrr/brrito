# brrito

A seedbox app installer for Debian and Ubuntu. brrito installs, upgrades, repairs and removes apps such as qBittorrent, Sonarr and autobrr from declarative recipes, natively under systemd or in containers.

brrito is a successor to [swizzin](https://github.com/swizzin/swizzin)'s `box`, written in Go.

> [!WARNING]
> brrito is in early development. It installs eight apps, autobrr, qBittorrent, Sonarr, Radarr, Prowlarr, qui, nginx and Caddy, and Podman as the container runtime. Its commands and file layout will still change.

## Goals

- One CLI to install, upgrade, repair and remove seedbox apps.
- Native and container installs from the same recipe.
- Unattended installs from a single config file.
- Several versions and instances of an app side by side.
- An end-to-end test for every recipe.
- Import of an existing swizzin install.

## Install

brrito runs on Debian 12 and 13 and Ubuntu 22.04, 24.04 and 26.04, on x86_64 and arm64.

```sh
curl -fsSL https://github.com/autobrr/brrito/releases/latest/download/install.sh | sudo sh
```

The script downloads the latest release for the machine's architecture, checks the archive against the release's sha256 checksums, and puts `brrito` in `/usr/local/bin`. It asks nothing and needs no terminal, so it runs from cloud-init or over ssh as it is. On another distro or architecture it stops and installs nothing, and so it does when the checksum is off. Run it again to move to a newer release.

`--version` installs one release and no other:

```sh
curl -fsSL https://github.com/autobrr/brrito/releases/latest/download/install.sh | sudo sh -s -- --version 0.1.0
```

| Flag | Environment | What it sets |
|---|---|---|
| `--version` | `BRRITO_VERSION` | The release to install, such as `0.1.0`. The latest when unset. |
| `--install-dir` | `BRRITO_INSTALL_DIR` | Where the binary goes. `/usr/local/bin` when unset. |
| `--base-url` | `BRRITO_BASE_URL` | Where the releases are, for a mirror. `https://github.com/autobrr/brrito/releases` when unset. |

sudo leaves the environment behind, so with `sudo sh` use the flags, or put the variable after `sudo`.

To install by hand, download the archive for your architecture and `checksums.txt` from the [releases](https://github.com/autobrr/brrito/releases), run `sha256sum --check --ignore-missing checksums.txt`, and copy `brrito` out of the archive to `/usr/local/bin`.

## Usage

brrito runs as root. An app runs as the user named with `--owner`, which defaults to the user who ran `sudo`.

```sh
sudo brrito init                           # set the machine up by answering a few questions
sudo brrito install autobrr --owner ze0s   # install, or change an installed app
sudo brrito install autobrr --dry-run      # print what would change
sudo brrito list                           # installed apps
sudo brrito status autobrr                 # one app, and whether it answers
sudo brrito logs autobrr                   # its last log lines
sudo brrito restart autobrr                # restart it, and wait for it to answer
sudo brrito doctor                         # check every app and change nothing
sudo brrito repair autobrr                 # put back what doctor reports
sudo brrito remove autobrr                 # remove, keeping config and data
sudo brrito remove autobrr --purge         # remove config and data too
sudo brrito upgrade                        # move every app to the newest version
sudo brrito apply                          # make the machine match brrito.toml
sudo brrito renew                          # renew the certificates that are due
```

`brrito init` is the quickest way to set a machine up. It asks which user the apps run as, which apps to have, which proxy to put them behind, nginx, Caddy or none, with the user of its login, a domain and an email for the certificate, and which libtorrent line qBittorrent is built against. Then it shows the `brrito.toml` the answers make and what an apply of it would change, asks, writes the file and applies it as `brrito apply` does. It ends with the address of each app and the commands that print the secrets.

```sh
sudo brrito init
sudo brrito init --dry-run                 # ask, show the file and the plan, and change nothing
sudo brrito init --yes                     # apply without the last question
```

Run it again to change the machine: the questions come filled in with what is there, and an app you uncheck is removed, with its config and data left in place. Picking the other proxy removes the one that is there and installs the one you picked, with the login's user, the domain and the email carried over. When there is anything to remove, the last question names it, and enter alone answers no.

`brrito init` changes the owner's apps that go by their recipe's name, and the proxy. Every other entry of `brrito.toml` stays as it is: another owner's app, a second instance under a name of its own, a build from `--url`. What it does not ask for keeps the value the file has, or the recipe's default, so versions, ports and the other inputs are still `brrito install`'s or the file's to set. It does not move apps to another owner.

It needs a terminal, and exits 2 without one: to set a machine up unattended, write `brrito.toml` and run `brrito apply --config`. `BRRITO_ACCESSIBLE=1 brrito init` asks the same questions as plain lines, one answer a line, which a screen reader can follow.

A second instance of an app takes a name of its own, and brrito picks a free port for it.

```sh
sudo brrito install autobrr --name autobrr2
```

Some apps come in variants, such as the libtorrent line qBittorrent is built against. `--set` picks one, and `--version` picks the version.

```sh
sudo brrito install qbittorrent --name qbittorrent-racing --version 5.3.0 --set libtorrent=1.2
```

Only brrito changes the version of an app it downloads. Sonarr's, Radarr's, Prowlarr's and qui's web UIs offer no updates: brrito turns their updaters off, and none of them can write to where brrito keeps the program.

`--version` takes a version, a line of versions such as `5.3`, or `latest`, and an install with none takes the newest. An app keeps the version it runs through every install, apply and repair, also once a newer brrito pins a newer one. `sudo brrito upgrade` is what moves apps on: all of them, or the ones it is given by name, each to the newest version its `--version` allows and never to an older one: an upgrade refuses a limit that is below what the app runs, and `brrito install --version` is what moves an app down. An app installed with a full version stays on it, one installed with `5.3` follows the 5.3 releases, and one installed with none, or with `latest`, follows the newest. `sudo brrito install <app> --version latest` lifts a limit set before. An app from a `--url` is left as it is, and so is nginx, which apt upgrades.

```sh
sudo brrito upgrade                              # every app
sudo brrito upgrade sonarr                       # one app
sudo brrito upgrade --dry-run                    # print what would change
sudo brrito install sonarr --version 4           # keep Sonarr on version 4
```

autobrr, qui, Sonarr, Radarr and Prowlarr migrate their database at the first start of a new version. Before brrito changes the version of one of them it stops the app and copies its database, and Sonarr's, Radarr's and Prowlarr's `config.xml` with it. When the new version does not come up, brrito puts the version before and those files back, and otherwise it drops the copy, so a backup from the app's web UI is still yours to make. Should brrito fail to put the files back, it leaves the app stopped and keeps the copy. The next `brrito repair` puts them back and starts the new version on them once more, and `brrito install <app> --version` with the version before starts that one on them. The copy sits under `/var/lib/brrito`, which needs room for it. qBittorrent has nothing copied.

Sonarr installs its version 5 pre-release, and `--version 4` installs version 4 and keeps it there. Don't move a Sonarr instance from 5 back to 4: brrito does it and reports it healthy, but Sonarr 4 then fails to save some settings to the database 5 migrated.

`--url` installs a build of your own in place of the one the recipe pins, from an https URL or an absolute path on the machine. It needs `--sha256`, and `--version` names it. The instance keeps the build until `--url` names another one or `--version` picks one the recipe pins.

```sh
sudo brrito install qbittorrent --name qbittorrent-racing --url /root/qbittorrent-nox --sha256 <sha256> --version 5.3.1-own
```

brrito makes an app's secrets at its first install, such as the passwords of qBittorrent's, Sonarr's, Radarr's and Prowlarr's web UIs, whose user is the owner, the API keys of Sonarr, Radarr and Prowlarr, and the secret qui encrypts the qBittorrent passwords it stores with. They are kept for root alone, and `brrito secret` prints them. To pick one yourself, put it in a file or in the environment as `BRRITO_SECRET_<NAME>`, never on the command line. sudo leaves the environment behind unless `--preserve-env` names the variable. An instance keeps its secrets, and a remove without `--purge` keeps them with the config. brrito writes these apps' configs, and sets Prowlarr's login through its API, once and leaves them to the app, so a password changed in qBittorrent's web UI, or a key reset in Sonarr's, Radarr's or Prowlarr's, stays with the app, and `brrito secret` goes on printing the one brrito made.

```sh
sudo brrito secret qbittorrent
sudo brrito install qbittorrent --secret-file webui_password=/root/qbittorrent-password
```

autobrr and qui have no user until the first visit to their web UI, and whoever visits first makes it. Both listen on 127.0.0.1 alone unless `--set host=` says otherwise, so sign up, through an SSH tunnel for one, before you open them to the network.

Some apps need packages from the distro's repos, such as a library. brrito installs the missing ones with apt and never removes a package. Once no app needs a package brrito installed, brrito marks it as installed automatically, and `apt autoremove` takes it when nothing else depends on it. A package someone installed by hand before brrito stays as it was.

brrito needs one package itself, `ca-certificates`, which it checks a server against when it downloads an app or asks for a certificate. A minimal image comes without it. brrito installs it before the first download, as a package of every app it downloads and of an nginx with a domain, so it shows in each of their plans and is handed back like any other. On a machine an earlier brrito set up, where apt holds `ca-certificates` for another package's sake, `brrito doctor` reports it until the next `sudo brrito apply` or `brrito repair`, which records it and restarts nothing.

nginx is itself a package from the distro's repos. brrito installs it once for the machine, under the unit the package ships, so it has no owner, takes no `--name` or `--version`, and apt upgrades it with the rest of the machine. brrito takes nginx as up when its unit runs.

```sh
sudo brrito install nginx
```

Once nginx is installed, an app whose recipe has a route is served on port 80 under `/<instance>/`, such as `http://your-host/autobrr/`. Every app brrito installs has one. An app installed after nginx gets its route with the install. One that was there before gets it from `sudo brrito apply`, which also tells the app its new base URL and restarts it. The app keeps listening on its own port, but its web UI is at the route from then on: an app that is told a base URL writes its links under it.

One login sits in front of every route, as HTTP basic auth. Its user is `brrito` unless `--set user=` names another, and `sudo brrito secret nginx` prints its password, which brrito makes at the install and nginx keeps as a bcrypt hash. An app keeps its own login behind it. `--set basic_auth=false` on an app's install takes the login off that app's route.

The API of Sonarr, Radarr and Prowlarr, and the calendar feed of Sonarr and Radarr, are open without that login, at `/<instance>/api` and `/<instance>/feed`: the app asks for its API key there, which is what an app or a calendar on another machine has. The feeds of Prowlarr's indexers stay behind the login, and an app on the same machine reaches them on Prowlarr's own port.

A qBittorrent that brrito installs from now on is set up for nginx. One from before routes has two things to change in its web UI, under Options, Web UI, or it answers 401 to a browser that reached nginx through a tunnel or on a port other than 80, and five failed logins through the route keep everyone from signing in for an hour: turn off "Enable Host header validation", and turn on "Enable reverse proxy support" with `127.0.0.1` as the trusted proxy.

Sonarr, Radarr and Prowlarr redirect a request on their own port to the same path under the base URL. qui does not: once it has a route, its API and its qBittorrent proxy on port 7476 are under `/qui/` too, so an app that calls `http://127.0.0.1:7476/proxy/...` has to call `http://127.0.0.1:7476/qui/proxy/...`, and the other way round once nginx is removed.

Without a domain brrito serves the routes over plain HTTP, so the login and everything behind it cross the network unencrypted. Give nginx the name the machine is reached by, and brrito gets a certificate for it from [Let's Encrypt](https://letsencrypt.org), serves the routes over HTTPS on port 443, and sends port 80 there:

```sh
sudo brrito install nginx --set domain=box.example.com --set email=me@example.com
sudo brrito install autobrr --owner me
sudo brrito secret nginx
```

Let's Encrypt asks the machine on port 80, under that name, for a file brrito puts there, so the name has to lead to this machine and port 80 has to be open to the internet, at the install and at every renewal. Port 443 has to be free: brrito's server takes the requests there that no other site names, so a site of your own cannot be the `default_server` on 443. Setting a domain agrees to the [terms of service](https://letsencrypt.org/repository/) of Let's Encrypt. `email` is optional, and is the address the authority may write to about the certificate. With a name that does not lead to the machine the install fails and is undone, and an nginx that was there keeps serving plain HTTP.

A timer, `brrito-renew.timer`, runs `brrito renew` twice a day, which gets the next certificate once a third of the time of the current one is left, thirty days for one that is good for ninety, and has nginx read it without a restart. `sudo brrito renew` does the same by hand, and until then `brrito doctor` reports a certificate that is due. A certificate that is gone, or whose key is lost, comes back with `sudo brrito repair nginx`. The timer runs the brrito that set it up, from where that brrito is, so run `sudo brrito apply` after moving brrito.

`--set https_redirect=false` keeps port 80 serving the routes next to port 443. `--set acme_server=` names another authority that speaks ACME and asks over HTTP, such as the staging one of Let's Encrypt, and a certificate from the authority before is replaced at once. Taking the domain away with `--set domain=` goes back to plain HTTP.

The certificate and its key are in `/var/lib/brrito/certificates/<domain>/`, the key readable by root alone, and brrito's account with the authority is in `/var/lib/brrito/acme/`. They stay through a remove of nginx and through an install that fails after the authority gave them, since an authority gives a name only so many certificates a week, and the next install with that domain serves with the certificate that is there. `--purge` removes them.

> [!WARNING]
> Until the proxy has a domain, reach port 80 through an SSH tunnel or a VPN, or put your own TLS in front.

brrito writes its part of nginx's config to `/etc/nginx/conf.d/brrito.conf`, `/etc/nginx/brrito/` and, with a domain, `/etc/nginx/conf.d/brrito-tls.conf`, and turns off the package's default site, since its own server takes the requests on port 80 that no other site names. A site of your own in `sites-enabled` or `conf.d` is served next to it. Every change is tested with `nginx -t` before nginx reloads, and a change nginx refuses is taken back, so a mistake in a file of yours stops brrito and never nginx. A remove is the exception: it goes through with a config nginx refuses, and nginx reads the result once the config loads again.

An nginx that an earlier brrito installed gets all of this at the next `sudo brrito apply`, which turns off the package's default site with the rest. If that site is what you serve on port 80, move it to a site of your own first.

A remove of nginx takes brrito's server and login away, turns the default site back on, stops nginx and keeps it off at boot. It leaves the package to `apt autoremove` unless it was installed before brrito, and leaves the rest of `/etc/nginx` alone, with `--purge` too. Before any of that it takes the routes away and tells each app that it is back on its own port, which restarts the app. An app that does not come up again keeps its route and stops the remove, so repair or remove that app first. Dropping nginx from `brrito.toml` and running `sudo brrito apply` does the same.

Caddy is the other proxy brrito installs. It serves the same routes behind the same kind of login as nginx and takes the same `--set` values, and it gets and renews its certificate itself.

```sh
sudo brrito install caddy --set domain=box.example.com --set email=me@example.com
sudo brrito secret caddy
```

A machine has one proxy, since the two take the same ports. brrito refuses to install the second and names the one that is there. To switch, name the other proxy in `brrito.toml` and run `sudo brrito apply`, or pick it in `brrito init`. brrito then removes the proxy that leaves, installs the other, and gives each app its route there. By hand it is `sudo brrito remove nginx`, `sudo brrito install caddy` and `sudo brrito apply`. The new proxy makes a password of its own. What the old one had stays as after any remove, so a switch back to nginx finds its password and its certificate.

brrito plans the new proxy before it removes the old one. A plan the engine refuses, such as a domain in upper case, stops the apply with nothing changed, and `brrito apply --dry-run` shows the same error. A proxy that fails later, while it installs, leaves the machine with no proxy until the next `sudo brrito apply`. That happens when its unit does not start, for one. brrito does not put the old proxy back, since the two take the same ports.

brrito downloads Caddy from its project's releases, as it downloads the apps, so `--version` and `sudo brrito upgrade` work on it. Caddy has no owner. It runs under `brrito-caddy.service` as a system user, `caddy`, that brrito makes for it. That user has no shell and no password. The unit gives it one privilege, to listen on ports below 1024, and keeps it and what it starts from getting another. A `caddy` user that is already there is used as it is when its home is `/var/lib/caddy`, and brrito refuses one with another home.

A `caddy` group can outlive its user: `--purge` removes the user, and the group stays when someone else was put into it. brrito then refuses to install Caddy, since the members of that group could read the hash of the login. `getent group caddy` shows who is in it, and `sudo groupdel caddy` removes it.

With a domain, Caddy asks the authority for the certificate once it runs, so the install is done before https answers, a few seconds later. The authority asks the machine under that name on port 80 or 443. With a name that does not lead to the machine the install still goes through. Caddy keeps asking, `sudo brrito logs caddy` shows what the authority said, and https works from when the name does. brrito keeps no certificate for a Caddy machine, sets up no timer, and `sudo brrito renew` has nothing to do there. `email`, `acme_server` and `https_redirect` mean what they mean for nginx.

Caddy keeps its certificates, their keys and its account with the authority in `/var/lib/caddy`. A remove keeps that directory and the `caddy` user, so the next install serves with the certificate that is there. `--purge` removes the directory, and the user if brrito made it.

brrito writes `/etc/caddy/Caddyfile` and the files under `/etc/caddy/brrito/`, and writes the Caddyfile whole, so a change you make to it is lost at the next apply. Every change is checked with `caddy validate` before Caddy reloads, and a change Caddy refuses is taken back. Caddy's admin API listens on no port. It is a socket, `/run/brrito-caddy/admin.sock`, that only root and the `caddy` user can open.

Podman is the container runtime, and comes from the distro's repos as nginx does: once for the machine, with no owner, `--name` or `--version`, and apt upgrades it. An app installed with `--source image` needs it.

```sh
sudo brrito install podman
```

brrito installs Podman with netavark, its network backend, and the firewall tool netavark needs on the release, so a container on Podman's own network starts. Podman has no service for brrito to keep up, so `brrito status podman` names no unit and `brrito list` shows no state. `brrito doctor` checks that its packages are there.

Debian 12 and Ubuntu 22.04 ship a Podman from before Quadlet, which is how a container runs under systemd, and brrito refuses to install Podman there. Apps install there from their downloads, as on every release.

A Podman that apt installed before brrito is used as it is. brrito leaves its containers, images and config alone, and only ever writes units named `brrito-*`. brrito does not look for a Podman that came another way, such as a binary in `/usr/local/bin`, and installs the distro's package beside it.

A remove of Podman removes no package and stops no container. It leaves Podman to `apt autoremove` unless it was installed before brrito. Containers of your own run on until then and are gone at their next start once apt has taken Podman, so run `sudo apt-mark manual podman` first if you keep any.

autobrr, qui, qBittorrent, Sonarr, Radarr and Prowlarr also come as a container image, which `--source image` runs under Podman in place of the download. The versions are the same, and an install with no `--source` takes the download.

```sh
sudo brrito install podman
sudo brrito install qbittorrent --source image --set data_root=/mnt/media
sudo brrito install sonarr --source image --set data_root=/mnt/media
```

An app in a container is an instance like any other. It runs under systemd, as `brrito-<name>.service`, with its config in the same directory and in the machine's time zone, and `status`, `logs`, `upgrade`, `doctor`, `repair` and `remove` treat it as they treat a download. Its image is pinned by digest, as a download is by its sha256, and only brrito changes it. Podman stays installed for as long as an app runs in a container.

The app runs as the owner's user and group, and has none of the owner's other groups. A directory the owner reaches only through a group, such as a shared `media` group, is closed to the app in a container and open to the download.

brrito pulls an image and never removes one. `podman image prune -a` removes every image no container uses. That takes the image of a stopped app too, which Podman pulls again when the app next starts.

The container is on the machine's own network, so the app binds the address and the port its inputs name, as it does natively. A web UI on 127.0.0.1 is closed to other machines, and apps reach each other on 127.0.0.1 whichever source each runs from.

The container sees two directories of the machine: the app's config directory, and the data root, which is the owner's home unless `--set data_root=` names another directory. The data root has the same path inside the container as outside, in one mount, so a path one app hands another means the same to both, and a move inside it stays a rename. A disk or a share mounted under it later shows in the container too. A directory outside it, such as a second disk, is not there for the app. Name a data root that holds everything the app works on, and give apps that hand each other paths, as Sonarr and qBittorrent do, the same one.

qBittorrent's default downloads directory is in its config directory. With a data root other than the home, no other app's container sees it, so set qBittorrent's save path to a directory in the data root. The image's qBittorrent is a build of the image's own, and on amd64 it needs a CPU with x86-64-v2, which the download does not.

An instance stays on the source it was installed from. To move one, remove it and install it with the other source: a remove without `--purge` keeps the config directory, and the next install starts on it. qBittorrent keeps its torrents and their paths through the move.

An install that fails puts back everything it changed, short of removing a package it installed, which it marks as installed automatically. One exception: when the hook that runs once an app answers fails on an app that was installed before, the rest of the change stays, since the app may have moved its data on to the new version, and the next install or repair runs the hook again. Every command but `brrito init` runs without a terminal, and `--output=json` prints JSON in place of text.

### brrito.toml

`/etc/brrito/brrito.toml` lists the apps a machine should have, as `brrito install` was asked for them: the recipe, the owner, and any name, source, version, custom build and `--set` values. The version is the limit `brrito upgrade` keeps to, and an upgrade leaves the file as it is. A file from a brrito that had no upgrade names the full version of every app, which holds each of them there until `brrito install <app> --version latest` lifts it. An app with no owner, as nginx or Caddy, has none in the file. It holds no secret. `brrito init`, `brrito install` and `brrito remove` write it, and the first of them writes it from what is installed. A remove that fails partway leaves the app out of the file and says how to finish it, and until then the next apply removes the rest, keeping config and data. When brrito changes the file it writes all of it again, and a comment in it does not survive.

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

`brrito apply` makes the machine match the file. It installs each app the file lists as `brrito install` would, then removes, keeping config and data, each app the file no longer lists. If an app fails, it is put back as it was, the others still run, and the removes wait for an apply where every app succeeds. So a typo in a name never removes an app, and an app that takes the port or the name of one the file drops needs a `brrito remove` of that one first. A hook that fails on an app that was installed before leaves the rest of its change in place, and runs again at the next apply. A second apply with nothing changed changes nothing. `--config` applies another file and keeps it as `/etc/brrito/brrito.toml`, which sets up a new machine in one command:

```sh
sudo brrito apply --config /root/brrito.toml --dry-run
sudo brrito apply --config /root/brrito.toml
```

The environment gives secrets, as `BRRITO_SECRET_<NAME>`, that an app does not have yet. An app keeps the secrets it has, through a remove without `--purge` too.

brrito applies the file as root, so it reads the file only when root owns it and no one else can write it, and refuses a symlink, since it writes the file whole. It checks the file and not `/etc/brrito`, so keep that directory root's too. When brrito writes the file for the first time, from what is installed, an input or variant goes in only where it is not the recipe's default.

### Exit status

A script can tell input it has to fix from a failure on the machine:

| Status | Meaning |
|---|---|
| 0 | Done. |
| 1 | Failed on the machine, or brrito could not finish, such as when another brrito holds the lock. A retry may get past it. |
| 2 | brrito refused the input: a command, flag or argument, `brrito.toml`, or a value the recipe or the machine does not take, such as a version the recipe does not have, a port in use, or an owner who is not there. brrito changes nothing for what it refuses. |

`brrito apply` exits 2 when every app that failed was refused for what the file asks, and 1 when any failed on the machine. The apps that applied stay applied either way. `brrito repair` and `brrito status` read what they need from state, so they exit 1 when the machine changed under an app, such as an owner whose home moved.

## Building

brrito needs the Go version named in `go.mod`.

```sh
make build
./bin/brrito version
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

AGPL-3.0-or-later. See [LICENSE](LICENSE).
