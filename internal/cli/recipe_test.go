package cli

import (
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testCatalogTool = `schema      = 1
name        = "tool"
description = "A tool built against two lines of a library"
homepage    = "https://example.com"

[variants.lib]
description = "Library line"
values      = ["1", "2"]
default     = "2"

[source]
default = "prebuilt"

[source.prebuilt]
format = "binary"
bins   = ["tool"]

[service]
exec = "{{bin}}/tool"

[health]
http = "/"
port = "8080"
`

	testCatalogToolLock = `schema = 1

[[version]]
version = "1.1.0"

[[version.prebuilt]]
arch     = "amd64"
variants = { lib = "1" }
url      = "https://example.com/1.1.0/amd64-lib1"
sha256   = "1111111111111111111111111111111111111111111111111111111111111111"

[[version.prebuilt]]
arch     = "amd64"
variants = { lib = "2" }
url      = "https://example.com/1.1.0/amd64-lib2"
sha256   = "2222222222222222222222222222222222222222222222222222222222222222"

[[version.prebuilt]]
arch     = "arm64"
variants = { lib = "2" }
url      = "https://example.com/1.1.0/arm64-lib2"
sha256   = "3333333333333333333333333333333333333333333333333333333333333333"

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch     = "amd64"
variants = { lib = "2" }
url      = "https://example.com/1.0.0/amd64-lib2"
sha256   = "4444444444444444444444444444444444444444444444444444444444444444"

[[version.prebuilt]]
arch     = "arm64"
variants = { lib = "2" }
url      = "https://example.com/1.0.0/arm64-lib2"
sha256   = "5555555555555555555555555555555555555555555555555555555555555555"
`

	testCatalogWeb = `schema      = 1
name        = "web"
description = "Web server"
homepage    = "https://example.org"

[source]
default = "package"

[source.package]
name = "web"
`
)

func newRecipeApp(t *testing.T) *app {
	t.Helper()

	return &app{
		recipes: fstest.MapFS{
			"tool/recipe.toml":   {Data: []byte(testCatalogTool)},
			"tool/versions.lock": {Data: []byte(testCatalogToolLock)},
			"web/recipe.toml":    {Data: []byte(testCatalogWeb)},
			"embed.go":           {Data: []byte("package recipes\n")},
		},
		files:  host.NewLocal(),
		client: http.DefaultClient,
		engine: func() (engineService, error) {
			t.Fatal("brrito recipe needs no engine, and no root")

			return nil, nil
		},
	}
}

func TestRecipeList(t *testing.T) {
	out := mustRun(t, newRecipeApp(t), "recipe", "list")

	assert.Equal(t, `NAME  VERSIONS      SOURCES    DESCRIPTION
tool  1.1.0, 1.0.0  prebuilt*  A tool built against two lines of a library
web   -             package*   Web server
`, out)
}

func TestRecipeList_JSON(t *testing.T) {
	out := mustRun(t, newRecipeApp(t), "recipe", "list", "--output=json")

	// The shape is what other tools read, the builds repo among them, so
	// it is pinned here key by key.
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &doc))

	list, ok := doc["recipes"].([]any)
	require.True(t, ok)
	require.Len(t, list, 2)

	assert.Equal(t, map[string]any{
		"name":        "tool",
		"description": "A tool built against two lines of a library",
		"homepage":    "https://example.com",
		"provides":    []any{},
		"requires":    []any{},
		"sources":     map[string]any{"default": "prebuilt", "kinds": []any{"prebuilt"}},
		"variants": []any{map[string]any{
			"name": "lib", "description": "Library line", "values": []any{"1", "2"}, "default": "2",
		}},
		"versions": []any{
			map[string]any{
				"version": "1.1.0",
				"prebuilt": []any{
					map[string]any{"arch": "amd64", "variants": map[string]any{"lib": "1"}, "url": "https://example.com/1.1.0/amd64-lib1", "sha256": strings.Repeat("1", 64)},
					map[string]any{"arch": "amd64", "variants": map[string]any{"lib": "2"}, "url": "https://example.com/1.1.0/amd64-lib2", "sha256": strings.Repeat("2", 64)},
					map[string]any{"arch": "arm64", "variants": map[string]any{"lib": "2"}, "url": "https://example.com/1.1.0/arm64-lib2", "sha256": strings.Repeat("3", 64)},
				},
				"image": []any{},
				"build": []any{},
			},
			map[string]any{
				"version": "1.0.0",
				"prebuilt": []any{
					map[string]any{"arch": "amd64", "variants": map[string]any{"lib": "2"}, "url": "https://example.com/1.0.0/amd64-lib2", "sha256": strings.Repeat("4", 64)},
					map[string]any{"arch": "arm64", "variants": map[string]any{"lib": "2"}, "url": "https://example.com/1.0.0/arm64-lib2", "sha256": strings.Repeat("5", 64)},
				},
				"image": []any{},
				"build": []any{},
			},
		},
	}, list[0])

	assert.Equal(t, map[string]any{
		"name":        "web",
		"description": "Web server",
		"homepage":    "https://example.org",
		"provides":    []any{},
		"requires":    []any{},
		"sources":     map[string]any{"default": "package", "kinds": []any{"package"}},
		"variants":    []any{},
		"versions":    []any{},
	}, list[1])
}

