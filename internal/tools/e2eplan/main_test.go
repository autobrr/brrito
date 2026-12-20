package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gitRepoOf makes a repository with the real recipes and suite on main, and
// a branch pr that changes Sonarr's download and a doc beside a file it
// renames.
func gitRepoOf(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	gitIn := func(args ...string) {
		t.Helper()

		cmd := exec.CommandContext(t.Context(), "git", append( //nolint:gosec // the arguments are the test's own
			[]string{"-C", dir, "-c", "user.name=e2eplan", "-c", "user.email=e2eplan@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	}

	for _, sub := range []string{"recipes", "test/e2e"} {
		for name, file := range copyDir(t, "../../../"+sub) {
			path := filepath.Join(dir, sub, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, file.Data, 0o600))
		}
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("brrito\n"), 0o600))

	gitIn("init", "--quiet", "--initial-branch=main")
	gitIn("add", ".")
	gitIn("commit", "--quiet", "-m", "main")
	gitIn("switch", "--quiet", "-c", "pr")

	lock := filepath.Join(dir, "recipes/sonarr/versions.lock")
	content, err := os.ReadFile(lock)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(lock, bytes.Replace( //nolint:gosec // the path is in the test's own directory
		content, []byte(sonarrPrebuiltSHA), []byte(otherSHA), 1), 0o600))

	gitIn("mv", "README.md", "docs.md")
	gitIn("commit", "--quiet", "-am", "pr")

	return dir
}

func TestRun(t *testing.T) {
	dir := gitRepoOf(t)

	output := filepath.Join(t.TempDir(), "output")
	summary := filepath.Join(t.TempDir(), "summary")
	t.Setenv("GITHUB_OUTPUT", output)
	t.Setenv("GITHUB_STEP_SUMMARY", summary)

	var stdout bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"-repo", dir, "-base", "main", "-head", "pr"}, &stdout))

	assert.Contains(t, stdout.String(), "recipe sonarr changed a [[version.prebuilt]]")
	assert.Contains(t, stdout.String(), "no e2e for README.md, docs.md", "a rename lists both paths")

	written, err := os.ReadFile(summary)
	require.NoError(t, err)
	assert.Equal(t, stdout.String(), string(written))

	out, err := os.ReadFile(output)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	require.Len(t, lines, 2)
	assert.Equal(t, "e2e=true", lines[1])

	matrixJSON, ok := strings.CutPrefix(lines[0], "matrix=")
	require.True(t, ok)

	var matrix struct {
		Include []map[string]any `json:"include"`
	}
	require.NoError(t, json.Unmarshal([]byte(matrixJSON), &matrix))
	require.NotEmpty(t, matrix.Include)

	for _, j := range matrix.Include {
		assert.Equal(t, "native", j["runtimes"])
		assert.Equal(t, "sonarr", j["recipes"])
		assert.Equal(t, "TestFreshMachine TestFreshMachineCaddy TestRecipe/prebuilt/sonarr TestRouteApps TestRouteAppsCaddy TestSonarr/prebuilt TestSwitchProxy", j["expect"])
		assert.NotContains(t, j, "vm", "an empty value is left out, which the workflow reads as false")
	}
}

func TestRun_NoE2E(t *testing.T) {
	dir := gitRepoOf(t)

	output := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", output)
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	// main against itself changes nothing.
	require.NoError(t, run(t.Context(), []string{"-repo", dir, "-base", "main", "-head", "main"}, &bytes.Buffer{}))

	out, err := os.ReadFile(output)
	require.NoError(t, err)
	assert.Equal(t, "matrix={\"include\":[]}\ne2e=false\n", string(out))
}

func TestRun_Full(t *testing.T) {
	dir := gitRepoOf(t)

	t.Setenv("GITHUB_OUTPUT", "")
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	var stdout bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"-repo", dir, "-full", "-base", "main", "-head", "pr"}, &stdout))
	assert.Contains(t, stdout.String(), "the whole matrix runs")
}

func TestRun_BadRevision(t *testing.T) {
	dir := gitRepoOf(t)

	t.Setenv("GITHUB_OUTPUT", "")

	err := run(t.Context(), []string{"-repo", dir, "-base", "nothing", "-head", "pr"}, &bytes.Buffer{})
	assert.ErrorContains(t, err, "git merge-base")

	err = run(t.Context(), []string{"-repo", dir, "-base", "main", "-head", ""}, &bytes.Buffer{})
	assert.ErrorContains(t, err, "-head names no commit")

	err = run(t.Context(), []string{"-repo", dir, "-full", "-head", "nothing"}, &bytes.Buffer{})
	assert.ErrorContains(t, err, "could not find commit: nothing")
}
