# Building an artifact (`brrito build`)

`brrito build` compiles an app the way `brrito install --source build` does, and installs nothing. It writes the result to a directory as an archive, a checksum and a manifest.

Use it to:

- test a change to a recipe's build script, sources or patches without installing an instance
- produce the archives that a recipe's `prebuilt` source downloads

```sh
sudo brrito build qbittorrent --out-dir ./out
sudo brrito build qbittorrent --version 5.3.1 --set libtorrent=1.2 --out-dir ./out
sudo brrito build qbittorrent --set builder=host --out-dir ./out
```

It needs root, like every command that builds, and a recipe with a `[source.build]`.

## Flags

| Flag | Meaning | Default |
|---|---|---|
| `--out-dir <directory>` | Where the files go. Required. brrito creates the directory when it is missing. It cannot be inside `/opt/brrito/store` or `/var/lib/brrito` | |
| `--version <version>` | A version the recipe's lock has build sources for. A full version, not a line such as `5.3` | The newest version with a build for the variants |
| `--set <variant>=<value>` | A variant of the recipe, such as `libtorrent=1.2` | The recipe's default for each variant |
| `--set builder=host` | Build on the machine instead of in a container | `container` |
| `--set patches=<directory>` | Apply your own `.patch` files, laid out like an instance's patch directory | No patches of your own |
| `--arch <arch>` | The architecture you expect, `amd64` or `arm64` | The machine's |
| `--output json` | Print JSON lines in place of text, the last one being the result | `text` |

`--set` does not take an input such as a port. Inputs belong to an instance, and a build has none.

### `--arch`

brrito compiles for the machine it runs on and does not cross-compile. `--arch` does not change what is built. It states what you expect, so a script fails early on the wrong machine:

```text
Error: this machine is amd64 and brrito builds for the machine it runs on alone, so it cannot build for 'arm64': run brrito build on a machine of that architecture
```

The names are Go's: `amd64` and `arm64`, not `x86_64` or `aarch64`. To build for arm64, run `brrito build` on an arm64 machine.

## Builders

`brrito build` uses the container builder unless you set `builder=host`. It does not pick the host builder for you, even when the machine has no Podman, because the two produce different programs.

| | Container builder | Host builder |
|---|---|---|
| Needs | Podman 4.4 or later, from `brrito install podman` or from your distro | The build packages from `apt`, which brrito installs |
| Program | Static. Runs on every supported release | Linked to the release's libraries. Runs on that release only |
| File names | `<recipe>-<version>-<variants>-<arch>` | The same, with the release at the end |

- An instance built in a container needs the Podman that brrito installed. `brrito build` takes any Podman on the machine.
- The host builder marks the build packages as automatically installed when it ends, so `apt autoremove` removes them. It leaves `ca-certificates`, and `patch` when you gave patches.
- A recipe whose build lists only the host builder is refused without `--set builder=host`.

See [Building from source](builds.md) for what each builder does during a build.

## Output files

The three files share one name: the recipe, the version, each variant name and value in name order, and the architecture. A host build adds the release.

```text
out/qbittorrent-5.3.1-libtorrent-2.1-amd64.tar.gz
out/qbittorrent-5.3.1-libtorrent-2.1-amd64.tar.gz.sha256
out/qbittorrent-5.3.1-libtorrent-2.1-amd64.manifest.json
```

A host build on Debian 13 is `qbittorrent-5.3.1-libtorrent-2.1-amd64-debian-13.tar.gz`.

Builds of different versions, variants, architectures and builders can share one directory. brrito replaces files of the same name. A build with your own patches has the same name as one without, so give it a directory of its own.

When brrito replaces a set, it deletes the old checksum and manifest before it writes the new archive. If it is interrupted, the directory holds an archive without a checksum or a manifest, never an archive next to another build's checksum. Treat a set as complete only when all three files are there.

The files belong to root and everyone can read them.

### The archive

The `.tar.gz` holds what the build script installed, with no directory around it. The recipe's `bins` are at the paths `[source.build]` lists, such as `bin/qbittorrent-nox`.

A `prebuilt` source reads it with `format = "tar.gz"` and the same `bins`:

```toml
[source.prebuilt]
format = "tar.gz"
bins   = ["bin/qbittorrent-nox"]
```

To try it on a machine, install it as a build of your own. The recipe's `prebuilt` source has to be `tar.gz` with those `bins`:

```sh
sudo brrito install <recipe> --owner <user> --source prebuilt \
  --url "$PWD/out/<name>.tar.gz" --sha256 "$(cut -d' ' -f1 out/<name>.tar.gz.sha256)"
```

Packing is deterministic. Entries are sorted by name, belong to root, carry no timestamp, and keep only whether a file is executable. Running `brrito build` twice for a build that is in brrito's store gives the same bytes and the same checksum.

Compiling is not guaranteed to be deterministic. After a fresh compile of the same inputs, the archive can differ if the compiler's output does.

### The checksum

The `.sha256` file has one line in the format `sha256sum` reads:

```sh
cd out && sha256sum --check *.sha256
```

