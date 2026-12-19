# Contributing to brrito

brrito is a seedbox app installer for Debian and Ubuntu. This guide covers how to build, test and submit changes. [AGENTS.md](AGENTS.md) holds the code style, and it applies to people as much as to agents.

## Before you start

Open an issue first for anything beyond a small fix, so the approach is agreed before you spend time on it.

## Development setup

You need the Go version named in `go.mod`, and `make`. brrito is pure Go and builds with `CGO_ENABLED=0`.

| Command | What it does |
|---|---|
| `make build` | Build the binary to `bin/brrito` |
| `make test` | Run the tests with the race detector |
| `make lint` | Run golangci-lint. `make lint-fix` applies its fixes |
| `make fmt` | Format with gofmt and gci |
| `make precommit` | fmt, lint and test. Run it before you push |
| `make snapshot` | Build a release for both archs with goreleaser, into `dist/`, without publishing |
| `make install-test` | Build that snapshot and have `install.sh` install from it |
| `make e2e` | Run the e2e suite in Incus instances |

`make tools` installs the golangci-lint version CI pins. A different local version can disagree with CI.

[pre-commit](https://pre-commit.com) hooks are optional. `pre-commit install` sets them up.

## End-to-end tests

The e2e suite in `test/e2e` runs brrito on real machines. Each test launches a throwaway [Incus](https://linuxcontainers.org/incus/) instance, pushes the binary into it and runs it there. You need Incus [installed and initialized](https://linuxcontainers.org/incus/docs/main/installing/), and your user in the `incus-admin` group.

| Command | What it does |
|---|---|
| `make e2e` | Run the suite on Debian 13 and Ubuntu 24.04 system containers |
| `make e2e E2E_IMAGES=images:debian/12` | Run it on another image |
| `make e2e E2E_VM=1` | Run it in virtual machines, which needs QEMU on the host |
| `make e2e E2E_RUNTIME=container` | Run only the tests that run apps in containers. `native` runs the ones that do not, and `build` the ones that compile an app |
| `make e2e E2E_RUNTIME=build E2E_VM=1 E2E_IMAGES=images:debian/13` | Compile the apps that have a build on the host builder, which takes a virtual machine |
| `make e2e E2E_RUNTIME=build E2E_BUILDER=container E2E_IMAGES=images:debian/13` | Compile them on the container builder, in a system container |
| `make e2e-clean` | Delete instances an interrupted run left behind |

An app that has an image is tested from its release and from its image, as the subtests `prebuilt` and `image` of one test. The second runs Podman in the instance, which a system container may only with `security.nesting`. The suite sets it. Debian 12 and Ubuntu 22.04 have no Podman that brrito can use, so the `image` subtests skip there.

`TestQbittorrentBuild` compiles qBittorrent twice, with a patch, and takes about 20 minutes on the host builder on four CPUs and about 50 on the container builder. The host builder runs its script in a systemd unit with no network, and systemd in a system container leaves part of that sandbox out on most releases, where brrito refuses to build. So the host builder is tested in a virtual machine, on Debian 13 and Ubuntu 26.04, the releases whose Qt is new enough. In a system container the test checks the refusal and stops. CI runs the host builder on every pull request and the container builder once a week.

`TestRtorrentBuild` compiles rTorrent twice on the host builder, which works on all five releases, and once more in a container where the release has Podman. That takes 10 to 20 minutes. CI runs it in a virtual machine of each release, and a build job fails unless every test its release can compile did.

A test that installs an app downloads its release or pulls its image, so instances need a way out to the internet. On a host that also runs Docker they have none until Docker's firewall rules let them through, which the Incus docs [describe](https://linuxcontainers.org/incus/docs/main/howto/network_bridge_firewalld/#prevent-connectivity-issues-with-incus-and-docker).

Set `BRRITO_E2E_KEEP=1` to keep the instance of a failed test. Its name is in the test log, and `incus exec <name> -- bash` opens a shell in it.

## Submitting a change

1. Branch off `main`. Name the branch `<type>/<short-description>`, such as `feat/engine-planner`.
2. Use [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/#summary) for commits and for the PR title, such as `feat(engine): ...` or `fix(recipe): ...`. PRs are squash-merged, so the PR title becomes the commit.
3. Run `make precommit`.
4. Open a PR against `main` and fill in the template. A change lands with its tests, beside the code as `*_test.go`.

## Releases

A tag `v<version>` on `main` publishes a release. The `release` workflow runs goreleaser, which uploads the archives for linux amd64 and arm64, `checksums.txt` and `install.sh`. A tag with a pre-release part, such as `v0.1.0-rc.1`, publishes a pre-release, which `install.sh` installs only when `--version` names it.

`install.sh` goes out with each release, and the one of the latest release is what the README points at. A change to the script reaches users with the next release. Its tests are in `test/install`, and `make install-test` runs it against a snapshot.

## AI usage

AI-assisted contributions are welcome. Say so in the PR template's AI disclosure section, with the model or tool and roughly how much of the change it wrote. Commit messages and PR descriptions carry no AI attribution lines, such as `Co-Authored-By` trailers.

## Secrets

Passwords, API keys, passkeys and tokens stay out of the repo and out of logs. CI scans every commit with gitleaks.
