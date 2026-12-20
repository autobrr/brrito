package upstream

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/recipe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The test recipe with an extra download, ffmpeg.
var (
	extraRecipe = strings.Replace(testRecipe, "bins   = [\"app\"]\n", "bins   = [\"app\"]\n\n[source.prebuilt.extra.ffmpeg]\nformat = \"tar.xz\"\n", 1)
	extraLock   = testLock + `
[[version.prebuilt.extra]]
name   = "ffmpeg"
url    = "https://example.com/ffmpeg.tar.xz"
sha256 = "2222222222222222222222222222222222222222222222222222222222222222"
`
	extraUpstream = testUpstream + `
[prebuilt.extra.ffmpeg]
from     = "github-release"
repo     = "jellyfin/jellyfin-ffmpeg"
match    = '^v(\d+\.\d+\.\d+-\d+)$'
wait     = "12h"
amd64    = "https://github.com/jellyfin/jellyfin-ffmpeg/releases/download/{{tag}}/jellyfin-ffmpeg_{{version}}_portable_linux64-gpl.tar.xz"
arm64    = "https://github.com/jellyfin/jellyfin-ffmpeg/releases/download/{{tag}}/jellyfin-ffmpeg_{{version}}_portable_linuxarm64-gpl.tar.xz"
checksum = ["github-digest"]
verify   = "none"
`
)

func parseExtra(t *testing.T, recipeFile, upstreamFile string) (*Upstream, error) {
	t.Helper()

	fsys := fstest.MapFS{
		"recipe.toml":   {Data: []byte(recipeFile)},
		"versions.lock": {Data: []byte(extraLock)},
		File:            {Data: []byte(upstreamFile)},
	}

	if !strings.Contains(recipeFile, "[source.prebuilt.extra.") {
		fsys["versions.lock"] = &fstest.MapFile{Data: []byte(testLock)}
	}

	r, err := recipe.Parse(fsys)
	require.NoError(t, err)

	return Parse(fsys, r)
}

func TestParse_Extra(t *testing.T) {
	u, err := parseExtra(t, extraRecipe, extraUpstream)
	require.NoError(t, err)

	extra := u.Prebuilt.Extra["ffmpeg"]
	require.NotNil(t, extra)

	track := extra.Track()
	assert.Equal(t, "jellyfin/jellyfin-ffmpeg", track.Repo)
	assert.Equal(t, 12*time.Hour, track.WaitOr())
	assert.Equal(t, []string{"v8.1.3-2", "8.1.3-2"}, track.Regexp().FindStringSubmatch("v8.1.3-2"))

	values := Values{Version: "8.1.3-2", Tag: "v8.1.3-2"}
	assert.Equal(t, "https://github.com/jellyfin/jellyfin-ffmpeg/releases/download/v8.1.3-2/jellyfin-ffmpeg_8.1.3-2_portable_linuxarm64-gpl.tar.xz", Expand(extra.Prebuilt().URL("arm64"), values))
	assert.Equal(t, []string{ChecksumGitHubDigest}, extra.Prebuilt().Checksum)
}

func TestParse_Extra_Invalid(t *testing.T) {
	tests := []struct {
		name         string
		recipeFile   string
		upstreamFile string
		want         string
	}{
		{"missing", extraRecipe, testUpstream, "no [prebuilt.extra.ffmpeg], and source.prebuilt names it"},
		{"not_in_recipe", testRecipe, extraUpstream, "extra ffmpeg is not one source.prebuilt names"},
		{"named_group", extraRecipe, strings.Replace(extraUpstream, `'^v(\d+\.\d+\.\d+-\d+)$'`, `'^v(\d+\.\d+\.\d+)-(?P<lib>\d+\.\d+)$'`, 1), "an extra follows no variant"},
		{"no_url", extraRecipe, strings.Replace(extraUpstream, "arm64    = \"https://github.com/jellyfin", "# arm64 = \"", 1), "extra ffmpeg: no URL for arm64"},
		{"digest_of_tags", extraRecipe, strings.Replace(extraUpstream, "from     = \"github-release\"\nrepo     = \"jellyfin", "from     = \"github-tag\"\nrepo     = \"jellyfin", 1), "extra ffmpeg: checksum github-digest is of a release's assets"},
		{"no_verify", extraRecipe, strings.Replace(extraUpstream, "verify   = \"none\"\n", "", 1), "extra ffmpeg: no verify"},
		{"match", extraRecipe, strings.Replace(extraUpstream, `'^v(\d+\.\d+\.\d+-\d+)$'`, `'v(\d+)'`, 1), "extra ffmpeg: match 'v(\\d+)' has to hold a whole tag"},
		{"unknown_key", extraRecipe, strings.Replace(extraUpstream, "verify   = \"none\"\n", "verify   = \"none\"\nkeep     = 2\n", 1), "unknown key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseExtra(t, tt.recipeFile, tt.upstreamFile)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}
