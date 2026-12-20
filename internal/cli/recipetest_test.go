package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTestMachine stands in for the machine of brrito recipe test. Its
// brrito fails every install, so a test runs to its install step and no
// further.
type fakeTestMachine struct {
	t *testing.T

	opts    incus.LaunchOptions
	pushed  map[string][]byte
	calls   []string
	deleted bool
	// release is what the machine says it runs.
	release string
	// deleteErr is what a delete fails with.
	deleteErr error
	// onInstall runs as brrito install starts.
	onInstall func()
}

func (m *fakeTestMachine) WaitReady(context.Context) error { return nil }

func (m *fakeTestMachine) PushFile(_ context.Context, src, dst string, _ fs.FileMode) error {
	data, err := os.ReadFile(src)
	require.NoError(m.t, err)

	m.pushed[dst] = data

	return nil
}

func (m *fakeTestMachine) Delete(context.Context) error {
	m.deleted = m.deleteErr == nil

	return m.deleteErr
}

func (m *fakeTestMachine) Exec(_ context.Context, command ...string) (incus.Result, error) {
	line := strings.Join(command, " ")
	m.calls = append(m.calls, line)

	switch {
	case command[0] == "bash" && strings.Contains(command[2], "os-release"):
		return incus.Result{Stdout: m.release + "\namd64\n"}, nil
	case command[0] == "bash" && strings.Contains(command[2], "useradd"):
		return incus.Result{Stdout: "/home/seedbox\n"}, nil
	case command[0] == "brrito" && slices.Contains(command, "install"):
		if m.onInstall != nil {
			m.onInstall()
		}

		return incus.Result{Stderr: "Error: no network", ExitCode: 1}, errors.New("command '%s' exited 1: Error: no network", line)
	}

	return incus.Result{}, nil
}

// newRecipeTestApp returns the app of the recipe commands with a launch
// that hands out a fake machine.
func newRecipeTestApp(t *testing.T) (*app, **fakeTestMachine) {
	t.Helper()

	a := newRecipeApp(t)

	var launched *fakeTestMachine

	a.launch = func(_ context.Context, opts incus.LaunchOptions) (testMachine, error) {
		launched = &fakeTestMachine{t: t, opts: opts, pushed: map[string][]byte{}, release: "debian-13"}

		return launched, nil
	}

	self := filepath.Join(t.TempDir(), "brrito")
	require.NoError(t, os.WriteFile(self, []byte("brrito itself"), 0o600))

	a.executable = func() (string, error) { return self, nil }

	return a, &launched
}

func TestRecipeTest(t *testing.T) {
	a, launched := newRecipeTestApp(t)

	out, err := run(t, a, "recipe", "test", "tool")
	require.EqualError(t, err, "recipe tool failed its install step")
	assert.False(t, errors.IsInvalid(err))

	m := *launched
	require.NotNil(t, m)

	assert.Regexp(t, `^brrito-recipe-test-[a-z2-7]{8}$`, m.opts.Name)
	assert.Equal(t, incus.LaunchOptions{Image: "images:debian/13", Name: m.opts.Name}, m.opts)
	assert.Equal(t, map[string][]byte{"/usr/local/bin/brrito": []byte("brrito itself")}, m.pushed)
	assert.True(t, m.deleted)

	// The recipe of the binary needs no flag, and is held at the version
	// before the newest.
	assert.Contains(t, m.calls, "brrito install tool --owner seedbox --version 1.0.0")

	got := lines(out)
	require.Len(t, got, 4)
	assert.Equal(t, "test tool from prebuilt on images:debian/13, in "+m.opts.Name, got[0])
	assert.Regexp(t, `^machine     passed  +0s  debian-13 amd64, owner seedbox$`, got[1])
	assert.Regexp(t, `^install     failed  +0s  command 'brrito install tool --owner seedbox --version 1.0.0' exited 1: Error: no network$`, got[2])
	assert.Regexp(t, `^tool failed its install step on images:debian/13 from prebuilt, in 0s$`, got[3])
}

func TestRecipeTest_JSON(t *testing.T) {
	a, launched := newRecipeTestApp(t)

	out, err := run(t, a, "recipe", "test", "tool", "--output=json", "--keep", "--image", "images:ubuntu/24.04")
	require.Error(t, err)

	m := *launched
	assert.False(t, m.deleted, "the machine was kept")

	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &doc))

	steps, ok := doc["steps"].([]any)
	require.True(t, ok)
	require.Len(t, steps, 2)

	for _, step := range steps {
		delete(step.(map[string]any), "seconds")
	}

	delete(doc, "seconds")

	assert.Equal(t, map[string]any{
		"recipe":   "tool",
		"source":   "prebuilt",
		"image":    "images:ubuntu/24.04",
		"vm":       false,
		"instance": m.opts.Name,
		"kept":     true,
		"release":  "debian-13",
		"arch":     "amd64",
		"result":   "failed",
		"steps": []any{
			map[string]any{"name": "machine", "result": "passed", "detail": "debian-13 amd64, owner seedbox"},
			map[string]any{"name": "install", "result": "failed", "detail": "command 'brrito install tool --owner seedbox --version 1.0.0' exited 1: Error: no network"},
		},
	}, doc)
}

