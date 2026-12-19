package recipe

import (
	"maps"
	"strings"
	"testing"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testFormatVariants = map[string]Variant{
	"libtorrent": {Values: []string{"1.2", "2.1"}, Default: "2.1"},
	"qt":         {Values: []string{"6", "5"}, Default: "6"},
}

func testFormatLock() *Lock {
	sha := strings.Repeat("a", 64)
	digest := "sha256:" + strings.Repeat("b", 64)

	return &Lock{
		Schema: 1,
		Versions: []LockVersion{
			{
				Version: "2.0.0",
				// Out of order on purpose: the writer sorts by the
				// recipe's values, libtorrent first, then the
				// architecture.
				Builds: []LockBuild{
					{
						Variants: map[string]string{"libtorrent": "2.1", "qt": "6"},
						Sources: []BuildSource{
							{Name: "app", URL: "https://example.com/app-2.0.0.tar.gz", SHA256: sha},
							{Name: "qtbase", URL: "https://example.com/qtbase.tar.xz", SHA256: sha, Builder: "container"},
							{Name: "python", URL: "https://example.com/python-arm64.tar.gz", SHA256: sha, Arch: "arm64"},
						},
					},
					{
						Variants: map[string]string{"libtorrent": "1.2", "qt": "6"},
						Sources:  []BuildSource{{Name: "app", URL: "https://example.com/app-2.0.0.tar.gz", SHA256: sha}},
					},
				},
				Images: []LockImage{
					{Arch: []string{"arm64", "amd64"}, Variants: map[string]string{"libtorrent": "2.1", "qt": "5"}, Image: "ghcr.io/example/app:2.0.0-lt2.1-qt5", Digest: digest},
					{Arch: []string{"amd64"}, Variants: map[string]string{"libtorrent": "2.1", "qt": "6"}, Image: "ghcr.io/example/app:2.0.0-lt2.1", Digest: digest},
				},
				Prebuilt: []Artifact{
					{Arch: "arm64", Variants: map[string]string{"libtorrent": "2.1", "qt": "6"}, URL: "https://example.com/2.0.0/arm64-lt2.1", SHA256: sha},
					{Arch: "amd64", Variants: map[string]string{"libtorrent": "2.1", "qt": "6"}, URL: "https://example.com/2.0.0/amd64-lt2.1", SHA256: sha},
					{Arch: "amd64", Variants: map[string]string{"libtorrent": "1.2", "qt": "6"}, URL: "https://example.com/2.0.0/amd64-lt1.2", SHA256: sha},
				},
			},
			// The versions keep their order: it is data.
			{
				Version:  "nightly",
				Prebuilt: []Artifact{{Arch: "amd64", Variants: map[string]string{"libtorrent": "2.1", "qt": "6"}, URL: `https://example.com/"quoted"\path`, SHA256: sha}},
			},
		},
	}
}

func TestLock_Format(t *testing.T) {
	sha := strings.Repeat("a", 64)
	digest := "sha256:" + strings.Repeat("b", 64)

	want := `schema = 1

[[version]]
version = "2.0.0"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "1.2", qt = "6" }
url      = "https://example.com/2.0.0/amd64-lt1.2"
sha256   = "` + sha + `"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "2.1", qt = "6" }
url      = "https://example.com/2.0.0/amd64-lt2.1"
sha256   = "` + sha + `"

[[version.prebuilt]]
arch     = "arm64"
variants = { libtorrent = "2.1", qt = "6" }
url      = "https://example.com/2.0.0/arm64-lt2.1"
sha256   = "` + sha + `"

[[version.image]]
arch     = ["amd64"]
variants = { libtorrent = "2.1", qt = "6" }
image    = "ghcr.io/example/app:2.0.0-lt2.1"
digest   = "` + digest + `"

[[version.image]]
arch     = ["amd64", "arm64"]
variants = { libtorrent = "2.1", qt = "5" }
image    = "ghcr.io/example/app:2.0.0-lt2.1-qt5"
digest   = "` + digest + `"

[[version.build]]
variants = { libtorrent = "1.2", qt = "6" }

[[version.build.source]]
name   = "app"
url    = "https://example.com/app-2.0.0.tar.gz"
sha256 = "` + sha + `"

[[version.build]]
variants = { libtorrent = "2.1", qt = "6" }

[[version.build.source]]
name   = "app"
url    = "https://example.com/app-2.0.0.tar.gz"
sha256 = "` + sha + `"

[[version.build.source]]
name    = "qtbase"
url     = "https://example.com/qtbase.tar.xz"
sha256  = "` + sha + `"
builder = "container"

[[version.build.source]]
name   = "python"
url    = "https://example.com/python-arm64.tar.gz"
sha256 = "` + sha + `"
arch   = "arm64"

[[version]]
version = "nightly"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "2.1", qt = "6" }
url      = "https://example.com/\"quoted\"\\path"
sha256   = "` + sha + `"
`

	lock := testFormatLock()
	got := lock.Format(testFormatVariants)
	assert.Equal(t, want, string(got))

	// What it writes reads back as the lock it was, in its new order.
	var back Lock
	require.NoError(t, toml.Unmarshal(got, &back))
	require.Len(t, back.Versions, 2)
	assert.Equal(t, sortedArtifacts(lock.Versions[0].Prebuilt, testFormatVariants), back.Versions[0].Prebuilt)
	assert.Equal(t, lock.Versions[0].Builds[0].Sources, back.Versions[0].Builds[1].Sources, "a build's sources keep their order")
	assert.Equal(t, lock.Versions[1], back.Versions[1])

	// And it is the form of its own output.
	assert.Equal(t, string(got), string(back.Format(testFormatVariants)))
}

// A recipe without variants writes no variants key, and a build with no
// keys is a header alone.
func TestLock_Format_NoVariants(t *testing.T) {
	sha := strings.Repeat("c", 64)
	lock := &Lock{Schema: 1, Versions: []LockVersion{{
		Version: "0.16.29",
		Builds:  []LockBuild{{Sources: []BuildSource{{Name: "rtorrent", URL: "https://example.com/rtorrent.tar.gz", SHA256: sha}}}},
	}}}

	assert.Equal(t, `schema = 1

[[version]]
version = "0.16.29"

[[version.build]]

[[version.build.source]]
name   = "rtorrent"
url    = "https://example.com/rtorrent.tar.gz"
sha256 = "`+sha+`"
`, string(lock.Format(nil)))
}

func TestTomlString(t *testing.T) {
	for _, s := range []string{"plain", `a"b`, `a\b`, "tab\there", "line\nbreak", "\x00\x1f\x7f", "ünïcode"} {
		var back struct {
			Value string `toml:"value"`
		}

		require.NoError(t, toml.Unmarshal([]byte("value = "+tomlString(s)), &back), s)
		assert.Equal(t, s, back.Value)
	}
}

// Parse names the file, and the line where the decoder gives one.
func TestParse_FileError(t *testing.T) {
	tests := []struct {
		name     string
		files    map[string]string
		wantFile string
		wantLine int
		wantErr  string
	}{
		{
			name: "unknown_key",
			files: map[string]string{
				"recipe.toml":   strings.Replace(testRecipe, "[service]\n", "[service]\nexce = \"typo\"\n", 1),
				"versions.lock": testLock,
			},
			wantFile: "recipe.toml",
			wantLine: linesBefore(testRecipe, "[service]") + 2,
			wantErr:  "could not parse recipe.toml: unknown key",
		},
		{
			name: "syntax",
			files: map[string]string{
				"recipe.toml":   testRecipe,
				"versions.lock": testLock + "\n[[version\n",
			},
			wantFile: "versions.lock",
			wantLine: strings.Count(testLock, "\n") + 2,
			wantErr:  "could not parse versions.lock",
		},
		{
			name: "lock_validation",
			files: map[string]string{
				"recipe.toml":   testRecipe,
				"versions.lock": strings.Replace(testLock, `arch   = "amd64"`, `arch   = "riscv64"`, 1),
			},
			wantFile: "versions.lock",
			wantErr:  "invalid recipe autobrr: versions.lock: version 1.92.0: unknown architecture 'riscv64'",
		},
		{
			name: "recipe_validation",
			files: map[string]string{
				"recipe.toml":   strings.Replace(testRecipe, `name        = "autobrr"`, `name        = "Auto"`, 1),
				"versions.lock": testLock,
			},
			wantFile: "recipe.toml",
			wantErr:  "invalid recipe Auto: invalid name 'Auto'",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newTestFS()
			maps.Copy(files, tt.files)

			_, err := Parse(toFS(files))
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.wantErr)

			file, ok := errors.AsType[*FileError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tt.wantFile, file.File)
			assert.Equal(t, tt.wantLine, file.Line)
		})
	}
}

// linesBefore counts the lines of text before a mark in it.
func linesBefore(text, mark string) int {
	before, _, _ := strings.Cut(text, mark)

	return strings.Count(before, "\n")
}
