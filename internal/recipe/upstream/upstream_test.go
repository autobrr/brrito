package upstream

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRecipe = `schema      = 1
name        = "app"
description = "An app for tests"
homepage    = "https://example.com"

[variants.lib]
values  = ["1.2", "2.1"]
default = "2.1"

[source]
default = "prebuilt"

[source.prebuilt]
format = "binary"
bins   = ["app"]

[source.image]
image  = "ghcr.io/example/app"
config = "/config"
owner  = "user"

[service]
exec = "{{bin}}/app"

[health]
http = "/health"
port = "8080"
`

const testLock = `schema = 1

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch     = "amd64"
variants = { lib = "2.1" }
url      = "https://example.com/amd64"
sha256   = "1111111111111111111111111111111111111111111111111111111111111111"
`

const testUpstream = `schema = 1

[[track]]
from    = "github-release"
repo    = "example/app"
match   = '^release-(\d+\.\d+\.\d+)_v(?P<lib>\d+\.\d+)\.\d+$'
channel = "prerelease"
keep    = 3
wait    = "24h"

[prebuilt]
amd64         = "https://github.com/example/app/releases/download/{{tag}}/x86_64-app"
arm64         = "https://github.com/example/app/releases/download/{{tag}}/aarch64-app"
checksum      = ["file", "github-digest"]
checksum_file = "https://github.com/example/app/releases/download/{{tag}}/checksums.txt"
verify        = "cosign-blob"
signature     = "https://github.com/example/app/releases/download/{{tag}}/checksums.txt.sig"
certificate   = "https://github.com/example/app/releases/download/{{tag}}/checksums.txt.pem"
identity      = "https://github.com/example/app/.github/workflows/release.yml@refs/tags/{{tag}}"
issuer        = "https://token.actions.githubusercontent.com"

[image]
tag             = "{{version}}-lt{{variants.lib}}"
verify          = "cosign"
identity_regexp = '^https://github\.com/example/app/.+$'
issuer          = "https://token.actions.githubusercontent.com"
`

func parse(t *testing.T, recipeFile, upstreamFile string) (*Upstream, error) {
	t.Helper()

	fsys := fstest.MapFS{
		"recipe.toml":   {Data: []byte(recipeFile)},
		"versions.lock": {Data: []byte(testLock)},
		File:            {Data: []byte(upstreamFile)},
	}

	r, err := recipe.Parse(fsys)
	require.NoError(t, err)

	return Parse(fsys, r)
}

func TestParse(t *testing.T) {
	u, err := parse(t, testRecipe, testUpstream)
	require.NoError(t, err)

	require.Len(t, u.Tracks, 1)
	track := &u.Tracks[0]
	assert.Equal(t, 3, track.KeepOr())
	assert.Equal(t, 24*time.Hour, track.WaitOr())
	assert.Equal(t, []string{"lib"}, track.Variants())
	assert.Same(t, u.Prebuilt, u.PrebuiltOf(track))
	assert.Same(t, u.Image, u.ImageOf(track))

	m := track.Regexp().FindStringSubmatch("release-5.3.1_v2.1.3")
	assert.Equal(t, []string{"release-5.3.1_v2.1.3", "5.3.1", "2.1"}, m)

	values := Values{Version: "5.3.1", Tag: "release-5.3.1_v2.1.3", Variants: map[string]string{"lib": "2.1"}}
	assert.Equal(t, "https://github.com/example/app/releases/download/release-5.3.1_v2.1.3/x86_64-app", Expand(u.Prebuilt.URL("amd64"), values))
	assert.Equal(t, "5.3.1-lt2.1", Expand(u.Image.Tag, values))
}

func TestParse_Defaults(t *testing.T) {
	upstreamFile := `schema = 1

[[track]]
from  = "github-tag"
repo  = "example/app"
match = '^v(\d+\.\d+\.\d+)$'

[prebuilt]
amd64    = "https://example.com/{{version}}/amd64"
arm64    = "https://example.com/{{version}}/arm64"
checksum = ["download"]
verify   = "none"

[image]
tag    = "{{version}}"
verify = "none"
`

	u, err := parse(t, testRecipe, upstreamFile)
	require.NoError(t, err)
	assert.Equal(t, DefaultKeep, u.Tracks[0].KeepOr())
	assert.Equal(t, DefaultWait, u.Tracks[0].WaitOr())
	assert.Empty(t, u.Tracks[0].Variants())
}

// A track's own table stands in for the file's.
func TestParse_TrackTables(t *testing.T) {
	upstreamFile := testUpstream + `
[[track]]
from  = "github-release"
repo  = "example/app"
match = '^v(4\.\d+\.\d+)$'

[track.prebuilt]
amd64    = "https://example.com/{{version}}/amd64"
arm64    = "https://example.com/{{version}}/arm64"
checksum = ["download"]
verify   = "none"
`

	u, err := parse(t, testRecipe, upstreamFile)
	require.NoError(t, err)
	require.Len(t, u.Tracks, 2)
	assert.Equal(t, "https://example.com/{{version}}/amd64", u.PrebuiltOf(&u.Tracks[1]).AMD64)
	assert.Same(t, u.Image, u.ImageOf(&u.Tracks[1]))
}

