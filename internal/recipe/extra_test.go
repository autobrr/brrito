package recipe

import (
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testFFmpegAMD64 = "https://example.com/jellyfin-ffmpeg_8.1.3-2_portable_linux64-gpl.tar.xz"
	testFFmpegARM64 = "https://example.com/jellyfin-ffmpeg_8.1.3-2_portable_linuxarm64-gpl.tar.xz"
)

// withExtra is the test recipe with an extra download, ffmpeg, which its
// service is told the path of.
func withExtra() map[string]string {
	files := newTestFS()

	files["recipe.toml"] = strings.Replace(files["recipe.toml"], `bins = ["autobrr", "autobrrctl"]
`, `bins = ["autobrr", "autobrrctl"]

[source.prebuilt.extra.ffmpeg]
format = "tar.xz"
`, 1)
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], `exec = "{{bin}}/autobrr --config={{config_dir}}"`,
		`exec = "{{bin}}/autobrr --config={{config_dir}} --ffmpeg={{extra.ffmpeg}}/ffmpeg"`, 1)

	extra := func(url, sha string) string {
		return "\n[[version.prebuilt.extra]]\nname   = \"ffmpeg\"\nurl    = \"" + url + "\"\nsha256 = \"" + sha + "\"\n"
	}

	lock := files["versions.lock"]
	lock = strings.Replace(lock, "sha256 = \"ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420\"\n",
		"sha256 = \"ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420\"\n"+extra(testFFmpegAMD64, strings.Repeat("1", 64)), 1)
	lock = strings.Replace(lock, "sha256 = \"fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481\"\n",
		"sha256 = \"fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481\"\n"+extra(testFFmpegARM64, strings.Repeat("2", 64)), 1)
	lock = strings.Replace(lock, "sha256 = \"0000000000000000000000000000000000000000000000000000000000000000\"\n",
		"sha256 = \"0000000000000000000000000000000000000000000000000000000000000000\"\n"+extra(testFFmpegAMD64, strings.Repeat("3", 64)), 1)
	files["versions.lock"] = lock

	return files
}

func TestParse_Extras(t *testing.T) {
	got, err := Parse(toFS(withExtra()))
	require.NoError(t, err)

	assert.Equal(t, []string{"ffmpeg"}, got.Source.ExtraNames())
	assert.Equal(t, &PrebuiltExtra{Format: FormatTarXz}, got.Source.Prebuilt.Extra["ffmpeg"])
	assert.Contains(t, got.Variables(), "extra.ffmpeg")

	version, ok := got.Lock.Find("1.92.0")
	require.True(t, ok)

	artifact, ok := version.Artifact("arm64", nil)
	require.True(t, ok)

	extra, ok := artifact.FindExtra("ffmpeg")
	require.True(t, ok)
	assert.Equal(t, ArtifactExtra{Name: "ffmpeg", URL: testFFmpegARM64, SHA256: strings.Repeat("2", 64)}, extra)

	// An extra with no format is a tar.gz, as the app's own download is.
	files := withExtra()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "format = \"tar.xz\"\n", "", 1)
	files["versions.lock"] = strings.ReplaceAll(files["versions.lock"], "-gpl.tar.xz", "-gpl.tar.gz")

	got, err = Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, FormatTarGz, got.Source.Prebuilt.Extra["ffmpeg"].Format)

	// A recipe without extras has no variable of one.
	plain, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)
	assert.Empty(t, plain.Source.ExtraNames())
	assert.NotContains(t, strings.Join(plain.Variables(), " "), "extra.")
}

