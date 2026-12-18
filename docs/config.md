# Configuration (`brrito.toml`)

`/etc/brrito/brrito.toml` records the apps a machine should have, matching what was requested via `brrito install`: recipe, owner, and any custom name, source, version constraint, custom build (`--url`), and `--set` values.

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

## File behavior

- Apps with no owner (such as nginx, Caddy or Podman) omit `owner`.
- The file holds no secrets.
- An instance compiled on the machine has `source = "build"`. Its patches are files in `/etc/brrito/patches/<instance>/` and are not part of `brrito.toml`. See [Building from source](builds.md#brritotoml).
- `version` is the constraint `brrito upgrade` respects; `brrito upgrade` does not modify `brrito.toml`. Files written by an earlier brrito that had no `upgrade` command pin the full version of every app until `brrito install <app> --version latest` lifts it.
- `brrito init`, `brrito install` and `brrito remove` write `/etc/brrito/brrito.toml`. The first time brrito writes the file from already-installed apps, it only includes inputs and variants that differ from the recipe's defaults.
- When brrito updates `brrito.toml`, it rewrites the entire file; comments in the file are not preserved.
- A `brrito remove` that fails partway still removes the app from `brrito.toml` and prints how to finish removal. Until then, the next `brrito apply` removes what remains, keeping config and data.

## Applying configuration (`brrito apply`)

`brrito apply` brings the machine in line with `/etc/brrito/brrito.toml`:

1. Installs or updates every app listed in the file, as `brrito install` does.
2. Removes any installed app no longer listed in the file, keeping config and data.

Failure and idempotency rules:

- If an app fails to install or update, brrito rolls back that app and continues with the remaining apps.
- Removals only run when every listed app succeeds, so a typo in `brrito.toml` never removes an app.
- Replacing a dropped app with a new app that reuses the same port or name requires running `brrito remove` on the old app first.
- If a post-start hook fails on an already-installed app, the rest of the change stays in place and the hook runs again on the next `brrito apply`.
- Running `brrito apply` again with nothing changed makes no changes.

### Unattended setup (`--config`)

Pass `--config <path>` to apply another file and save it as `/etc/brrito/brrito.toml`, setting up a new machine in one command:

```sh
sudo brrito apply --config /root/brrito.toml --dry-run
sudo brrito apply --config /root/brrito.toml
```

If the file drops an app that another app requires, such as Podman under an app running in a container, brrito refuses the file before writing it and applies none of it. `/etc/brrito/brrito.toml` stays as it was.

Supply initial secrets for apps that do not have them yet through `BRRITO_SECRET_<NAME>` environment variables (see [Secrets](secrets.md)). Existing secrets are preserved, including across removes without `--purge`.

## Permissions and symlinks

Because brrito applies `brrito.toml` as root, it refuses to read the file if:

- It is not owned by root.
- Anyone other than root can write to it.
- It is a symlink (brrito rewrites the file whole).

brrito checks the file itself and not the `/etc/brrito` directory, so keep `/etc/brrito` owned by root as well.
