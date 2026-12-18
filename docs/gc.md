# Freeing disk space (`brrito gc`)

brrito keeps what it downloads and builds. An upgrade leaves the previous version in the store, `brrito remove` leaves the app's files or image, and a build leaves its sources and its log. `sudo brrito gc` removes what no installed app uses.

```sh
sudo brrito gc --dry-run        # print what would be removed
sudo brrito gc                  # remove it
sudo brrito gc --output=json    # the same report as JSON
```

brrito never runs gc by itself. When gc would free more than 1 GB, `brrito status` says so on its last line.

## What gc removes

- App versions in `/opt/brrito/store` that no instance runs.
- Downloads and source tarballs in `/var/lib/brrito/cache`.
- Build directories in `/var/lib/brrito/cache/build`, and build logs in `/var/lib/brrito/builds` of builds no instance runs.
- Container images that brrito pulled and no instance uses, including the images builds ran in.

gc removes no `apt` package. Run `sudo apt autoremove` for those.

After a gc, a downgrade or a reinstall of a removed app downloads or builds the version again.

## What gc keeps

- Everything an installed instance uses, including a stopped one.
- What an instance would go back to after an install or upgrade that was cut off, by a power loss for example. gc prints these as `kept` and names the instance. Run `sudo brrito repair <app>` to finish the change, then run gc again.
- The log of the build each instance runs.

gc reads the state of every instance before it removes anything. If one does not read, gc stops and removes nothing.

## What gc leaves alone

gc lists what it did not remove as `left`, with the reason:

- Files and directories in the store or the cache that brrito did not make.
- An image that a container outside brrito uses, running or stopped. gc never runs `podman image rm` with `--force`.
- An image that has a tag. brrito pulls images by digest, which gives them no tag, so a tagged image is one you pulled or tagged yourself. Delete it with `podman rmi` when you no longer need it.

## Images pulled before this command existed

gc removes only images on brrito's own list, `/var/lib/brrito/images.json`. brrito adds an image to the list when it pulls it. The first run after an upgrade to a brrito with gc adds the images that instances use at that moment.

Images that an older brrito pulled and no instance uses any more are not on the list, so gc never removes them. Delete those with Podman:

```sh
sudo podman image prune -a
```

This deletes every image no container uses, including your own and the images of stopped apps. Podman pulls the image of a stopped app again when the app next starts.

## Running gc while something else runs

gc takes the same lock as `install`, `upgrade`, `apply`, `remove` and `build`. If one of them is running, gc exits with an error and removes nothing. Run it again afterwards.

## Sizes

Sizes use decimal units, so 1 GB is 1,000,000,000 bytes. An image's size is the figure Podman reports. Images that share layers free less than the sum of their sizes.
