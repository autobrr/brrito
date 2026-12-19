package upstream

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every shipped recipe with a lock says where its versions come from, so
// the bot can bump each one, and a recipe without one has no file.
func TestParse_Shipped(t *testing.T) {
	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	for _, r := range c.List() {
		dir, err := fs.Sub(recipes.FS, r.Name)
		require.NoError(t, err)

		if r.Packaged() {
			_, err := fs.Stat(dir, File)
			assert.ErrorIs(t, err, fs.ErrNotExist, "%s comes as a package, and has nothing to follow", r.Name)

			continue
		}

		_, err = Parse(dir, r)
		assert.NoError(t, err, r.Name)
	}
}

// publish is held to the builders of the recipe's build, and a release to
// the host builder, which builds on one.
func TestParse_Publish(t *testing.T) {
	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("rtorrent")
	require.NoError(t, err)

	shipped, err := fs.ReadFile(recipes.FS, "rtorrent/"+File)
	require.NoError(t, err)

	tests := []struct {
		publish, want string
	}{
		{`{ builder = "host", release = "ubuntu-22.04" }`, ""},
		{`{ builder = "host" }`, "publish release '' is not a release brrito supports"},
		{`{ builder = "container", release = "ubuntu-22.04" }`, "a build on the container builder is of no release"},
		{`{ builder = "vm" }`, "publish builder 'vm' is not one of the recipe's builders"},
	}
	for _, tt := range tests {
		t.Run(tt.publish, func(t *testing.T) {
			edited := strings.Replace(string(shipped), `publish = { builder = "container" }`, "publish = "+tt.publish, 1)
			require.NotEqual(t, string(shipped), edited)

			_, err := Parse(fstest.MapFS{File: {Data: []byte(edited)}}, r)
			if tt.want == "" {
				assert.NoError(t, err)

				return
			}

			assert.ErrorContains(t, err, tt.want)
		})
	}

	// A published recipe's downloads come from the builds repo.
	edited := string(shipped) + "\n[prebuilt]\namd64 = \"https://example.com/a\"\narm64 = \"https://example.com/b\"\nchecksum = [\"download\"]\nverify = \"none\"\n"
	_, err = Parse(fstest.MapFS{File: {Data: []byte(edited)}}, r)
	assert.ErrorContains(t, err, "a published recipe's come from autobrr/brrito-builds")
}