// A recipe the release refuses is skipped, which passes.
func TestRecipeTest_Skipped(t *testing.T) {
	a, launched := newRecipeTestApp(t)

	dir := filepath.Join(t.TempDir(), "tool")
	require.NoError(t, os.Mkdir(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(testCatalogTool+"\n[unsupported]\ndebian-13 = \"it is too old\"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "versions.lock"), []byte(testCatalogToolLock), 0o600))

	out := mustRun(t, a, "recipe", "test", dir)

	assert.Contains(t, out, "tool skipped on images:debian/13: recipe tool does not install on debian-13: it is too old\n")
	assert.True(t, (*launched).deleted)
}

// A machine the test could not delete fails the command, which says how to
// delete it.
func TestRecipeTest_DeleteFails(t *testing.T) {
	a, launched := newRecipeTestApp(t)

	launch := a.launch
	a.launch = func(ctx context.Context, opts incus.LaunchOptions) (testMachine, error) {
		m, err := launch(ctx, opts)
		(*launched).deleteErr = errors.New("incus is not running")

		return m, err
	}

	dir := filepath.Join(t.TempDir(), "tool")
	require.NoError(t, os.Mkdir(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(testCatalogTool+"\n[unsupported]\ndebian-13 = \"it is too old\"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "versions.lock"), []byte(testCatalogToolLock), 0o600))

	_, err := run(t, a, "recipe", "test", dir, "--output=json")

	name := (*launched).opts.Name
	require.EqualError(t, err, "could not delete "+name+", which incus delete --force "+name+" takes: incus is not running")
}

// A launch that failed may have made the machine after all, so the test
// deletes it and says how.
func TestRecipeTest_LaunchFails(t *testing.T) {
	a, _ := newRecipeTestApp(t)

	var made *fakeTestMachine

	a.launch = func(_ context.Context, opts incus.LaunchOptions) (testMachine, error) {
		made = &fakeTestMachine{t: t, opts: opts}

		return made, errors.New("could not launch instance: %s: signal: interrupt", opts.Name)
	}

	_, err := run(t, a, "recipe", "test", "tool")
	require.Error(t, err)

	name := made.opts.Name
	assert.EqualError(t, err, "could not launch the machine; incus delete --force "+name+" takes it if incus made it after all: could not launch instance: "+name+": signal: interrupt")
	assert.True(t, made.deleted)
	assert.Empty(t, made.calls)
}

// A test that was stopped says so, and is no failure of the recipe.
func TestRecipeTest_Stopped(t *testing.T) {
	a, launched := newRecipeTestApp(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	launch := a.launch
	a.launch = func(ctx context.Context, opts incus.LaunchOptions) (testMachine, error) {
		m, err := launch(ctx, opts)
		(*launched).onInstall = cancel

		return m, err
	}

	var out bytes.Buffer

	command := newRootCommand(a)
	command.SetOut(&out)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"recipe", "test", "tool", "--output=json"})

	err := execute(ctx, command)
	require.EqualError(t, err, "the test of recipe tool was stopped in its install step")

	var doc recipeTestJSON
	require.NoError(t, json.Unmarshal(out.Bytes(), &doc))
	assert.Equal(t, "canceled", doc.Result)
	assert.True(t, (*launched).deleted)
}

// A recipe from a directory goes onto the machine as it was read here, and
// every brrito command there lays it over the catalog.
func TestRecipeTest_Dir(t *testing.T) {
	a, launched := newRecipeTestApp(t)

	dir := filepath.Join(t.TempDir(), "tool")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "hooks"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(testCatalogTool), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "versions.lock"), []byte(testCatalogToolLock), 0o600))
	//nolint:gosec // G306: a hook keeps its mode on the machine.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hooks", "run.sh"), []byte("#!/bin/sh\n"), 0o700))

	_, err := run(t, a, "recipe", "test", dir)
	require.Error(t, err)

	m := *launched

	packed, ok := m.pushed["/var/lib/brrito-recipe-test/tool.tar"]
	require.True(t, ok, "the recipe was not pushed")

	files := map[string]string{}
	modes := map[string]int64{}

	tr := tar.NewReader(bytes.NewReader(packed))

	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		require.NoError(t, err)

		data, err := io.ReadAll(tr)
		require.NoError(t, err)

		files[header.Name] = string(data)
		modes[header.Name] = header.Mode
	}

	assert.Equal(t, map[string]string{
		"hooks/":        "",
		"hooks/run.sh":  "#!/bin/sh\n",
		"recipe.toml":   testCatalogTool,
		"versions.lock": testCatalogToolLock,
	}, files)
	assert.Equal(t, int64(0o700), modes["hooks/run.sh"])

	assert.Contains(t, m.calls, `sh -c rm -rf "$1" && mkdir -p "$1" && tar --extract --no-same-owner --file "$2" --directory "$1" && rm "$2" sh /var/lib/brrito-recipe-test/recipes/tool /var/lib/brrito-recipe-test/tool.tar`)
	assert.Contains(t, m.calls, "env BRRITO_RECIPE_TEST=1 brrito --recipe-dir /var/lib/brrito-recipe-test/recipes/tool install tool --owner seedbox --version 1.0.0")
}

func TestRecipeTest_Machine(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want incus.LaunchOptions
	}{
		{
			name: "vm",
			args: []string{"--vm"},
			want: incus.LaunchOptions{Image: "images:debian/13", VM: true},
		},
		{
			name: "image",
			args: []string{"--source", "image"},
			want: incus.LaunchOptions{Image: "images:debian/13", Nesting: true},
		},
		{
			name: "build",
			args: []string{"--source", "build"},
			want: incus.LaunchOptions{Image: "images:debian/13", VM: true, CPUs: 4, Memory: "12GiB"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := newRecipeTestApp(t)
			// qBittorrent has a download, an image and a build.
			a.recipes = recipes.FS

			var got *incus.LaunchOptions

			a.launch = func(_ context.Context, opts incus.LaunchOptions) (testMachine, error) {
				got = &opts

				return nil, errors.New("no incus")
			}

			_, err := run(t, a, append([]string{"recipe", "test", "qbittorrent"}, tt.args...)...)
			require.ErrorContains(t, err, ": no incus")
			require.NotNil(t, got)

			got.Name = ""
			assert.Equal(t, tt.want, *got)
		})
	}
}

