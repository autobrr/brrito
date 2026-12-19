package main

import (
	"path"
	"strings"
)

// pathKind is what a changed path makes the plan run.
type pathKind int

const (
	// pathEngine runs the engine matrix. It is what a path the table does
	// not know runs, and the nightly runs the rest.
	pathEngine pathKind = iota
	// pathEngineBuilds runs the engine matrix and every build job.
	pathEngineBuilds
	// pathNone runs no e2e.
	pathNone
	// pathRecipe runs the tests of the recipe, by what its diff changes.
	pathRecipe
	// pathSuite runs the tests whose code reaches the file.
	pathSuite
)

// noE2E are paths that no e2e test reads: docs, and files only the fast
// jobs read.
var noE2E = []string{
	"docs/",
	"schema/",
	"LICENSE",
	".github/dependabot.yml",
	".github/pull_request_template.md",
	".github/ISSUE_TEMPLATE/",
	".golangci.yml",
	".gitleaks.toml",
}

// engineBuilds are paths a build could change through: the builders, the
// host they run on, the engine's build path, the e2e job's steps, and the
// table the build jobs are packed by.
var engineBuilds = []string{
	"internal/build/",
	"internal/host/",
	"internal/engine/build",
	".github/workflows/ci.yml",
	"internal/tools/e2eplan/builds.go",
}

// classify returns what a changed path runs, and the recipe or the suite's
// file it is.
func classify(p string) (pathKind, string) {
	if strings.HasSuffix(p, ".md") || hasPrefix(p, noE2E) {
		return pathNone, ""
	}

	if hasPrefix(p, engineBuilds) {
		return pathEngineBuilds, ""
	}

	// recipes/embed.go and any other file beside the recipes is the
	// engine's.
	if rest, ok := strings.CutPrefix(p, "recipes/"); ok {
		if app, _, ok := strings.Cut(rest, "/"); ok {
			return pathRecipe, app
		}
	}

	if file, ok := strings.CutPrefix(p, "test/e2e/"); ok && !strings.Contains(file, "/") && strings.HasSuffix(file, "_test.go") {
		return pathSuite, path.Base(file)
	}

	return pathEngine, ""
}

func hasPrefix(p string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if p == prefix || strings.HasPrefix(p, prefix) {
			return true
		}
	}

	return false
}
