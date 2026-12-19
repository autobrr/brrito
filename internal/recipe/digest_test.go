package recipe

import (
	"io"
	"io/fs"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func digestFS(t *testing.T, files map[string]string) string {
	t.Helper()

	r, err := Parse(toFS(files))
	require.NoError(t, err)

	return r.Digest
}

func TestParse_Digest(t *testing.T) {
	// The digest is the one sha256sum gives in the recipe's directory:
	//
	//	sha256sum recipe.toml templates/config.toml | sha256sum
	//
	// It is pinned, since state on every machine keeps it.
	assert.Equal(t, "sha256:679bdbd1c65409162a0550a2e9beccd53cbf16a1e37d3453ddd087b3b26c27f6", digestFS(t, newTestFS()))
}

func TestParse_Digest_Changes(t *testing.T) {
	edit := func(name, from, to string) func(files map[string]string) {
		return func(files map[string]string) {
			files[name] = strings.Replace(files[name], from, to, 1)
		}
	}

	tests := []struct {
		name  string
		base  func() map[string]string
		edit  func(files map[string]string)
		moves bool
	}{
		{
			name:  "recipe",
			base:  newTestFS,
			edit:  edit("recipe.toml", "default     = 7474", "default     = 7475"),
			moves: true,
		},
		{
			// A change to the layout alone is a change too. The digest is of
			// the bytes, and not of what they mean.
			name:  "recipe_whitespace",
			base:  newTestFS,
			edit:  edit("recipe.toml", "[service]", "\n[service]"),
			moves: true,
		},
		{
			name:  "template",
			base:  newTestFS,
			edit:  edit("templates/config.toml", "host", "address"),
			moves: true,
		},
		{
			name:  "hook_script",
			base:  withHook,
			edit:  edit("hooks/set-login.sh", "USERNAME", "USER"),
			moves: true,
		},
		{
			name:  "build_script",
			base:  newBuildFS,
			edit:  func(files map[string]string) { files["build/build.sh"] += "echo done\n" },
			moves: true,
		},
		{
			name:  "patch",
			base:  newBuildFS,
			edit:  edit("build/patches/torrent/020-racing.patch", "racing", "racing mode"),
			moves: true,
		},
		{
			name:  "package_recipe",
			base:  newPackageFS,
			edit:  edit("recipe.toml", "nginx", "nginx-light"),
			moves: true,
		},
		{
			// A bump moves the lock alone, and the recipe that renders the
			// new version is the one that rendered the old.
			name: "lock",
			base: newTestFS,
			edit: edit("versions.lock", "1.92.0", "1.93.0"),
		},
		{
			name: "file_parse_does_not_read",
			base: newTestFS,
			edit: func(files map[string]string) {
				files["upstream.toml"] = "github = \"autobrr/autobrr\"\n"
				files["README.md"] = "# autobrr\n"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := tt.base()
			before := digestFS(t, files)

			edited := maps.Clone(files)
			tt.edit(edited)
			require.NotEqual(t, files, edited, "the edit changes nothing")

			after := digestFS(t, edited)
			if tt.moves {
				assert.NotEqual(t, before, after)
			} else {
				assert.Equal(t, before, after)
			}
		})
	}
}

// Two templates whose contents trade places make another recipe, though
// the set of hashes is the same.
func TestParse_Digest_PathsCount(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] += `
[[file]]
path     = "{{config_dir}}/other.toml"
template = "templates/other.toml"
mode     = "seed"
`
	files["templates/other.toml"] = "other = true\n"

	swapped := maps.Clone(files)
	swapped["templates/config.toml"], swapped["templates/other.toml"] = files["templates/other.toml"], files["templates/config.toml"]

	assert.NotEqual(t, digestFS(t, files), digestFS(t, swapped))
}

func TestParse_LockOrigin(t *testing.T) {
	got, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)
	assert.Equal(t, LockEmbedded, got.Lock.Origin)

	// A recipe of a package has no lock file, and its empty lock came from
	// nowhere.
	got, err = Parse(toFS(newPackageFS()))
	require.NoError(t, err)
	assert.Empty(t, got.Lock.Origin)
	assert.NotEmpty(t, got.Digest)
}

// A loader that opens a file in place of reading it whole still puts the file
// in the digest, and a directory or a Stat puts nothing there.
func TestReadFS(t *testing.T) {
	read := newReadFS(toFS(map[string]string{
		"recipe.toml":     "schema = 1\n",
		"versions.lock":   "schema = 1\n",
		"templates/a.txt": "a\n",
		"templates/b.txt": "b\n",
	}))

	f, err := read.Open("templates/a.txt")
	require.NoError(t, err)

	info, err := f.Stat()
	require.NoError(t, err)
	assert.Equal(t, "a.txt", info.Name())
	assert.Equal(t, int64(2), info.Size())

	data, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.Equal(t, "a\n", string(data))

	data, err = fs.ReadFile(read, "recipe.toml")
	require.NoError(t, err)
	// The caller may change what it gets, and the digest does not see that.
	data[0] = 'X'

	_, err = fs.ReadFile(read, "versions.lock")
	require.NoError(t, err)

	_, err = fs.Stat(read, "templates/b.txt")
	require.NoError(t, err)

	_, err = fs.ReadDir(read, "templates")
	require.NoError(t, err)

	dir, err := read.Open("templates")
	require.NoError(t, err)
	require.NoError(t, dir.Close())

	assert.Equal(t, map[string][]byte{
		"recipe.toml":     []byte("schema = 1\n"),
		"versions.lock":   []byte("schema = 1\n"),
		"templates/a.txt": []byte("a\n"),
	}, read.read)

	// sha256sum recipe.toml templates/a.txt | sha256sum
	got, err := read.digest()
	require.NoError(t, err)
	assert.Equal(t, "sha256:0d6f9e95289b867236582a2a931499d6f563efe2ba73344a2601df424804858d", got)
}

// readFS is an fs.FS by the standard library's own check.
func TestReadFS_TestFS(t *testing.T) {
	read := newReadFS(toFS(map[string]string{
		"recipe.toml":     "schema = 1\n",
		"templates/a.txt": "a\n",
	}))

	require.NoError(t, fstest.TestFS(read, "recipe.toml", "templates/a.txt"))
}

func TestReadFS_Digest_LineBreak(t *testing.T) {
	read := newReadFS(toFS(map[string]string{"a\nb": "x"}))

	_, err := fs.ReadFile(read, "a\nb")
	require.NoError(t, err)

	_, err = read.digest()
	assert.ErrorContains(t, err, `path "a\nb" has a line break`)
}