func TestRecipeTest_Invalid(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "tool")
	require.NoError(t, os.Mkdir(broken, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(broken, "recipe.toml"), []byte(testCatalogTool+"\nnonsense = 1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(broken, "versions.lock"), []byte(testCatalogToolLock), 0o600))

	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "unknown_recipe",
			args:    []string{"nosuch"},
			wantErr: "no recipe named nosuch: name a directory with a slash, such as ./nosuch",
		},
		{
			name:    "unknown_source",
			args:    []string{"tool", "--source", "image"},
			wantErr: "recipe tool has no image source, only prebuilt",
		},
		{
			name:    "broken_recipe",
			args:    []string{broken},
			wantErr: "brrito recipe lint " + broken + " says more",
		},
		{
			name:    "no_recipe",
			args:    []string{},
			wantErr: "accepts 1 arg(s), received 0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, launched := newRecipeTestApp(t)

			_, err := run(t, a, append([]string{"recipe", "test"}, tt.args...)...)
			require.ErrorContains(t, err, tt.wantErr)
			assert.True(t, errors.IsInvalid(err))
			assert.Nil(t, *launched, "a machine was launched for bad input")
		})
	}
}

// The hidden flag lays a directory over the catalog, for the brrito that
// brrito recipe test pushes into its machine.
func TestRecipeDirFlag(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tool")
	require.NoError(t, os.Mkdir(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(strings.Replace(testCatalogTool, "A tool built against two lines of a library", "A tool from a directory", 1)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "versions.lock"), []byte(testCatalogToolLock), 0o600))

	// brrito recipe test sets the variable for the brrito in its machine.
	inTest := func() *app {
		a := newRecipeApp(t)
		a.environ = []string{"PATH=/usr/bin", recipeTestEnv + "=1"}

		return a
	}

	out := mustRun(t, inTest(), "--recipe-dir", dir, "recipe", "list")
	assert.Contains(t, out, "A tool from a directory")

	out = mustRun(t, newRecipeApp(t), "recipe", "list")
	assert.NotContains(t, out, "A tool from a directory")

	// The flag is no part of brrito's help.
	assert.NotContains(t, mustRun(t, newRecipeApp(t), "--help"), "recipe-dir")
	assert.NotContains(t, mustRun(t, newRecipeApp(t), "install", "--help"), "recipe-dir")

	for _, args := range [][]string{
		{"--recipe-dir", filepath.Join(dir, "recipe.toml")},
		{"--recipe-dir", dir, "--recipe-dir", dir},
	} {
		_, err := run(t, inTest(), append(args, "recipe", "list")...)
		require.Error(t, err)
		assert.True(t, errors.IsInvalid(err), err)
	}
}

// Outside brrito recipe test, brrito refuses the flag: an install on a
// user's machine loads only the recipes the binary ships.
func TestRecipeDirFlag_Refused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tool")
	require.NoError(t, os.Mkdir(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(testCatalogTool), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "versions.lock"), []byte(testCatalogToolLock), 0o600))

	for _, environ := range [][]string{
		nil,
		{recipeTestEnv + "=0"},
		{recipeTestEnv + "="},
		{"X_" + recipeTestEnv + "=1"},
	} {
		for _, args := range [][]string{
			{"--recipe-dir", dir, "recipe", "list"},
			{"install", "--recipe-dir", dir, "tool"},
		} {
			a := newRecipeApp(t)
			a.environ = environ

			_, err := run(t, a, args...)
			require.Error(t, err, "%v %v", environ, args)
			assert.True(t, errors.IsInvalid(err), err)
			assert.ErrorContains(t, err, "--recipe-dir is for the brrito that brrito recipe test runs on its machine, with BRRITO_RECIPE_TEST=1")
		}
	}
}
