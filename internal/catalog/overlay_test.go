package catalog

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOverlay(t *testing.T) {
	base := newTestRecipes("tool", "other")
	base[".git/HEAD"] = &fstest.MapFile{Data: []byte("ref")}

	laid := fstest.MapFS{
		"recipe.toml":   {Data: []byte(strings.Replace(testRecipe, "A program", "The author's program", 1))},
		"versions.lock": {Data: []byte(testLock)},
	}

	fsys := Overlay(base, map[string]fs.FS{"tool": laid, "new": sub(t, newTestRecipes("new"), "new")})

	// The tree reads as any other: the overlay is what fs.Sub, fs.ReadFile
	// and fs.WalkDir see.
	require.NoError(t, fstest.TestFS(fsys,
		"tool/recipe.toml", "tool/versions.lock",
		"other/recipe.toml", "new/recipe.toml", "new/versions.lock",
	))

	names, err := Names(fsys)
	require.NoError(t, err)
	assert.Equal(t, []string{"new", "other", "tool"}, names, "a dot directory is no recipe")

	c, err := NewCatalog(fsys)
	require.NoError(t, err)

	tool, err := c.FindByName("tool")
	require.NoError(t, err)
	assert.Equal(t, "The author's program", tool.Description, "the laid directory stands in for the recipe of its name")

	other, err := c.FindByName("other")
	require.NoError(t, err)
	assert.Equal(t, "A program", other.Description, "the rest comes from the base")

	_, err = c.FindByName("new")
	assert.NoError(t, err, "a directory of a name the base lacks is added")

	// The base is left as it was.
	data, err := fs.ReadFile(base, "tool/recipe.toml")
	require.NoError(t, err)
	assert.Contains(t, string(data), "A program")
}

// A directory on disk reads through the overlay as it does on its own.
func TestOverlay_Disk(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(testRecipe), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "versions.lock"), []byte(testLock), 0o600))

	fsys := Overlay(newTestRecipes("other"), map[string]fs.FS{"tool": os.DirFS(dir)})
	require.NoError(t, fstest.TestFS(fsys, "tool/recipe.toml", "tool/versions.lock", "other/recipe.toml"))

	_, err := Load(fsys, "tool")
	assert.NoError(t, err)
}

// A laid directory keyed by a name its recipe does not have is what the
// catalog refuses of a directory in the tree.
func TestOverlay_Misnamed(t *testing.T) {
	fsys := Overlay(fstest.MapFS{}, map[string]fs.FS{"netronome": sub(t, newTestRecipes("tool"), "tool")})

	_, err := Load(fsys, "netronome")
	assert.ErrorContains(t, err, "could not load recipe netronome: its name is 'tool', which must match the directory")
}

func sub(t *testing.T, fsys fs.FS, dir string) fs.FS {
	t.Helper()

	s, err := fs.Sub(fsys, dir)
	require.NoError(t, err)

	return s
}
