# ruTorrent

ruTorrent is a web UI for [rTorrent](rtorrent.md). It is PHP and JavaScript with no program of its own, so brrito downloads the release, has the proxy serve it and runs the distro's PHP-FPM for it.

```sh
sudo brrito install rtorrent
sudo brrito install nginx
sudo brrito install rutorrent
sudo brrito secret nginx
```

ruTorrent is then at `/rutorrent/` behind the proxy's login. It installs natively only and has no container image.

## It needs an rTorrent of the same owner

ruTorrent drives one rTorrent instance, which the `rtorrent` input names. The default is the instance called `rtorrent`.

```sh
sudo brrito install rtorrent --name rtorrent-racing
sudo brrito install rutorrent --name rutorrent-racing --set rtorrent=rtorrent-racing
```

- The rTorrent has to belong to the same owner. brrito refuses the name of another user's instance, of an app that is not rTorrent, or of nothing.
- `sudo brrito remove rtorrent` is refused while a ruTorrent names that instance. Remove the ruTorrent first, or point it at another rTorrent with `--set rtorrent=<name>`.
- ruTorrent connects to rTorrent's [XML-RPC socket](rtorrent.md#the-xml-rpc-socket) in rTorrent's config directory. PHP-FPM runs as the owner, which is why it can.
- An rTorrent from `--source image` works for everything ruTorrent does itself. Its container has no PHP, so the plugins that need rTorrent to run a PHP script report an error and switch themselves off. See [Plugins](#plugins).

## The login is the proxy's, and it cannot be turned off

ruTorrent has no login of its own. Whoever reaches it can have rTorrent fetch a torrent from any URL and write its files to any directory the owner can write. Treat a login to ruTorrent as a shell on the owner's account.

- The proxy's [basic auth](proxies.md) is the only login in front of it. brrito refuses `--set basic_auth=false` on ruTorrent.
- That login is the same for every app behind the proxy. Anyone who has it can use every user's ruTorrent on the machine. Give it only to people you would give those accounts to.
- Without nginx or Caddy the install still succeeds, and PHP-FPM runs, but nothing serves ruTorrent. Its socket then lets in the owner alone. `sudo brrito install nginx` followed by `sudo brrito apply` adds the route.
- The proxy answers `404` for `conf/`, `share/` and `tests/`, and for every name that starts with a dot. ruTorrent's own `/RPC2` endpoint stays off.
- The browser keeps the proxy's login and sends it with every request to the machine, also one that a page of another site makes. brrito has PHP refuse a request that says it comes from another site, by its `Sec-Fetch-Site`, `Origin` or `Referer` header. The request gets a `403`. A script or an app that sends none of the three is let through, since it has the login itself.
- Use a domain with TLS. Basic auth over plain HTTP sends the password readable by anyone on the path.

## PHP

Each release runs the PHP it ships.

| Release | PHP |
|---|---|
| Debian 12 | 8.2 |
| Debian 13 | 8.4 |
| Ubuntu 22.04 | 8.1 |
| Ubuntu 24.04 | 8.3 |
| Ubuntu 26.04 | 8.5 |

- brrito installs `php<version>-fpm` with the `curl`, `mbstring`, `sqlite3`, `xml` and `zip` extensions, plus `curl` and `ca-certificates`.
- PHP-FPM runs under `brrito-rutorrent.service` as the owner, with one pool that listens on `/run/brrito-rutorrent/php.sock`. Only the owner and the proxy's user can open that socket.
- The package also starts a `php<version>-fpm.service` of its own that runs as `www-data`. Nothing here uses it, so brrito stops and disables it when brrito is what installs the package. If the package was already on the machine, brrito leaves that service as it found it. If you later want it for a site of your own, enable it again and brrito will not touch it.
- Uploads are limited to 64 MB a request.

## Files

| Path | What it is |
|---|---|
| `~/.config/rutorrent/php-fpm.conf` | PHP-FPM's config. brrito rewrites it on every apply |
| `~/.config/rutorrent/php/environment.ini` | PHP settings for this instance. brrito rewrites it too |
| `~/.config/rutorrent/php/guard.php` | The check that refuses requests from other sites. brrito rewrites it too |
| `~/.config/rutorrent/php-fpm.log` | PHP-FPM's log |
| `~/.config/rtorrent/rutorrent/` | ruTorrent's profile, in the config directory of the rTorrent it drives |
| `~/.config/rtorrent/rutorrent/errors.log` | ruTorrent's own log |

The profile holds ruTorrent's settings, the `.torrent` files you uploaded, RSS feeds, and the tracker logins of the `loginmgr` plugin. Its mode is `0700`.

The profile lives with rTorrent because rTorrent runs some of ruTorrent's PHP scripts itself, and those scripts have to find the same settings and the same profile. brrito therefore gives both units the same `RU_*` environment variables.

- Removing ruTorrent keeps the profile, also with `--purge`. A new ruTorrent on the same rTorrent picks it up.
- `sudo brrito remove rtorrent --purge` deletes it with the rest of rTorrent's config directory.
- Two ruTorrent instances that name the same rTorrent share one profile.

### Changing ruTorrent's settings

ruTorrent's code, including `conf/config.php` and `conf/plugins.ini`, is in brrito's store. It is owned by root and shared by every instance of that version, so you cannot edit it, and an upgrade replaces it. Settings you change in the web UI go to the profile and survive upgrades. There is no supported way yet to change `config.php` or to switch a plugin off in `plugins.ini`.

## Plugins

brrito ships ruTorrent with the plugins upstream ships, all enabled. Some need a program that brrito does not install. Such a plugin says so in ruTorrent's log tab when the page loads and stays off until the program is there.

| Plugin | Needs |
|---|---|
| `mediainfo` | `mediainfo` |
| `screenshots` | `ffmpeg` |
| `spectrogram` | `sox` |
| `unpack` | `unzip`, `unrar` |
| `dump` | `dumptorrent` |
| `_cloudflare` | `python` with `cloudscraper` |

Install the package with `apt` and reload the page.

Plugins such as `rss`, `ratio`, `scheduler`, `trafic`, `history`, `autotools` and `unpack` have rTorrent run a PHP script on a schedule or when a torrent finishes. That works with an rTorrent that runs natively, from the download or a build. It does not work with an rTorrent from `--source image`.

## Limits

- ruTorrent can browse every directory the owner can read. brrito does not narrow that.
- An instance with another name is served under `/<name>/`.
- `sudo brrito upgrade rutorrent` moves to the newest pinned release. The profile is not touched.
