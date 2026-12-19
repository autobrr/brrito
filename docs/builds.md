# Building from source

brrito can compile an app on your machine instead of downloading it. The reason to do that is a patch of your own. Without one, the download is the same version in seconds.

Four apps have a build so far:

- **qBittorrent.** The download stays its default, and a build is a choice per instance, as below.
- **rTorrent** and **Transmission.** The download is brrito's own container build, published in [autobrr/brrito-builds](https://github.com/autobrr/brrito-builds), and a build is a choice per instance, as below. See [rTorrent](rtorrent.md) and [Transmission](transmission.md).
- **Deluge.** It has no download, so `sudo brrito install deluge` builds it, on the host builder alone, as a bundle with a Python of its own. See [Deluge](deluge.md).

```sh
sudo brrito install qbittorrent --name qbittorrent-racing --source build
```

- The sources are the ones the recipe pins by sha256: qBittorrent, libtorrent and, in a container, Qt. brrito fetches no other source. The compiler and the remaining libraries are packages of the builder, and the compile itself runs with no network.
- The build comes first. Nothing of the instance changes until the program is in brrito's store, so a build that fails leaves a running app as it was.
- A built instance runs natively under systemd, like one from the download, with the same config, ports, `status`, `logs`, `doctor`, `repair` and `remove`.
- An instance stays on the source it was installed from. To move one from the download to a build, remove it without `--purge` and install it again with `--source build`. It keeps its config and its torrents.
- `--url` and `--sha256` do not go with `--source build`.

A build takes a while, and brrito prints where its output goes:

```text
build 5.3.1-2e492b2f896f on the host builder, which can take a while: its output goes to /var/lib/brrito/builds/qbittorrent/5.3.1-2e492b2f896f.log
```

Follow it from another terminal with `tail -f`. Ctrl-C stops the build and leaves the instance alone.

## Builders

A build runs on one of two builders. Pick one with `--set builder=container` or `--set builder=host`. Without it, brrito takes the container builder when Podman is installed and the host builder otherwise, and `--dry-run` shows which. The instance then stays on its builder until you set the other one.

| | Container builder | Host builder |
|---|---|---|
| Runs in | An Alpine container under Podman | A systemd unit on the machine |
| Needs | `sudo brrito install podman` | Build packages from `apt`, about 1.2 GB for qBittorrent |
| Program | Static, with Qt, libtorrent and OpenSSL compiled in | Linked to the release's Qt, OpenSSL and zlib |
| Runs on | Any supported release | The release it was built on |
| qBittorrent, four CPUs | About 20 minutes | About 10 minutes |
| rTorrent, four CPUs | About 5 minutes | About 4 minutes |
| Transmission, four CPUs | About 5 minutes | About 4 minutes |
| Deluge, four CPUs | No container build | About 7 minutes |
| qBittorrent builds on | Debian 13, Ubuntu 24.04 and 26.04 | Debian 13, and Ubuntu 26.04 with libtorrent 2.1 |
| rTorrent builds on | Debian 13, Ubuntu 24.04 and 26.04 | All five releases |
| Transmission builds on | Debian 13, Ubuntu 24.04 and 26.04 | All five releases |
| Deluge builds on | No release | All five releases |

### Container builder

brrito pulls the Alpine image the recipe pins by digest, downloads the compiler and the libraries from Alpine's package repository, and then runs the build in a container with no network.

