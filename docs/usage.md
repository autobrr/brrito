# Usage and commands

brrito runs as root. An app runs as the user named with `--owner`, which defaults to the user who ran `sudo`.

## Commands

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
sudo brrito secret qbittorrent             # print generated secrets for an app
sudo brrito gc                             # remove what no installed app uses
brrito recipe list                         # the apps this brrito can install, as any user
brrito recipe lint ./recipes/sonarr        # check a recipe directory, for recipe authors
brrito recipe schema lock                  # the JSON Schema of versions.lock, for editors and tools
brrito recipe bump ./recipes/sonarr        # pin the newest upstream release in its lock
brrito recipe test ./recipes/sonarr        # take a recipe through its life on a throwaway Incus machine
```

## Interactive setup (`brrito init`)

`brrito init` is the quickest way to set up a machine. It asks:

- Which user the apps run as
- Which apps to install
- Which proxy to put them behind (nginx, Caddy or none), along with the login username, domain and email for the certificate
- Which libtorrent line qBittorrent or Deluge is built against

It then shows the `brrito.toml` produced by your answers and what applying it would change, asks for confirmation, writes the file and applies it the same way `brrito apply` does. At the end it prints each app's address and the commands to print secrets.

```sh
sudo brrito init
sudo brrito init --dry-run                 # ask, show the file and the plan, and change nothing
sudo brrito init --yes                     # apply without the last question
```

### Re-running `brrito init`

Run `brrito init` again to change the machine. Questions are pre-filled with the current state:

- Unchecking an app removes it, keeping its config and data.
- Picking the other proxy removes the current one and installs the new one, carrying over the login username, domain and email.
- When anything will be removed, the final prompt names what will be removed and pressing Enter answers no.

`brrito init` only modifies the owner's apps that use their recipe's default name, plus the proxy. All other entries in `brrito.toml` stay untouched: another owner's apps, second instances under custom names, and custom `--url` builds. Settings it does not ask about keep their existing value in `brrito.toml` or the recipe's default, so versions, ports and other inputs remain managed by `brrito install` or `brrito.toml`. It does not move apps to another owner.

### Terminal and accessibility

`brrito init` requires a terminal and exits `2` without one. For unattended setup, write `brrito.toml` and run `brrito apply --config` (see [Configuration](config.md)).

`BRRITO_ACCESSIBLE=1 brrito init` prompts as plain lines, one answer per line, for screen readers.

## Multiple instances

Install a second instance of an app by giving it a distinct `--name`. brrito picks a free port for it.

```sh
sudo brrito install autobrr --name autobrr2
```

## Variants and versions

Some apps have variants, such as the libtorrent line qBittorrent and Deluge are built against. Use `--set` to select a variant and `--version` to select a version.

```sh
sudo brrito install qbittorrent --name qbittorrent-racing --version 5.3.0 --set libtorrent=1.2
```

See [Upgrades and versions](upgrades.md) for how `--version` pins and updates work.

## Custom builds (`--url`)

`--url` installs your own build instead of the one pinned by the recipe, from an HTTPS URL or an absolute path on the machine. It requires `--sha256`, and `--version` names the build.

```sh
sudo brrito install qbittorrent --name qbittorrent-racing --url /root/qbittorrent-nox --sha256 <sha256> --version 5.3.1-own
```

The instance stays on that build until `--url` points to another build or `--version` selects a recipe-pinned version. `brrito upgrade` leaves `--url` instances alone.

Some apps come with a second download of the recipe's, such as [Jellyfin](jellyfin.md)'s FFmpeg. Your build of the app comes with the one the newest pinned version has, and keeps it while the instance stays on your build.

To have brrito compile the app with your patches instead, see [Building from source](builds.md).

## Failure handling and rollback

If an install fails, brrito reverts everything it changed, except that any `apt` package it installed is left on the system and marked as automatically installed.

One exception: if the post-start hook (which runs after an app starts answering) fails on an app that was already installed, the rest of the change stays in place because the app may have already migrated its data to the new version. The next `brrito install` or `brrito repair` runs the hook again.

## Scripting and JSON output

Every command except `brrito init` runs without a terminal. Pass `--output=json` to print JSON instead of text. See [Exit status](exit-status.md) for exit codes.
