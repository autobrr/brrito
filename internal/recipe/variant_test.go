package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testVariantRecipe = `schema      = 1
name        = "torrent"
description = "A torrent client built against two libtorrent lines"

[inputs.port]
type    = "port"
default = 8080

[variants.libtorrent]
description = "libtorrent line the client is built against"
values      = ["1.2", "2.1"]
default     = "2.1"

[source]
default = "prebuilt"

[source.prebuilt]
format = "binary"
bins   = ["torrent"]

[[file]]
path     = "{{config_dir}}/build"
template = "templates/build"
format   = "qt-ini"
mode     = "managed"

[service]
exec = "{{bin}}/torrent --port={{inputs.port}}"
`

const testVariantLock = `schema = 1

[[version]]
version = "5.3.1"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "2.1" }
url      = "https://example.com/5.3.1_v2.1.3/x86_64-torrent"
sha256   = "afbea1e33bf91e32492a63ed2b193c9c9354b8a96f2a43292b15822ab3c6ee46"

[[version]]
version = "5.3.0"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "2.1" }
url      = "https://example.com/5.3.0_v2.1.3/x86_64-torrent"
sha256   = "df48808e03c401e83e0e92a4960619467450ceb2ac9dcc669f2a1d2944967d41"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "1.2" }
url      = "https://example.com/5.3.0_v1.2.20/x86_64-torrent"
sha256   = "6474a48feaa2827da16f1c53a9903b06b990f49aadb2fa9d662fab572c2a0253"
`

func newVariantFS() map[string]string {
	return map[string]string{
		"recipe.toml":     testVariantRecipe,
		"versions.lock":   testVariantLock,
		"templates/build": "libtorrent {{variants.libtorrent}}\n",
	}
}

func TestParse_Variants(t *testing.T) {
	got, err := Parse(toFS(newVariantFS()))
	require.NoError(t, err)

	// A bare binary has no suffix to check.
	assert.Equal(t, FormatBinary, got.Source.Prebuilt.Format)

	assert.Equal(t, map[string]Variant{
		"libtorrent": {Description: "libtorrent line the client is built against", Values: []string{"1.2", "2.1"}, Default: "2.1"},
	}, got.Variants)

	assert.Equal(t, []string{
		"instance", "owner", "home", "config_dir", "bin", "files", "version",
		"inputs.port", "variants.libtorrent",
	}, got.Variables())

	older, ok := got.Lock.Find("5.3.0")
	require.True(t, ok)

	artifact, ok := older.Artifact("amd64", map[string]string{"libtorrent": "1.2"})
	require.True(t, ok)
	assert.Equal(t, "https://example.com/5.3.0_v1.2.20/x86_64-torrent", artifact.URL)

	_, ok = older.Artifact("arm64", map[string]string{"libtorrent": "1.2"})
	assert.False(t, ok, "no arm64 build")

	_, ok = older.Artifact("amd64", nil)
	assert.False(t, ok, "an artifact is found by all of its variants")
}

// Newest skips a version upstream did not build for the variant asked for.
func TestLock_Newest_Variant(t *testing.T) {
	got, err := Parse(toFS(newVariantFS()))
	require.NoError(t, err)

	newest, ok := got.Lock.Newest(SourcePrebuilt, "amd64", map[string]string{"libtorrent": "2.1"})
	require.True(t, ok)
	assert.Equal(t, "5.3.1", newest.Version)

	newest, ok = got.Lock.Newest(SourcePrebuilt, "amd64", map[string]string{"libtorrent": "1.2"})
	require.True(t, ok)
	assert.Equal(t, "5.3.0", newest.Version)

	_, ok = got.Lock.Newest(SourcePrebuilt, "arm64", map[string]string{"libtorrent": "2.1"})
	assert.False(t, ok)
}

