# Installation

## Supported platforms

brrito runs on Debian 12 and 13, and Ubuntu 22.04, 24.04 and 26.04, on `x86_64` and `arm64`.

## Install script

```sh
curl -fsSL https://github.com/autobrr/brrito/releases/latest/download/install.sh | sudo sh
```

The script downloads the latest release for the machine's architecture, checks the archive against the release's sha256 checksums, and installs `brrito` to `/usr/local/bin`. It prompts for nothing and needs no terminal, so it works from cloud-init or over SSH as-is. On an unsupported distro or architecture, or if the checksum does not match, it stops and installs nothing. Run it again to update to a newer release.

Use `--version` to install a specific release:

```sh
curl -fsSL https://github.com/autobrr/brrito/releases/latest/download/install.sh | sudo sh -s -- --version 0.1.0
```

| Flag | Environment | What it sets |
|---|---|---|
| `--version` | `BRRITO_VERSION` | Release to install, such as `0.1.0`. Latest when unset. |
| `--install-dir` | `BRRITO_INSTALL_DIR` | Where the binary goes. `/usr/local/bin` when unset. |
| `--base-url` | `BRRITO_BASE_URL` | Base URL for releases, for a mirror. `https://github.com/autobrr/brrito/releases` when unset. |

`sudo` drops environment variables by default, so with `sudo sh` either pass flags or place the variable after `sudo`.

## Manual installation

Download the archive for your architecture and `checksums.txt` from the [releases](https://github.com/autobrr/brrito/releases), verify the checksum, and copy `brrito` out of the archive to `/usr/local/bin`:

```sh
sha256sum --check --ignore-missing checksums.txt
```

## System packages

Some apps depend on packages from the distro's repositories, such as libraries. brrito installs missing packages with `apt` and never removes a package directly. Once no app needs a package brrito installed, brrito marks it as automatically installed so `apt autoremove` can remove it when nothing else depends on it. Packages installed manually before brrito stay marked as manually installed.

### `ca-certificates`

brrito needs `ca-certificates` to verify TLS connections when downloading apps or requesting certificates. Minimal images often omit it. brrito installs `ca-certificates` before the first download, as a package of every app it downloads and of nginx with a domain, so it appears in their plans and is handed back to `apt` like any other package.

On a machine set up by an earlier brrito where `apt` holds `ca-certificates` for another package, `brrito doctor` reports it until the next `sudo brrito apply` or `brrito repair`, which records it without restarting anything.
