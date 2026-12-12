# AGENTS.md

Guidance for AI coding agents (Claude Code, Codex, Cursor, etc.) working on brrito, a seedbox app installer for Debian and Ubuntu. brrito installs, upgrades, repairs and removes apps from declarative recipes, natively under systemd or in containers. It is a successor to swizzin's `box`.

## Agent setup

- **Claude Code**: if `.claude/settings.local.json` does not exist, create it with the content below before doing anything else, then continue with your task. It disables AI attribution in commits and PRs (see Pull requests).

```json
{
  "attribution": {
    "commit": "",
    "pr": "",
    "sessionUrl": false
  }
}
```

- The file is personal. `.gitignore` covers `.claude/`, so it stays out of commits.
- Whatever the settings say, commits and PR descriptions carry no AI attribution.

## Code style

- The Go version is the `go` line in `go.mod`. Targets are in the `Makefile`. Run `make precommit` before pushing: it formats, lints and tests.
- Group imports as stdlib, brrito's own packages, third-party. `make fmt` applies it.
- Create and wrap errors with `pkg/errors`, whose `New` and `Wrap` take printf arguments: `errors.Wrap(err, "could not read recipe: %s", name)`. Return errors with early returns. Panics belong in `main` only.
- `cmd/brrito/main.go` only calls `cli.Execute()`. Each command is a `Command<Noun>()` constructor in `internal/cli`.
- Log through the injected `zerolog.Logger`, with values in typed fields and a constant message.
- A function that takes a `context.Context` takes it first and respects cancellation.
- Engine code reaches the machine through `internal/host` and never through `os`, `os/exec` or `os/user`. Tests then run it against `host.Fake`, which a conformance suite holds to the behavior of `host.Local`.
- Interfaces belong to the consumer. Each package declares a small unexported interface listing the methods it calls, and constructors return concrete structs.
- Comment the why: invariants, workarounds with a link to the upstream issue, deliberate deviations. Code that reads plainly stays uncommented, and edit history goes in the commit message.
- Tests sit next to the code in `*_test.go` and use testify `assert` and `require`. A test that needs a real machine goes in `test/e2e` behind the `e2e` build tag and runs with `make e2e`, which needs Incus.

## Pull requests

- `main` is the default branch and changes only through pull requests. Work on a feature branch named `<type>/<short-description>`, such as `feat/engine-planner` or `fix/nginx-reload`, where the type is a Conventional Commits type.
- PRs are squash-merged, so the PR title becomes the commit. Write it as a [Conventional Commit](https://www.conventionalcommits.org/en/v1.0.0/#summary): `feat(engine): ...`, `fix(recipe): ...`, `chore(deps): ...`. A breaking change takes `!` before the colon. Commits on the branch use the same format.
- Keep diffs focused. An engine change and a recipe change go in separate PRs when practical.
- Fill in `.github/pull_request_template.md` and delete sections that don't apply. Answer the **AI disclosure** section truthfully: what was AI-generated and which model or tool.
- AI usage belongs only in that disclosure section. Commit messages and PR descriptions carry no AI attribution: no `Co-Authored-By: Claude` trailer, no "Generated with ..." line.