func TestParse_Variants_Errors(t *testing.T) {
	replace := func(file, from, to string) func(t *testing.T, files map[string]string) {
		return func(t *testing.T, files map[string]string) {
			t.Helper()

			require.Contains(t, files[file], from, "the test recipe changed and this case no longer breaks it")

			files[file] = strings.Replace(files[file], from, to, 1)
		}
	}

	tests := []struct {
		name    string
		edit    func(t *testing.T, files map[string]string)
		wantErr string
	}{
		{
			name:    "name_not_lowercase",
			edit:    replace("recipe.toml", `[variants.libtorrent]`, `[variants.LibTorrent]`),
			wantErr: "invalid variant name 'LibTorrent'",
		},
		{
			// --set could not tell the two apart.
			name:    "name_of_an_input",
			edit:    replace("recipe.toml", `[variants.libtorrent]`, `[variants.port]`),
			wantErr: "variant 'port' has the name of an input",
		},
		{
			name:    "no_values",
			edit:    replace("recipe.toml", `values      = ["1.2", "2.1"]`, `values      = []`),
			wantErr: "variant libtorrent: lists no values",
		},
		{
			name:    "value_twice",
			edit:    replace("recipe.toml", `values      = ["1.2", "2.1"]`, `values      = ["1.2", "2.1", "1.2"]`),
			wantErr: "variant libtorrent: value '1.2' is listed twice",
		},
		{
			name:    "value_with_a_space",
			edit:    replace("recipe.toml", `values      = ["1.2", "2.1"]`, `values      = ["1.2", "2.1 beta"]`),
			wantErr: "variant libtorrent: invalid value '2.1 beta'",
		},
		{
			name:    "value_is_a_path",
			edit:    replace("recipe.toml", `values      = ["1.2", "2.1"]`, `values      = ["1.2", "../2.1"]`),
			wantErr: "variant libtorrent: invalid value '../2.1'",
		},
		{
			// An install that sets nothing must not have to ask.
			name:    "no_default",
			edit:    replace("recipe.toml", `default     = "2.1"`, ``),
			wantErr: "variant libtorrent: default '' is not one of the values: 1.2, 2.1",
		},
		{
			name:    "default_not_listed",
			edit:    replace("recipe.toml", `default     = "2.1"`, `default     = "2.0"`),
			wantErr: "variant libtorrent: default '2.0' is not one of the values: 1.2, 2.1",
		},
		{
			name:    "description_on_two_lines",
			edit:    replace("recipe.toml", `description = "libtorrent line the client is built against"`, `description = "libtorrent line\nthe client is built against"`),
			wantErr: "variant libtorrent: description must be one line",
		},
		{
			name:    "unknown_key",
			edit:    replace("recipe.toml", `default     = "2.1"`, "default     = \"2.1\"\nrequired    = true"),
			wantErr: "unknown key",
		},
		{
			name:    "template_with_an_unknown_variant",
			edit:    replace("templates/build", `{{variants.libtorrent}}`, `{{variants.openssl}}`),
			wantErr: "unknown variable 'variants.openssl'",
		},
		{
			name:    "artifact_without_the_variant",
			edit:    replace("versions.lock", `variants = { libtorrent = "1.2" }`, ``),
			wantErr: "version 5.3.0: amd64 artifact: has no value for variant 'libtorrent'",
		},
		{
			name:    "artifact_with_an_unknown_variant",
			edit:    replace("versions.lock", `variants = { libtorrent = "1.2" }`, `variants = { libtorrent = "1.2", openssl = "3" }`),
			wantErr: "version 5.3.0: amd64 libtorrent=1.2 openssl=3 artifact: names variant 'openssl', which the recipe does not declare",
		},
		{
			name:    "artifact_with_an_unlisted_value",
			edit:    replace("versions.lock", `variants = { libtorrent = "1.2" }`, `variants = { libtorrent = "2.0" }`),
			wantErr: "version 5.3.0: amd64 libtorrent=2.0 artifact: has libtorrent '2.0', which is not one of the variant's values: 1.2, 2.1",
		},
		{
			// A value copied wrong: both claim to be the 2.1 build.
			name:    "artifact_twice",
			edit:    replace("versions.lock", `variants = { libtorrent = "1.2" }`, `variants = { libtorrent = "2.1" }`),
			wantErr: "version 5.3.0: the amd64 libtorrent=2.1 artifact is listed twice",
		},
		{
			name:    "artifact_url_names_the_variant",
			edit:    replace("versions.lock", `https://example.com/5.3.0_v1.2.20/x86_64-torrent`, `http://example.com/x86_64-torrent`),
			wantErr: "version 5.3.0: amd64 libtorrent=1.2 url 'http://example.com/x86_64-torrent' is not an https url",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newVariantFS()
			tt.edit(t, files)

			got, err := Parse(toFS(files))
			assert.Nil(t, got)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestFormatVariants(t *testing.T) {
	assert.Empty(t, FormatVariants(nil))
	assert.Equal(t, "libtorrent=2.1", FormatVariants(map[string]string{"libtorrent": "2.1"}))
	assert.Equal(t, "a=1 b=2", FormatVariants(map[string]string{"b": "2", "a": "1"}))
}