func TestParse_Invalid(t *testing.T) {
	tests := []struct {
		name string
		edit func(s string) string
		want string
	}{
		{"no_track", func(s string) string {
			before, _, _ := strings.Cut(s, "[[track]]")
			_, after, _ := strings.Cut(s, "[prebuilt]")
			return before + "[prebuilt]" + after
		}, "no [[track]]"},
		{"from", func(s string) string { return strings.Replace(s, `"github-release"`, `"servarr"`, 1) }, "unknown from 'servarr'"},
		{"repo", func(s string) string { return strings.Replace(s, `"example/app"`, `"example"`, 1) }, "invalid repo 'example'"},
		{"channel", func(s string) string { return strings.Replace(s, `"prerelease"`, `"beta"`, 1) }, "unknown channel 'beta'"},
		{"keep", func(s string) string { return strings.Replace(s, "keep    = 3", "keep    = 0", 1) }, "keep 0"},
		{"match_anchor", func(s string) string { return strings.Replace(s, `'^release-`, `'release-`, 1) }, "has to hold a whole tag"},
		// Each ^ and $ holds one alternative alone, so 'x/../..' matches.
		{"match_alternation", func(s string) string { return strings.Replace(s, `\.\d+$'`, `\.\d+|x$'`, 1) }, "around every alternative"},
		{"match_multiline", func(s string) string { return strings.Replace(s, `'^release-`, `'(?m)^release-`, 1) }, "has to hold a whole tag"},
		{"identity_regexp_alternation", func(s string) string {
			return strings.Replace(s, `'^https://github\.com/example/app/.+$'`, `'^https://github\.com/example/app/x\.yml|$'`, 1)
		}, "around every alternative"},
		{"prebuilt_unused", func(s string) string {
			return strings.Replace(s, "wait    = \"24h\"\n", "wait    = \"24h\"\n\n[track.prebuilt]\namd64 = \"https://example.com/{{version}}/amd64\"\narm64 = \"https://example.com/{{version}}/arm64\"\nchecksum = [\"download\"]\nverify = \"none\"\n", 1)
		}, "[prebuilt] is of none"},
		{"match_no_group", func(s string) string {
			return strings.Replace(s, `'^release-(\d+\.\d+\.\d+)_v(?P<lib>\d+\.\d+)\.\d+$'`, `'^v1$'`, 1)
		}, "has no group"},
		{"match_named_version", func(s string) string { return strings.Replace(s, `release-(\d`, `release-(?P<lib>\d`, 1) }, "names its first group lib"},
		{"match_unknown_variant", func(s string) string { return strings.Replace(s, "?P<lib>", "?P<qt>", 1) }, "group named qt, which is no variant"},
		{"no_url", func(s string) string { return strings.Replace(s, "arm64         =", "# arm64 =", 1) }, "no URL for arm64"},
		{"http", func(s string) string {
			return strings.Replace(s, `amd64         = "https://`, `amd64         = "http://`, 1)
		}, "is not an https url"},
		{"template", func(s string) string { return strings.Replace(s, "/x86_64-app", "/{{arch}}-app", 1) }, "names {{arch}}"},
		{"template_variant", func(s string) string { return strings.Replace(s, "{{variants.lib}}", "{{variants.qt}}", 1) }, "no such variant"},
		{"checksum", func(s string) string { return strings.Replace(s, `"github-digest"]`, `"md5"]`, 1) }, "unknown checksum 'md5'"},
		{"checksum_twice", func(s string) string { return strings.Replace(s, `"github-digest"]`, `"file"]`, 1) }, "names file twice"},
		{"checksum_file_unnamed", func(s string) string { return strings.Replace(s, `["file", "github-digest"]`, `["github-digest"]`, 1) }, "checksum does not name file"},
		{"verify", func(s string) string { return strings.Replace(s, `"cosign-blob"`, `"gpg"`, 1) }, "unknown verify 'gpg'"},
		{"verify_cosign_download", func(s string) string { return strings.Replace(s, `"cosign-blob"`, `"cosign"`, 1) }, "checks an image"},
		{"signer_both", func(s string) string {
			return strings.Replace(s, "issuer        =", "identity_regexp = '^x$'\nissuer        =", 1)
		}, "and not both"},
		{"signer_none", func(s string) string {
			return strings.Replace(s, `"cosign-blob"`, `"none"`, 1)
		}, "are for verify cosign-blob"},
		{"issuer", func(s string) string {
			return strings.Replace(s, `issuer          = "https://`, `issuer          = "http://`, 1)
		}, "is not an https url"},
		{"image_tag", func(s string) string {
			return strings.Replace(s, `tag             = "{{version}}-lt{{variants.lib}}"`, ``, 1)
		}, "image: no tag"},
		{"no_image", func(s string) string { before, _, _ := strings.Cut(s, "[image]"); return before }, "no [image], and the recipe has an image"},
		{"publish_no_build", func(s string) string {
			return strings.Replace(s, "schema = 1\n", "schema = 1\npublish = { builder = \"container\" }\n", 1)
		}, "the recipe has no [source.build]"},
		{"unknown_key", func(s string) string { return strings.Replace(s, "[image]\n", "[image]\ndigest = \"x\"\n", 1) }, "unknown key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parse(t, testRecipe, tt.edit(testUpstream))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)

			_, ok := errors.AsType[*recipe.FileError](err)
			assert.True(t, ok, "lint reads the file of every error")
		})
	}
}

// A recipe that comes as a package has nothing to follow.
func TestParse_Packaged(t *testing.T) {
	fsys := fstest.MapFS{
		"recipe.toml": {Data: []byte("schema      = 1\nname        = \"web\"\ndescription = \"Web server\"\n\n[source]\ndefault = \"package\"\n\n[source.package]\nname = \"web\"\n")},
		File:          {Data: []byte(testUpstream)},
	}

	r, err := recipe.Parse(fsys)
	require.NoError(t, err)

	_, err = Parse(fsys, r)
	assert.ErrorContains(t, err, "comes as a package")
}