// A build and an image carry the lock's keys. A key the lock leaves out,
// such as a source's builder, is left out here too.
func TestRecipeList_JSON_BuildAndImage(t *testing.T) {
	sha := strings.Repeat("a", 64)

	data, err := json.Marshal(newLockVersionJSON(recipe.LockVersion{
		Version: "5.3.1",
		Images:  []recipe.LockImage{{Arch: []string{"amd64", "arm64"}, Image: "ghcr.io/example/app:5.3.1", Digest: "sha256:" + sha}},
		Builds: []recipe.LockBuild{{
			Variants: map[string]string{"libtorrent": "2.1"},
			Sources: []recipe.BuildSource{
				{Name: "app", URL: "https://example.com/app.tar.gz", SHA256: sha},
				{Name: "qtbase", URL: "https://example.com/qtbase.tar.xz", SHA256: sha, Builder: "container", Arch: "arm64"},
			},
		}},
	}))
	require.NoError(t, err)

	assert.JSONEq(t, `{
		"version": "5.3.1",
		"prebuilt": [],
		"image": [{"arch": ["amd64", "arm64"], "image": "ghcr.io/example/app:5.3.1", "digest": "sha256:`+sha+`"}],
		"build": [{
			"variants": {"libtorrent": "2.1"},
			"source": [
				{"name": "app", "url": "https://example.com/app.tar.gz", "sha256": "`+sha+`"},
				{"name": "qtbase", "url": "https://example.com/qtbase.tar.xz", "sha256": "`+sha+`", "builder": "container", "arch": "arm64"}
			]
		}]
	}`, string(data))
}

// Every recipe brrito ships passes lint --strict, with what CI allows.
// It is the check that a lock of the binary is in its canonical form.
func TestRecipeLint_Shipped(t *testing.T) {
	a := newRecipeApp(t)
	a.recipes = recipes.FS

	out, err := run(t, a, "recipe", "lint", "--strict", "--allow=prowlarr:hook-size")
	require.NoError(t, err, out)
	assert.Contains(t, out, "prowlarr/hooks/set-login.sh: warning hook-size: hook post_install has ")
	assert.Contains(t, out, "(allowed)")
}

// newCheckout writes the test catalog into a checkout of brrito and moves
// into it.
func newCheckout(t *testing.T, docs ...string) string {
	t.Helper()

	root := t.TempDir()
	for name, content := range map[string]string{
		"recipes/tool/recipe.toml":   testCatalogTool,
		"recipes/tool/versions.lock": testCatalogToolLock,
		"recipes/tool/upstream.toml": testCatalogToolUpstream,
		"recipes/web/recipe.toml":    testCatalogWeb,
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(content), 0o600))
	}

	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))

	for _, name := range docs {
		require.NoError(t, os.WriteFile(filepath.Join(root, "docs", name+".md"), []byte("# "+name+"\n"), 0o600))
	}

	t.Chdir(root)

	return root
}

func TestRecipeLint_Dir(t *testing.T) {
	newCheckout(t, "web")
	a := newRecipeApp(t)

	out, err := run(t, a, "recipe", "lint", "./recipes/tool", "recipes/web/")
	require.NoError(t, err, "a warning fails no run without --strict")
	assert.Equal(t, `recipes/tool: warning docs: no docs/tool.md
recipes/tool/versions.lock: warning lock-arch: version 1.1.0 has a prebuilt lib=1 for amd64 and none for arm64
2 recipes: 0 errors, 2 warnings
`, out)

	_, err = run(t, a, "recipe", "lint", "--strict", "./recipes/tool")
	require.Error(t, err)
	assert.Equal(t, exitFailed, exitCode(err))
	assert.EqualError(t, err, "lint failed")

	out = mustRun(t, a, "recipe", "lint", "--strict", "--allow=tool:docs,lock-arch", "./recipes/tool")
	assert.Contains(t, out, "recipes/tool: warning docs: no docs/tool.md (allowed)")

	// Another recipe's warning is not allowed by the name of this one.
	_, err = run(t, a, "recipe", "lint", "--strict", "--allow=web:docs,lock-arch", "./recipes/tool")
	assert.Error(t, err)
}