### The manifest

`<name>.manifest.json` describes the archive and what went into it:

```json
{
  "schema": 1,
  "recipe": "qbittorrent",
  "version": "5.3.1",
  "variants": { "libtorrent": "2.1" },
  "arch": "amd64",
  "file": "qbittorrent-5.3.1-libtorrent-2.1-amd64.tar.gz",
  "sha256": "<sha256 of the archive>",
  "size": 12345678,
  "format": "tar.gz",
  "bins": ["bin/qbittorrent-nox"],
  "build": {
    "id": "5.3.1-2e492b2f896f",
    "hash": "<sha256 over everything that went into the build>",
    "definition": "<sha256 over the recipe's build script and its patches>",
    "identity": "<sha256 the build is published by, the same on amd64 and arm64>",
    "builder": "container",
    "image": "docker.io/library/alpine@sha256:<digest>",
    "sources": [
      { "name": "qbittorrent", "url": "https://…", "sha256": "<sha256>" }
    ],
    "outputs": { "bin/qbittorrent-nox": "<sha256 of the program>" }
  },
  "brrito": { "version": "<version>", "commit": "<commit>" }
}
```

| Field | Meaning |
|---|---|
| `file`, `sha256`, `size` | The archive beside the manifest |
| `format`, `bins` | What a `prebuilt` source for the archive names |
| `build.id` | The build's directory name in brrito's store. Two builds with the same ID had the same inputs |
| `build.definition` | Changes when the recipe's build script or one of its applied patches changes |
| `build.identity` | What a published build is known by. A hash over the version, the sources, the build script, the recipe's applied patches, the bins, the variants, the builder image's digest or the host release, and the build's packages. The architecture is not part of it, so the amd64 and arm64 builds of one version have the same identity. Left out when the build has your own patches, and when it was written out from brrito's store, which may hold a build compiled with other packages |
| `build.image` | The builder image by digest. Container builds only |
| `build.release` | The release the program is linked to, such as `debian-13`. Host builds only |
| `build.patches` | Your own patches from `--set patches`, each with its source, file name and sha256. Left out when there are none |
| `build.skipped` | Recipe patches the build left out because this builder does not fetch their source. Left out when there are none |
| `build.outputs` | The sha256 of each program in `bins` |
| `brrito.commit` | The commit brrito was compiled from. `brrito.modified` is `true` when that checkout had uncommitted changes or untracked files |

The manifest holds no timestamp and no path from the machine.

## JSON output

With `--output json`, the last line `brrito build` prints is the result:

```json
{
  "id": "5.3.1-2e492b2f896f",
  "identity": "<sha256, as in the manifest>",
  "compiled": true,
  "log": "/var/lib/brrito/builds/qbittorrent/5.3.1-2e492b2f896f.log",
  "archive": "/home/ze0s/out/qbittorrent-5.3.1-libtorrent-2.1-amd64.tar.gz",
  "checksum": "/home/ze0s/out/qbittorrent-5.3.1-libtorrent-2.1-amd64.tar.gz.sha256",
  "manifest": "/home/ze0s/out/qbittorrent-5.3.1-libtorrent-2.1-amd64.manifest.json",
  "sha256": "<sha256 of the archive>",
  "size": 12345678
}
```

- `compiled` is `false` when the build was already in brrito's store and was written out from there. `log` and `identity` are then left out.
- The paths are absolute.
- A run that compiles prints two lines before the result, `{"type":"build",…}` when the compile starts and `{"type":"built",…}` when it ends, as `brrito install` does. Read the last line: `brrito build … --output json | tail -n 1`.
- A build that fails prints no result. The error goes to standard error.

## The store

`brrito build` puts the build in brrito's store at `/opt/brrito/store/<recipe>/<build id>`, as an install does, and packs the archive from there.

- If the store already holds the build, brrito does not compile again. It says so and writes the files from the store.
- No instance uses the build, so [`sudo brrito gc`](gc.md) removes it from the store, with its sources, its log and the image it was built in. The files in `--out-dir` are yours, and gc does not touch them. Until a gc runs, a second `brrito build` reuses the stored build.
- brrito packs a stored build as it is on disk. If an installed instance runs that build and its programs no longer match what brrito recorded at install, `brrito build` refuses and names the directory to remove. For a build no instance runs, brrito has no record to compare with. Publish only archives from a run that compiled: one that printed the `build … on the … builder` line, or `"compiled": true` with `--output json`.
- An instance with the same version, variants, builder and patches then installs with `--source build` without compiling.
- The build log is `/var/lib/brrito/builds/<recipe>/<build id>.log`. brrito prints the path before it compiles.

Only one brrito builds or applies at a time. A `brrito build` started during an install fails at once and changes nothing.

## Failures

A compile that fails writes none of the three files and exits `1`, and the error names the log. A flag or value brrito does not accept exits `2` before anything is fetched or compiled. That includes a directory in `--out-dir` that has the name of one of the three files. See [Exit status](exit-status.md).

Ctrl-C stops the build and removes the build container or stops the build unit.
