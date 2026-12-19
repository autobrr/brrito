# Containers and Podman

## Podman runtime

Podman is installed from the distro's repositories once per machine, with no `--owner`, `--name` or `--version`, and `apt` upgrades it with the rest of the system. Any app installed with `--source image` requires it.

```sh
sudo brrito install podman
```

What brrito installs and checks:

- Installs Podman together with `netavark` (its network backend) and the firewall tool `netavark` needs on that release so containers on Podman's own network can start.
- Installs `dbus`, whose system bus a plain `podman run` as root needs and which minimal images leave out. Containers brrito runs as apps do without it, but the [container builder](builds.md) does not, and refuses to start on a machine without it.
- Podman has no service for brrito to monitor, so `brrito status podman` names no unit and `brrito list` shows no state. `brrito doctor` checks that its packages are installed.
- **Debian 12 and Ubuntu 22.04**: ship a Podman version older than Quadlet (which runs containers under systemd). brrito refuses to install Podman on these releases; native download installs work on all supported releases.

### Existing Podman installs and removal

- A Podman installed via `apt` before brrito is used as-is. brrito leaves existing containers, images and config untouched and only writes units named `brrito-*`.
- brrito does not look for a Podman installed outside `apt` (such as a binary in `/usr/local/bin`) and installs the distro package alongside it.
- Removing Podman removes no packages and stops no containers. It marks Podman for `apt autoremove` unless it was installed before brrito. Your own containers continue running until `apt` removes Podman, at which point they will not start again; run `sudo apt-mark manual podman` first if you want to keep Podman for your own containers.
- Podman cannot be removed while any app is running in a container.

## Running apps in containers (`--source image`)

autobrr, qui, qBittorrent, rTorrent, Deluge, Sonarr, Radarr and Prowlarr are also available as container images. Pass `--source image` to run an app under Podman instead of the native download. Available versions are the same; omitting `--source` uses the native download. rTorrent's and Deluge's images exist for the newest version only, and omitting `--source` builds [Deluge](deluge.md).

```sh
sudo brrito install podman
sudo brrito install qbittorrent --source image --set data_root=/mnt/media
sudo brrito install sonarr --source image --set data_root=/mnt/media
```

Container instances behave like native instances:

- Run under systemd as `brrito-<name>.service` with the same config directory and the machine's time zone.
- Managed with the same `status`, `logs`, `upgrade`, `doctor`, `repair` and `remove` commands.
- Images are pinned by digest (as downloads are pinned by sha256) and updated only by brrito.

### User and group permissions

A containerized app runs as the owner's primary user and group only, without any of the owner's supplementary groups. A directory the owner can access only through a supplementary group (such as a shared `media` group) is inaccessible to the containerized app, even though a native download install can access it.

### Networking

Containers run on the host's network, so each app binds the address and port configured in its inputs just as a native install does. A web UI bound to `127.0.0.1` is not exposed to other machines, and apps reach each other on `127.0.0.1` regardless of whether each runs natively or in a container.

### Mounts and `data_root`

Each container mounts two host directories:

1. The app's config directory.
2. The data root: defaults to the owner's home directory, or the directory set with `--set data_root=<path>`.

The data root is mounted at the same path inside the container as on the host in a single mount, so paths passed between apps match and moves within it stay renames. Disks or shares mounted under the data root later also appear inside the container. Directories outside the data root (such as a separate disk) are not visible to the container. Choose a `data_root` that contains all media/downloads the app works on, and give cooperating apps (such as Sonarr and qBittorrent) the same `data_root`.

### qBittorrent container caveats

- qBittorrent's default downloads directory is inside its config directory. When using a `data_root` other than the owner's home directory, other containerized apps cannot see that path; set qBittorrent's save path to a directory inside `data_root`.
- The qBittorrent container image ships its own build. On `amd64`, it requires a CPU supporting `x86-64-v2`, whereas the native download does not.

### rTorrent container caveats

- The container shares the config directory with the host, so the XML-RPC socket is at the same path as for a native instance and the same users can reach it. See [rTorrent](rtorrent.md).
- rTorrent in a container runs without its session lock, because a lock left by a kill or a power cut would keep the container from starting again. Do not start a second rTorrent on the same session directory by hand.
- The downloads directory is inside the config directory, as qBittorrent's is, and the same caveat about `data_root` applies.

### Deluge container caveats

- The image is swizzin's build of the same Deluge version on Alpine, one image per libtorrent line. `--set libtorrent=1.2` picks the other image.
- The container runs the daemon and the web UI together, started by the same script as a native instance. See [Deluge](deluge.md).
- The downloads directory is inside the config directory, as qBittorrent's is, and the same caveat about `data_root` applies.

### Pruning images

`sudo brrito gc` removes the images brrito pulled that no instance uses. It leaves your own images, and images an older brrito pulled before it kept a list. See [Freeing disk space](gc.md#images-pulled-before-this-command-existed).

`podman image prune -a` deletes every image not used by any container. This also deletes images of stopped apps; Podman pulls them again when those apps next start.

### Switching between native and container

An instance stays on the source it was installed with. To switch sources, remove the instance without `--purge` (keeping its config directory) and install it again with the other `--source`. qBittorrent keeps its torrents and their paths across the switch.