// An --allow entry that outlived its warning fails --strict, so the list
// of debt in CI shrinks as the debt is paid.
func TestRecipeLint_UnusedAllow(t *testing.T) {
	newCheckout(t, "tool")
	a := newRecipeApp(t)

	out := mustRun(t, a, "recipe", "lint", "--allow=tool:docs", "./recipes/tool")
	assert.Contains(t, out, "--allow tool:docs matched no warning: take it out\n")

	out, err := run(t, a, "recipe", "lint", "--strict", "--allow=lock-arch,tool:docs", "./recipes/tool")
	require.Error(t, err)
	assert.Equal(t, exitFailed, exitCode(err))
	assert.Contains(t, out, "--allow tool:docs matched no warning")
	assert.NotContains(t, out, "--allow lock-arch")

	out, err = run(t, a, "recipe", "lint", "--strict", "--allow=lock-arch,tool:docs", "--output=json", "./recipes/tool")
	require.Error(t, err)
	assert.Contains(t, out, `"unused_allow":["tool:docs"]`)
}

func TestRecipeLint_Dir_JSON(t *testing.T) {
	newCheckout(t)

	out, err := run(t, newRecipeApp(t), "recipe", "lint", "--strict", "--allow=lock-arch", "--output=json", "./recipes/tool")
	require.Error(t, err)

	assert.JSONEq(t, `{
		"recipes": [{
			"name": "tool",
			"dir": "recipes/tool",
			"hooks": [],
			"findings": [
				{"severity": "warning", "code": "docs", "message": "no docs/tool.md", "fails": true},
				{"severity": "warning", "code": "lock-arch", "file": "versions.lock", "message": "version 1.1.0 has a prebuilt lib=1 for amd64 and none for arm64", "fails": false, "allowed": true}
			]
		}],
		"unused_allow": [],
		"failed": true
	}`, out)
}

// A directory stands in for the recipe of its name, and a broken one
// reports where Parse found the error.
func TestRecipeLint_Dir_Error(t *testing.T) {
	root := newCheckout(t, "tool")

	lock := filepath.Join(root, "recipes/tool/versions.lock")
	require.NoError(t, os.WriteFile(lock, []byte(testCatalogToolLock+"\n[[version.prebuilt]]\nmirror = \"x\"\n"), 0o600))

	out, err := run(t, newRecipeApp(t), "recipe", "lint", "./recipes/tool")
	require.Error(t, err)
	assert.Equal(t, exitFailed, exitCode(err))
	assert.Contains(t, out, "recipes/tool/versions.lock:40: error parse: invalid recipe tool: could not parse versions.lock: unknown key\n")
}

func TestRecipeLint_Fix(t *testing.T) {
	root := newCheckout(t, "tool")
	lock := filepath.Join(root, "recipes/tool/versions.lock")

	// The newest version's downloads in another order, with a comment.
	moved := strings.Replace(testCatalogToolLock, `version = "1.1.0"`, "version = \"1.1.0\"\n# Built by hand.", 1)
	require.NoError(t, os.WriteFile(lock, []byte(moved), 0o600))
	require.NoError(t, os.Chmod(lock, 0o600))

	out := mustRun(t, newRecipeApp(t), "recipe", "lint", "--fix", "--allow=lock-arch", "--strict", "./recipes/tool")
	assert.Contains(t, out, "recipes/tool/versions.lock:5: fixed lock-form: rewritten in its canonical form\n")
	assert.Contains(t, out, "1 fixed")

	data, err := os.ReadFile(lock)
	require.NoError(t, err)
	assert.Equal(t, testCatalogToolLock, string(data))

	info, err := os.Stat(lock)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// Once fixed, there is nothing to fix.
	out = mustRun(t, newRecipeApp(t), "recipe", "lint", "--fix", "--allow=lock-arch", "./recipes/tool")
	assert.NotContains(t, out, "lock-form")
}

func TestRecipeLint_Invalid(t *testing.T) {
	newCheckout(t)

	for _, args := range [][]string{
		{"recipe", "lint", "nope"},
		{"recipe", "lint", "--fix"},
		{"recipe", "lint", "--fix", "tool"},
		{"recipe", "lint", "--allow=nope"},
		{"recipe", "lint", "--allow=tool:parse"},
		{"recipe", "lint", "tool", "./recipes/tool"},
		{"recipe", "lint", "./recipes/missing"},
		{"recipe", "lint", "./recipes/tool/recipe.toml"},
		{"recipe", "lint", "/"},
		{"recipe", "lint", "--output=yaml"},
		{"recipe", "nope"},
	} {
		_, err := run(t, newRecipeApp(t), args...)
		require.Error(t, err, args)
		assert.Equal(t, exitInvalid, exitCode(err), "%v: %v", args, err)
	}
}
