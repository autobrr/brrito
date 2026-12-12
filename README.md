# bale

A seedbox app installer for Debian and Ubuntu. bale installs, upgrades, repairs and removes apps such as qBittorrent, Sonarr and autobrr from declarative recipes, natively under systemd or in containers.

bale is a successor to [swizzin](https://github.com/swizzin/swizzin)'s `box`, written in Go.

> [!WARNING]
> bale is in early development. It installs eight apps, autobrr, qBittorrent, Sonarr, Radarr, Prowlarr, qui, nginx and Caddy, and its commands and file layout will still change.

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
sudo bale init                           # set the machine up by answering a few questions
sudo bale install autobrr --owner ze0s   # install, or change an installed app
sudo bale install autobrr --dry-run      # print what would change
sudo bale list                           # installed apps
sudo bale status autobrr                 # one app, and whether it answers
sudo bale logs autobrr                   # its last log lines
sudo bale doctor                         # check every app and change nothing
sudo bale repair autobrr                 # put back what doctor reports
sudo bale remove autobrr                 # remove, keeping config and data
sudo bale remove autobrr --purge         # remove config and data too
sudo bale upgrade                        # move every app to the newest version
sudo bale apply                          # make the machine match bale.toml
sudo bale renew                          # renew the certificates that are due
```

`bale init` is the quickest way to set a machine up. It asks which user the apps run as, which apps to have, which proxy to put them behind, nginx, Caddy or none, with the user of its login, a domain and an email for the certificate, and which libtorrent line qBittorrent is built against. Then it shows the `bale.toml` the answers make and what an apply of it would change, asks, writes the file and applies it as `bale apply` does. It ends with the address of each app and the commands that print the secrets.

```sh
sudo bale init
sudo bale init --dry-run                 # ask, show the file and the plan, and change nothing
sudo bale init --yes                     # apply without the last question
```

Run it again to change the machine: the questions come filled in with what is there, and an app you uncheck is removed, with its config and data left in place. Picking the other proxy removes the one that is there and installs the one you picked, with the login's user, the domain and the email carried over. When there is anything to remove, the last question names it, and enter alone answers no.

`bale init` changes the owner's apps that go by their recipe's name, and the proxy. Every other entry of `bale.toml` stays as it is: another owner's app, a second instance under a name of its own, a build from `--url`. What it does not ask for keeps the value the file has, or the recipe's default, so versions, ports and the other inputs are still `bale install`'s or the file's to set. It does not move apps to another owner.

It needs a terminal, and exits 2 without one: to set a machine up unattended, write `bale.toml` and run `bale apply --config`. `BALE_ACCESSIBLE=1 bale init` asks the same questions as plain lines, one answer a line, which a screen reader can follow.

A second instance of an app takes a name of its own, and bale picks a free port for it.

```sh
sudo bale install autobrr --name autobrr2
```

Some apps come in variants, such as the libtorrent line qBittorrent is built against. `--set` picks one, and `--version` picks the version.

```sh
sudo bale install qbittorrent --name qbittorrent-racing --version 5.3.0 --set libtorrent=1.2
```

Only bale changes the version of an app it downloads. Sonarr's, Radarr's, Prowlarr's and qui's web UIs offer no updates: bale turns their updaters off, and none of them can write to where bale keeps the program.

`--version` takes a version, a line of versions such as `5.3`, or `latest`, and an install with none takes the newest. An app keeps the version it runs through every install, apply and repair, also once a newer bale pins a newer one. `sudo bale upgrade` is what moves apps on: all of them, or the ones it is given by name, each to the newest version its `--version` allows and never to an older one: an upgrade refuses a limit that is below what the app runs, and `bale install --version` is what moves an app down. An app installed with a full version stays on it, one installed with `5.3` follows the 5.3 releases, and one installed with none, or with `latest`, follows the newest. `sudo bale install <app> --version latest` lifts a limit set before. An app from a `--url` is left as it is, and so is nginx, which apt upgrades.

```sh
sudo bale upgrade                              # every app
sudo bale upgrade sonarr                       # one app
sudo bale upgrade --dry-run                    # print what would change
sudo bale install sonarr --version 4           # keep Sonarr on version 4
```

autobrr, qui, Sonarr, Radarr and Prowlarr migrate their database at the first start of a new version. Before bale changes the version of one of them it stops the app and copies its database, and Sonarr's, Radarr's and Prowlarr's `config.xml` with it. When the new version does not come up, bale puts the version before and those files back, and otherwise it drops the copy, so a backup from the app's web UI is still yours to make. Should bale fail to put the files back, it leaves the app stopped and keeps the copy. The next `bale repair` puts them back and starts the new version on them once more, and `bale install <app> --version` with the version before starts that one on them. The copy sits under `/var/lib/bale`, which needs room for it. qBittorrent has nothing copied.

Sonarr installs its version 5 pre-release, and `--version 4` installs version 4 and keeps it there. Don't move a Sonarr instance from 5 back to 4: bale does it and reports it healthy, but Sonarr 4 then fails to save some settings to the database 5 migrated.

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

bale needs one package itself, `ca-certificates`, which it checks a server against when it downloads an app or asks for a certificate. A minimal image comes without it. bale installs it before the first download, as a package of every app it downloads and of an nginx with a domain, so it shows in each of their plans and is handed back like any other. On a machine an earlier bale set up, where apt holds `ca-certificates` for another package's sake, `bale doctor` reports it until the next `sudo bale apply` or `bale repair`, which records it and restarts nothing.

nginx is itself a package from the distro's repos. bale installs it once for the machine, under the unit the package ships, so it has no owner, takes no `--name` or `--version`, and apt upgrades it with the rest of the machine. bale takes nginx as up when its unit runs.

```sh
sudo bale install nginx
```

Once nginx is installed, an app whose recipe has a route is served on port 80 under `/<instance>/`, such as `http://your-host/autobrr/`. Every app bale installs has one. An app installed after nginx gets its route with the install. One that was there before gets it from `sudo bale apply`, which also tells the app its new base URL and restarts it. The app keeps listening on its own port, but its web UI is at the route from then on: an app that is told a base URL writes its links under it.

One login sits in front of every route, as HTTP basic auth. Its user is `bale` unless `--set user=` names another, and `sudo bale secret nginx` prints its password, which bale makes at the install and nginx keeps as a bcrypt hash. An app keeps its own login behind it. `--set basic_auth=false` on an app's install takes the login off that app's route.

The API of Sonarr, Radarr and Prowlarr, and the calendar feed of Sonarr and Radarr, are open without that login, at `/<instance>/api` and `/<instance>/feed`: the app asks for its API key there, which is what an app or a calendar on another machine has. The feeds of Prowlarr's indexers stay behind the login, and an app on the same machine reaches them on Prowlarr's own port.

A qBittorrent that bale installs from now on is set up for nginx. One from before routes has two things to change in its web UI, under Options, Web UI, or it answers 401 to a browser that reached nginx through a tunnel or on a port other than 80, and five failed logins through the route keep everyone from signing in for an hour: turn off "Enable Host header validation", and turn on "Enable reverse proxy support" with `127.0.0.1` as the trusted proxy.

Sonarr, Radarr and Prowlarr redirect a request on their own port to the same path under the base URL. qui does not: once it has a route, its API and its qBittorrent proxy on port 7476 are under `/qui/` too, so an app that calls `http://127.0.0.1:7476/proxy/...` has to call `http://127.0.0.1:7476/qui/proxy/...`, and the other way round once nginx is removed.

Without a domain bale serves the routes over plain HTTP, so the login and everything behind it cross the network unencrypted. Give nginx the name the machine is reached by, and bale gets a certificate for it from [Let's Encrypt](https://letsencrypt.org), serves the routes over HTTPS on port 443, and sends port 80 there:

```sh
sudo bale install nginx --set domain=box.example.com --set email=me@example.com
sudo bale install autobrr --owner me
sudo bale secret nginx
```

Let's Encrypt asks the machine on port 80, under that name, for a file bale puts there, so the name has to lead to this machine and port 80 has to be open to the internet, at the install and at every renewal. Port 443 has to be free: bale's server takes the requests there that no other site names, so a site of your own cannot be the `default_server` on 443. Setting a domain agrees to the [terms of service](https://letsencrypt.org/repository/) of Let's Encrypt. `email` is optional, and is the address the authority may write to about the certificate. With a name that does not lead to the machine the install fails and is undone, and an nginx that was there keeps serving plain HTTP.

A timer, `bale-renew.timer`, runs `bale renew` twice a day, which gets the next certificate once a third of the time of the current one is left, thirty days for one that is good for ninety, and has nginx read it without a restart. `sudo bale renew` does the same by hand, and until then `bale doctor` reports a certificate that is due. A certificate that is gone, or whose key is lost, comes back with `sudo bale repair nginx`. The timer runs the bale that set it up, from where that bale is, so run `sudo bale apply` after moving bale.

`--set https_redirect=false` keeps port 80 serving the routes next to port 443. `--set acme_server=` names another authority that speaks ACME and asks over HTTP, such as the staging one of Let's Encrypt, and a certificate from the authority before is replaced at once. Taking the domain away with `--set domain=` goes back to plain HTTP.

The certificate and its key are in `/var/lib/bale/certificates/<domain>/`, the key readable by root alone, and bale's account with the authority is in `/var/lib/bale/acme/`. They stay through a remove of nginx and through an install that fails after the authority gave them, since an authority gives a name only so many certificates a week, and the next install with that domain serves with the certificate that is there. `--purge` removes them.

> [!WARNING]
> Until the proxy has a domain, reach port 80 through an SSH tunnel or a VPN, or put your own TLS in front.

bale writes its part of nginx's config to `/etc/nginx/conf.d/bale.conf`, `/etc/nginx/bale/` and, with a domain, `/etc/nginx/conf.d/bale-tls.conf`, and turns off the package's default site, since its own server takes the requests on port 80 that no other site names. A site of your own in `sites-enabled` or `conf.d` is served next to it. Every change is tested with `nginx -t` before nginx reloads, and a change nginx refuses is taken back, so a mistake in a file of yours stops bale and never nginx. A remove is the exception: it goes through with a config nginx refuses, and nginx reads the result once the config loads again.

An nginx that an earlier bale installed gets all of this at the next `sudo bale apply`, which turns off the package's default site with the rest. If that site is what you serve on port 80, move it to a site of your own first.

A remove of nginx takes bale's server and login away, turns the default site back on, stops nginx and keeps it off at boot. It leaves the package to `apt autoremove` unless it was installed before bale, and leaves the rest of `/etc/nginx` alone, with `--purge` too. Before any of that it takes the routes away and tells each app that it is back on its own port, which restarts the app. An app that does not come up again keeps its route and stops the remove, so repair or remove that app first. Dropping nginx from `bale.toml` and running `sudo bale apply` does the same.

Caddy is the other proxy bale installs. It serves the same routes behind the same kind of login as nginx and takes the same `--set` values, and it gets and renews its certificate itself.

```sh
sudo bale install caddy --set domain=box.example.com --set email=me@example.com
sudo bale secret caddy
```

A machine has one proxy, since the two take the same ports. bale refuses to install the second and names the one that is there. To switch, name the other proxy in `bale.toml` and run `sudo bale apply`, or pick it in `bale init`. bale then removes the proxy that leaves, installs the other, and gives each app its route there. By hand it is `sudo bale remove nginx`, `sudo bale install caddy` and `sudo bale apply`. The new proxy makes a password of its own. What the old one had stays as after any remove, so a switch back to nginx finds its password and its certificate.

bale plans the new proxy before it removes the old one. A plan the engine refuses, such as a domain in upper case, stops the apply with nothing changed, and `bale apply --dry-run` shows the same error. A proxy that fails later, while it installs, leaves the machine with no proxy until the next `sudo bale apply`. That happens when its unit does not start, for one. bale does not put the old proxy back, since the two take the same ports.

bale downloads Caddy from its project's releases, as it downloads the apps, so `--version` and `sudo bale upgrade` work on it. Caddy has no owner. It runs under `bale-caddy.service` as a system user, `caddy`, that bale makes for it. That user has no shell and no password. The unit gives it one privilege, to listen on ports below 1024, and keeps it and what it starts from getting another. A `caddy` user that is already there is used as it is when its home is `/var/lib/caddy`, and bale refuses one with another home.

A `caddy` group can outlive its user: `--purge` removes the user, and the group stays when someone else was put into it. bale then refuses to install Caddy, since the members of that group could read the hash of the login. `getent group caddy` shows who is in it, and `sudo groupdel caddy` removes it.

With a domain, Caddy asks the authority for the certificate once it runs, so the install is done before https answers, a few seconds later. The authority asks the machine under that name on port 80 or 443. With a name that does not lead to the machine the install still goes through. Caddy keeps asking, `sudo bale logs caddy` shows what the authority said, and https works from when the name does. bale keeps no certificate for a Caddy machine, sets up no timer, and `sudo bale renew` has nothing to do there. `email`, `acme_server` and `https_redirect` mean what they mean for nginx.

Caddy keeps its certificates, their keys and its account with the authority in `/var/lib/caddy`. A remove keeps that directory and the `caddy` user, so the next install serves with the certificate that is there. `--purge` removes the directory, and the user if bale made it.

bale writes `/etc/caddy/Caddyfile` and the files under `/etc/caddy/bale/`, and writes the Caddyfile whole, so a change you make to it is lost at the next apply. Every change is checked with `caddy validate` before Caddy reloads, and a change Caddy refuses is taken back. Caddy's admin API listens on no port. It is a socket, `/run/bale-caddy/admin.sock`, that only root and the `caddy` user can open.

An install that fails puts back everything it changed, short of removing a package it installed, which it marks as installed automatically. One exception: when the hook that runs once an app answers fails on an app that was installed before, the rest of the change stays, since the app may have moved its data on to the new version, and the next install or repair runs the hook again. Every command but `bale init` runs without a terminal, and `--output=json` prints JSON in place of text.

### bale.toml

`/etc/bale/bale.toml` lists the apps a machine should have, as `bale install` was asked for them: the recipe, the owner, and any name, version, custom build and `--set` values. The version is the limit `bale upgrade` keeps to, and an upgrade leaves the file as it is. A file from a bale that had no upgrade names the full version of every app, which holds each of them there until `bale install <app> --version latest` lifts it. An app with no owner, as nginx or Caddy, has none in the file. It holds no secret. `bale init`, `bale install` and `bale remove` write it, and the first of them writes it from what is installed. A remove that fails partway leaves the app out of the file and says how to finish it, and until then the next apply removes the rest, keeping config and data. When bale changes the file it writes all of it again, and a comment in it does not survive.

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
