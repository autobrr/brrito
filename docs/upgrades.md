# Upgrades and versions

## Managed updates

Only brrito changes the version of an app it downloads. The built-in updaters in Sonarr, Radarr, Prowlarr and qui, and netronome's update check, are disabled, and none of them have write permission to the directory where brrito stores their binaries.

## Version constraints (`--version`)

`--version` accepts:

- A full version (e.g. `5.3.0`): pins the app to that exact version.
- A version line (e.g. `5.3`, `4`): follows releases within that line.
- `latest`: follows the newest release.

An install without `--version` selects the newest release and follows it.

An app keeps its running version across `brrito install`, `brrito apply` and `brrito repair`, even after a newer brrito release pins a newer version.

## Upgrading apps (`brrito upgrade`)

`sudo brrito upgrade` moves apps forward: all installed apps, or only the ones named on the command line.

```sh
sudo brrito upgrade                              # every app
sudo brrito upgrade sonarr                       # one app
sudo brrito upgrade --dry-run                    # print what would change
sudo brrito install sonarr --version 4           # keep Sonarr on version 4
```

Behavior:

- Each app upgrades to the newest version allowed by its `--version` constraint.
- `brrito upgrade` never downgrades. It refuses a version limit lower than what the app currently runs; use `brrito install <app> --version <ver>` to downgrade.
- Use `sudo brrito install <app> --version latest` to lift a version limit set previously.
- Instances installed from `--url` (see [Usage and commands](usage.md#custom-builds---url)) are left alone.
- nginx is left alone because `apt` upgrades it with the rest of the system.
- An instance built with `--source build` is compiled again at the newer version, with its patches. If a patch no longer applies, that instance stays on the version it runs. See [Building from source](builds.md#upgrades).

## Database backups and rollback

autobrr, qui, netronome, Sonarr, Radarr, Prowlarr and Jellyfin migrate their database the first time a new version starts.

Before changing the version of one of these apps, brrito stops the app and copies its database (plus `config.xml` for Sonarr, Radarr and Prowlarr, and `system.xml`, `network.xml` and `encoding.xml` for Jellyfin) to `/var/lib/brrito`. Make sure `/var/lib/brrito` has enough free space for the copy. Transmission has its `settings.json` copied the same way. qBittorrent has nothing copied.

- If the new version fails to start, brrito restores the previous version and the copied files.
- If the new version starts, brrito deletes the copy. Backups from the app's own web UI are still your responsibility.
- If restoring the files fails, brrito leaves the app stopped and keeps the copy. Running `brrito repair` puts the files back and retries starting the new version; running `brrito install <app> --version <previous>` restores them and starts the previous version.

## Sonarr v4 and v5

Sonarr installs its version 5 pre-release by default. Pass `--version 4` to install version 4 and stay on it.

Do not downgrade a Sonarr instance from version 5 back to version 4. brrito completes the downgrade and reports the app healthy, but Sonarr 4 then fails to save some settings to the database that version 5 migrated.
