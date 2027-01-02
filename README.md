# brrito nightly status

The nightly [run 53276328709](https://github.com/autobrr/brrito/actions/runs/53276328709) of 2027-01-02 on `3f539b7`: 112 cells passed, 0 failed (0 upstream, 0 brrito), 0 not run, and 20 where the recipe does not install.

Each cell is a recipe from one source on one release and architecture, taken through `TestRecipe`'s life cycle on a machine of its own: installed from its previous pin, upgraded, routed behind nginx, restarted, repaired, applied again and removed. `status.json` has the same cells, and `runs/` the last 30 runs. This branch shares no history with `main`, and the nightly workflow commits to it each night.

| Recipe | Level | debian-12 | debian-13 | ubuntu-22.04 | ubuntu-24.04 | ubuntu-26.04 | debian-13 arm64 |
|---|---|---|---|---|---|---|---|
| autobrr | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| caddy | Tested | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt |
| deluge | Tested | ➖ image | ✅ image | ➖ image | ✅ image | ✅ image | ✅ image |
| jellyfin | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| netronome | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| prowlarr | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| qbittorrent | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| qui | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| radarr | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| rtorrent | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| rutorrent | Tested | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt |
| sonarr | Tested | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>➖ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image | ✅ prebuilt<br>✅ image |
| transmission | Tested | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt | ✅ prebuilt |

✅ passed · ❌ failed, and whose failure it was · ➖ the recipe does not install there · ⬜ not run, as when a job died

A failure is upstream's when a step that downloads, pulls or runs apt failed with an error of the network, a 4xx or 5xx, or a hash that differs. Any other is brrito's.

Levels come from the last seven runs: **Tested**, every cell the recipe supports passed in each. **Unstable**, some cell failed or was not run, and the default source passed in the two newest. **Failing**, the default source failed on some release in one of the two newest. **New**, fewer than seven runs have seen the recipe. A failure upstream caused counts, since the recipe fails for its users either way.

## Not in the table

- nginx: TestRecipe runs the prebuilt and image sources, and nginx has neither. Its own e2e tests run in the nightly.
- podman: TestRecipe runs the prebuilt and image sources, and podman has neither. Its own e2e tests run in the nightly.

## Runs

| Date | Run | Commit | Passed | Failed | Not run |
|---|---|---|---|---|---|
| 2027-01-02 | [run 53276328709](https://github.com/autobrr/brrito/actions/runs/53276328709) | `3f539b7` | 112 | 0 | 0 |
| 2027-01-01 | [run 53121243648](https://github.com/autobrr/brrito/actions/runs/53121243648) | `32be28f` | 112 | 0 | 0 |
| 2026-12-31 | [run 52939376910](https://github.com/autobrr/brrito/actions/runs/52939376910) | `32be28f` | 112 | 0 | 0 |
| 2026-12-30 | [run 52719880852](https://github.com/autobrr/brrito/actions/runs/52719880852) | `32be28f` | 112 | 0 | 0 |
| 2026-12-29 | [run 52492256177](https://github.com/autobrr/brrito/actions/runs/52492256177) | `32be28f` | 112 | 0 | 0 |
| 2026-12-28 | [run 52269446357](https://github.com/autobrr/brrito/actions/runs/52269446357) | `32be28f` | 112 | 0 | 0 |
| 2026-12-27 | [run 52083732708](https://github.com/autobrr/brrito/actions/runs/52083732708) | `32be28f` | 112 | 0 | 0 |
| 2026-12-26 | [run 51922929236](https://github.com/autobrr/brrito/actions/runs/51922929236) | `32be28f` | 112 | 0 | 0 |
| 2026-12-25 | [run 51759315356](https://github.com/autobrr/brrito/actions/runs/51759315356) | `32be28f` | 112 | 0 | 0 |
| 2026-12-24 | [run 51549429579](https://github.com/autobrr/brrito/actions/runs/51549429579) | `32be28f` | 112 | 0 | 0 |
| 2026-12-23 | [run 51290202046](https://github.com/autobrr/brrito/actions/runs/51290202046) | `32be28f` | 112 | 0 | 0 |
| 2026-12-22 | [run 51015395164](https://github.com/autobrr/brrito/actions/runs/51015395164) | `32be28f` | 112 | 0 | 0 |
| 2026-12-21 | [run 50764153510](https://github.com/autobrr/brrito/actions/runs/50764153510) | `32be28f` | 112 | 0 | 0 |
| 2026-12-20 | [run 50600164865](https://github.com/autobrr/brrito/actions/runs/50600164865) | `32be28f` | 112 | 0 | 0 |