- Podman has to stay installed while the instance does, since an upgrade builds again. `brrito remove podman` refuses until then.
- Debian 12 and Ubuntu 22.04 have no Podman that brrito can use, so they have no container builder.
- The build runs as a plain `podman run` as root, which needs D-Bus's system bus. `brrito install podman` installs `dbus`, and a build starts the bus when the package is there and the bus is not, as on Debian until the next boot. A Podman that an older brrito installed has no `dbus` until `sudo brrito repair podman`, and until then a build refuses before it downloads anything and says so.
- brrito does not delete the builder image. See [Pruning images](containers.md#pruning-images).

### Host builder

brrito installs the build packages with `apt`, runs the build as a temporary systemd unit under a user of its own with no network, and marks the build packages as automatically installed when the build ends. `apt autoremove` then removes them, and the next build installs them again. The Qt libraries the program needs to run stay installed for as long as the instance does.

- qBittorrent 5.3 needs Qt 6.6 and Boost 1.76. Debian 12, Ubuntu 22.04 and Ubuntu 24.04 ship older ones, so the host builder refuses there and names the reason.
- rTorrent and Transmission build on the host on all five releases.
- Deluge builds on the host on all five releases, with either libtorrent line, Ubuntu 26.04 included. Its bundle brings its own Python and Boost, and uses the release's OpenSSL and C++ runtime.
- Ubuntu 26.04 ships Boost 1.90, which libtorrent 1.2 does not compile against. Use the container builder for qBittorrent with `--set libtorrent=1.2` there.
- The program is linked to the libraries of the release it was built on, and belongs to that release.

**In an LXC or Incus container** systemd often cannot shut the unit off from the network. brrito checks when the unit starts, which is after `apt` installed the build packages and before anything compiles, and refuses to build rather than build with a network:

```text
systemd on this machine does not shut the host builder in, as in a container that leaves parts of a unit's sandbox out, and brrito never builds with the network
```

Use the container builder there. `apt autoremove` removes the build packages the try installed.

## Patches

Put your patches in `/etc/brrito/patches/<instance>/` before you install. brrito applies every `.patch` file there, in name order, and then builds.

```sh
sudo mkdir -p /etc/brrito/patches/qbittorrent-racing
sudo cp my-change.patch /etc/brrito/patches/qbittorrent-racing/
sudo brrito install qbittorrent --name qbittorrent-racing --source build
```

- A patch is a unified diff with paths one level down, as `diff -u a/src/app/main.cpp b/src/app/main.cpp` and `git diff` write them. brrito applies it with `patch -p1`.
- A file straight in the directory is for the app's own source. A patch for another source goes in a subdirectory named after it: `/etc/brrito/patches/qbittorrent-racing/libtorrent/` for libtorrent. qBittorrent's sources are `qbittorrent` and `libtorrent`, and in the container builder also `qtbase` and `qttools`.
- brrito refuses a file in the directory that does not end in `.patch`, and passes over names that start with a dot.
- The directory is per instance, so a patched build and a plain one run side by side. To share one set between instances, name it: `--set patches=/root/racing-patches`. That directory has to exist.
- `brrito status` lists the patches an instance was built with.

A change to the patches is a change to the instance. Edit, add or remove a patch, then run `sudo brrito install <app> --name <name>` or `sudo brrito apply`, and brrito builds again. Until then `brrito doctor` reports that the instance differs from its patches.

Two instances with the same version, builder and patches share one build.

### When a patch no longer applies

brrito applies patches before it installs a compiler or compiles anything, so a patch that fails costs a minute at most:

```text
Error: could not apply instance: ze0s/qbittorrent-racing: could not build qbittorrent 5.3.1, the log is /var/lib/brrito/builds/qbittorrent/5.3.1-1ac778b5f830.log: patch version.patch does not apply to source qbittorrent: Hunk #1 FAILED at 133. 1 out of 1 hunk FAILED
```

The instance keeps running the version it ran. A hunk may move to other lines, but brrito does not apply one whose surrounding lines changed.

## Upgrades

`sudo brrito upgrade` builds the newer version with the instance's patches and switches to it once the build is done. See [Upgrades and versions](upgrades.md) for version limits.

If a patch does not apply to the newer version, the upgrade of that instance fails as above, the app runs on, and the other apps still upgrade. Fix the patch against the new source and run `sudo brrito upgrade <name>` again.

## Memory and disk space

A build runs one compiler per CPU, and the larger files of libtorrent and qBittorrent take over a gigabyte each to compile. A machine with many CPUs and little memory can run out during a build.

- The store keeps every build, also the ones an instance moved away from, in `/opt/brrito/store`. A qBittorrent build is 20 to 40 MB, and a Deluge bundle about 200 MB.
- Source tarballs stay in `/var/lib/brrito/cache/sources`, about 80 MB for a container build of qBittorrent, so the next build fetches nothing.
- The log of each build is in `/var/lib/brrito/builds/<app>/`.
- A build needs a few GB of free space in `/var/lib/brrito/cache` while it runs, and frees it when it ends.

`sudo brrito gc` removes the builds no instance runs, their logs and the source tarballs. The next build then downloads its sources again. See [Freeing disk space](gc.md).

## `brrito.toml`

A built instance is `source = "build"`, with the builder and a patch directory of your own under `set` when you named them:

```toml
[[instance]]
recipe = "qbittorrent"
owner  = "ze0s"
name   = "qbittorrent-racing"
source = "build"

[instance.set]
builder = "host"
patches = "/root/racing-patches"
```

The patch files themselves are not in `brrito.toml`. Copy the patch directory along with it to set up another machine.

## Removal

`brrito remove --purge` leaves `/etc/brrito/patches/<instance>/`. The patches are your files. An instance installed later under the same name builds with them, which `--dry-run` shows as a patch count.