func TestParse_Extras_Errors(t *testing.T) {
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
			name:    "name",
			edit:    replace("recipe.toml", "[source.prebuilt.extra.ffmpeg]", "[source.prebuilt.extra.FFmpeg]"),
			wantErr: "source.prebuilt extra 'FFmpeg' must be named with a lowercase letter",
		},
		{
			name:    "format",
			edit:    replace("recipe.toml", `format = "tar.xz"`, `format = "binary"`),
			wantErr: "source.prebuilt extra ffmpeg format 'binary' is not tar.gz or tar.xz",
		},
		{
			name:    "unknown_variable",
			edit:    replace("recipe.toml", "{{extra.ffmpeg}}", "{{extra.ffprobe}}"),
			wantErr: "unknown variable 'extra.ffprobe'",
		},
		{
			name: "with_a_build",
			edit: replace("recipe.toml", "[source.prebuilt.extra.ffmpeg]", `[source.build]
script   = "build/build.sh"
bins     = ["autobrr"]
builders = ["container"]

[source.build.container]
image = "docker.io/library/alpine:3.23@sha256:`+strings.Repeat("a", 64)+`"

[source.prebuilt.extra.ffmpeg]`),
			wantErr: "source.prebuilt has an extra download, and a build of the recipe would have none",
		},
		{
			name:    "lock_lacks_the_extra",
			edit:    replace("versions.lock", "[[version.prebuilt.extra]]\nname   = \"ffmpeg\"\nurl    = \""+testFFmpegARM64+"\"", "[[version.prebuilt.extra]]\nname   = \"ffprobe\"\nurl    = \""+testFFmpegARM64+"\""),
			wantErr: "version 1.92.0: arm64 artifact has extra 'ffprobe', which source.prebuilt does not name",
		},
		{
			name:    "lock_extra_twice",
			edit:    replace("versions.lock", "\n[[version]]\nversion = \"1.91.0\"", "\n[[version.prebuilt.extra]]\nname   = \"ffmpeg\"\nurl    = \""+testFFmpegARM64+"\"\nsha256 = \""+strings.Repeat("2", 64)+"\"\n\n[[version]]\nversion = \"1.91.0\""),
			wantErr: "version 1.92.0: arm64 artifact lists extra ffmpeg twice",
		},
		{
			name: "lock_without_extra",
			edit: func(_ *testing.T, files map[string]string) {
				files["versions.lock"] = newTestFS()["versions.lock"]
			},
			wantErr: "version 1.92.0: amd64 artifact has no extra ffmpeg, which source.prebuilt names",
		},
		{
			name:    "lock_extra_suffix",
			edit:    replace("versions.lock", testFFmpegARM64, strings.TrimSuffix(testFFmpegARM64, ".xz")),
			wantErr: "version 1.92.0: arm64 artifact: extra ffmpeg url '" + strings.TrimSuffix(testFFmpegARM64, ".xz") + "' is not a .tar.xz, which its format says",
		},
		{
			name:    "lock_extra_http",
			edit:    replace("versions.lock", testFFmpegARM64, strings.Replace(testFFmpegARM64, "https", "http", 1)),
			wantErr: "extra ffmpeg url '" + strings.Replace(testFFmpegARM64, "https", "http", 1) + "' is not an https url",
		},
		{
			name:    "lock_extra_password",
			edit:    replace("versions.lock", testFFmpegARM64, strings.Replace(testFFmpegARM64, "https://", "https://user:secret@", 1)),
			wantErr: "extra ffmpeg url must not hold a user or a password",
		},
		{
			name:    "lock_extra_sha256",
			edit:    replace("versions.lock", strings.Repeat("2", 64), strings.Repeat("2", 63)),
			wantErr: "version 1.92.0: arm64 artifact: extra ffmpeg sha256 must be 64 lowercase hex characters",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := withExtra()
			files["build/build.sh"] = "#!/bin/sh\n"
			tt.edit(t, files)

			got, err := Parse(toFS(files))
			assert.Nil(t, got)
			require.ErrorContains(t, err, tt.wantErr)
			assert.NotContains(t, err.Error(), "secret")
		})
	}
}

// An extra is the download's, which an install from the image does not
// have, so only the service may name one.
func TestParse_Extras_Image(t *testing.T) {
	image := `
[source.image]
image  = "ghcr.io/autobrr/autobrr"
config = "/config"
owner  = "user"
`
	files := withExtra()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "\n[[dir]]", image+"\n[[dir]]", 1)

	_, err := Parse(toFS(files))
	require.NoError(t, err)

	files["recipe.toml"] = strings.Replace(files["recipe.toml"], `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/logs"

[[dir]]
path = "{{config_dir}}/{{extra.ffmpeg}}"`, 1)

	_, err = Parse(toFS(files))
	require.ErrorContains(t, err, "variable 'extra.ffmpeg' is the directory of a download, which an install from the image does not have")
}

func TestLock_Format_Extras(t *testing.T) {
	lock := &Lock{Schema: 1, Versions: []LockVersion{{
		Version: "12.4",
		Prebuilt: []Artifact{{
			Arch:   "amd64",
			URL:    "https://example.com/jellyfin_12.4-amd64.tar.gz",
			SHA256: strings.Repeat("a", 64),
			// Out of order on purpose: the writer sorts them by name.
			Extra: []ArtifactExtra{
				{Name: "web", URL: "https://example.com/web.tar.gz", SHA256: strings.Repeat("c", 64)},
				{Name: "ffmpeg", URL: testFFmpegAMD64, SHA256: strings.Repeat("b", 64)},
			},
		}},
	}}}

	got := lock.Format(nil)

	assert.Equal(t, `schema = 1

[[version]]
version = "12.4"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/jellyfin_12.4-amd64.tar.gz"
sha256 = "`+strings.Repeat("a", 64)+`"

[[version.prebuilt.extra]]
name   = "ffmpeg"
url    = "`+testFFmpegAMD64+`"
sha256 = "`+strings.Repeat("b", 64)+`"

[[version.prebuilt.extra]]
name   = "web"
url    = "https://example.com/web.tar.gz"
sha256 = "`+strings.Repeat("c", 64)+`"
`, string(got))

	// What it writes reads back as the same lock, the extras under their
	// download.
	var back Lock
	require.NoError(t, toml.Unmarshal(got, &back))
	require.Len(t, back.Versions[0].Prebuilt, 1)
	assert.Len(t, back.Versions[0].Prebuilt[0].Extra, 2)
	assert.Equal(t, string(got), string(back.Format(nil)))
}
