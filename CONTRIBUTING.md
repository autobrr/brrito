# Contributing to bale

bale is a seedbox app installer for Debian and Ubuntu. This guide covers how to build, test and submit changes. [AGENTS.md](AGENTS.md) holds the code style, and it applies to people as much as to agents.

## Before you start

Open an issue first for anything beyond a small fix, so the approach is agreed before you spend time on it.

## Development setup

You need the Go version named in `go.mod`, and `make`. bale is pure Go and builds with `CGO_ENABLED=0`.

| Command | What it does |
|---|---|
| `make build` | Build the binary to `bin/bale` |
| `make test` | Run the tests with the race detector |
| `make lint` | Run golangci-lint. `make lint-fix` applies its fixes |
| `make fmt` | Format with gofmt and gci |
| `make precommit` | fmt, lint and test. Run it before you push |
| `make snapshot` | Build the release binaries for both archs with goreleaser |

`make tools` installs the golangci-lint version CI pins. A different local version can disagree with CI.

[pre-commit](https://pre-commit.com) hooks are optional. `pre-commit install` sets them up.

## Submitting a change

1. Branch off `main`. Name the branch `<type>/<short-description>`, such as `feat/engine-planner`.
2. Use [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/#summary) for commits and for the PR title, such as `feat(engine): ...` or `fix(recipe): ...`. PRs are squash-merged, so the PR title becomes the commit.
3. Run `make precommit`.
4. Open a PR against `main` and fill in the template. A change lands with its tests, beside the code as `*_test.go`.

## AI usage

AI-assisted contributions are welcome. Say so in the PR template's AI disclosure section, with the model or tool and roughly how much of the change it wrote. Commit messages and PR descriptions carry no AI attribution lines, such as `Co-Authored-By` trailers.

## Secrets

Passwords, API keys, passkeys and tokens stay out of the repo and out of logs. CI scans every commit with gitleaks.
