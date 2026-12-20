package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testImageSource = `
[source.image]
image  = "ghcr.io/autobrr/autobrr"
config = "/config"
owner  = "user"

[source.image.env]
AUTOBRR__HOST = "{{inputs.host}}"
AUTOBRR__PORT = "{{inputs.port}}"
`

	testImageDigest = "sha256:31e3bddf14c9e9ade98610b3f105626dbc67e99b9574e03f3c3866dac01f5fb4"

	testLockImage = `
[[version.image]]
arch   = ["amd64", "arm64"]
image  = "ghcr.io/autobrr/autobrr:v1.92.0"
digest = "` + testImageDigest + `"
`
)

// The marks of the test recipe and its lock that an image goes in after.
const (
	afterPrebuilt    = "bins = [\"autobrr\", \"autobrrctl\"]\n"
	afterNewestBuild = "sha256 = \"fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481\"\n"
)

// newImageFS returns a valid recipe directory of an app that comes as a
// download and as an image. Its newest version has both, and the older one
// the download alone. A test breaks one thing in it.
func newImageFS(t *testing.T) map[string]string {
	t.Helper()

	files := newTestFS()

	require.Contains(t, files["recipe.toml"], afterPrebuilt)
	require.Contains(t, files["versions.lock"], afterNewestBuild)

	files["recipe.toml"] = strings.Replace(files["recipe.toml"], afterPrebuilt, afterPrebuilt+testImageSource, 1)
	files["versions.lock"] = strings.Replace(files["versions.lock"], afterNewestBuild, afterNewestBuild+testLockImage, 1)

	return files
}

const testImageOnlyRecipe = `schema      = 1
name        = "boxed"
description = "An app its project ships as an image alone"

[inputs.port]
type    = "port"
default = 8080

[source]
default = "image"

[source.image]
image  = "registry.example.com:5000/boxed/boxed"
config = "/config"
owner  = "puid"
exec   = ["serve", "--port={{inputs.port}}"]

[source.image.env]
TZ = "Etc/UTC"

[[dir]]
path = "{{config_dir}}"

[[file]]
path     = "{{config_dir}}/config.toml"
template = "templates/config.toml"
mode     = "seed"

[health]
http = "/"
port = "{{inputs.port}}"
`

const testImageOnlyLock = `schema = 1

[[version]]
version = "2.0.0"

[[version.image]]
arch   = ["amd64"]
image  = "registry.example.com:5000/boxed/boxed:2.0.0"
digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

[[version.image]]
arch   = ["arm64"]
image  = "registry.example.com:5000/boxed/boxed:2.0.0-arm64"
digest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
`

// newImageOnlyFS returns a valid recipe directory of an app whose one source
// is an image.
func newImageOnlyFS() map[string]string {
	return map[string]string{
		"recipe.toml":           testImageOnlyRecipe,
		"versions.lock":         testImageOnlyLock,
		"templates/config.toml": "port = {{inputs.port}}\n",
	}
}

func TestParse_Image(t *testing.T) {
	got, err := Parse(toFS(newImageFS(t)))
	require.NoError(t, err)

	assert.False(t, got.Machine())
	assert.Equal(t, []string{SourcePrebuilt, SourceImage}, got.Source.Kinds())
	assert.Equal(t, SourcePrebuilt, got.Source.Default)
	assert.Equal(t, &Image{
		Image:  "ghcr.io/autobrr/autobrr",
		Config: "/config",
		Owner:  ImageOwnerUser,
		Env:    map[string]string{"AUTOBRR__HOST": "{{inputs.host}}", "AUTOBRR__PORT": "{{inputs.port}}"},
	}, got.Source.Image)

	// The image changes nothing about the download beside it.
	assert.Equal(t, &Prebuilt{Format: FormatTarGz, Bins: []string{"autobrr", "autobrrctl"}}, got.Source.Prebuilt)
	assert.Contains(t, got.Variables(), VarBin)

	newest, ok := got.Lock.Find("1.92.0")
	require.True(t, ok)

	for _, arch := range []string{"amd64", "arm64"} {
		image, ok := newest.Image(arch, nil)
		require.True(t, ok, arch)
		assert.Equal(t, "ghcr.io/autobrr/autobrr:v1.92.0", image.Image)
		assert.Equal(t, testImageDigest, image.Digest)
		assert.Equal(t, "ghcr.io/autobrr/autobrr:v1.92.0@"+testImageDigest, image.Pinned())

		_, ok = newest.Artifact(arch, nil)
		assert.True(t, ok, arch)
	}

	older, ok := got.Lock.Find("1.91.0")
	require.True(t, ok)

	_, ok = older.Image("amd64", nil)
	assert.False(t, ok, "the older version was never pinned as an image")
}

func TestParse_Image_Only(t *testing.T) {
	got, err := Parse(toFS(newImageOnlyFS()))
	require.NoError(t, err)

	assert.False(t, got.Machine())
	assert.Equal(t, []string{SourceImage}, got.Source.Kinds())
	assert.Nil(t, got.Source.Prebuilt)
	assert.Nil(t, got.Service)
	assert.Equal(t, &Image{
		Image:  "registry.example.com:5000/boxed/boxed",
		Config: "/config",
		Owner:  ImageOwnerPUID,
		Exec:   []string{"serve", "--port={{inputs.port}}"},
		Env:    map[string]string{"TZ": "Etc/UTC"},
	}, got.Source.Image)

	// It has no download, and so no directory of one.
	assert.Equal(t, []string{"instance", "owner", "home", "config_dir", "version", "inputs.port"}, got.Variables())

	version, ok := got.Lock.Find("2.0.0")
	require.True(t, ok)

	arm, ok := version.Image("arm64", nil)
	require.True(t, ok)
	assert.Equal(t, "registry.example.com:5000/boxed/boxed:2.0.0-arm64", arm.Image)

	// The readers of downloads find none.
	_, ok = got.Lock.Newest(SourcePrebuilt, "amd64", nil)
	assert.False(t, ok)
}

func TestSource_Kinds(t *testing.T) {
	assert.Empty(t, Source{}.Kinds())
	assert.Equal(t, []string{SourcePackage}, Source{Package: &Package{}}.Kinds())
	assert.Equal(t, []string{SourcePrebuilt, SourceImage, SourcePackage}, Source{Prebuilt: &Prebuilt{}, Image: &Image{}, Package: &Package{}}.Kinds())
}

func TestLockVersion_Image_Variants(t *testing.T) {
	version := LockVersion{Images: []LockImage{
		{Arch: []string{"amd64", "arm64"}, Variants: map[string]string{"libtorrent": "2.1"}, Image: "ghcr.io/example/torrent:5.3.1-lt2.1"},
		{Arch: []string{"amd64"}, Variants: map[string]string{"libtorrent": "1.2"}, Image: "ghcr.io/example/torrent:5.3.1-lt1.2"},
	}}

	got, ok := version.Image("arm64", map[string]string{"libtorrent": "2.1"})
	require.True(t, ok)
	assert.Equal(t, "ghcr.io/example/torrent:5.3.1-lt2.1", got.Image)

	got, ok = version.Image("amd64", map[string]string{"libtorrent": "1.2"})
	require.True(t, ok)
	assert.Equal(t, "ghcr.io/example/torrent:5.3.1-lt1.2", got.Image)

	_, ok = version.Image("arm64", map[string]string{"libtorrent": "1.2"})
	assert.False(t, ok, "no arm64 image of that line")

	_, ok = version.Image("amd64", nil)
	assert.False(t, ok, "an image is found by all of its variants")
}

// edit replaces text in one file of a recipe directory, and fails the test
// when the text is not there to replace.
func edit(file, from, to string) func(t *testing.T, files map[string]string) {
	return func(t *testing.T, files map[string]string) {
		t.Helper()

		require.Contains(t, files[file], from, "the test recipe changed and this case no longer changes it")

		files[file] = strings.Replace(files[file], from, to, 1)
	}
}

func TestParse_Image_Accepts(t *testing.T) {
	variantImages := `
[[version.image]]
arch     = ["amd64", "arm64"]
variants = { libtorrent = "2.1" }
image    = "ghcr.io/example/torrent:5.3.1-lt2.1"
digest   = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

[[version.image]]
arch     = ["amd64"]
variants = { libtorrent = "1.2" }
image    = "ghcr.io/example/torrent:5.3.1-lt1.2"
digest   = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
`

	tests := []struct {
		name  string
		files func(t *testing.T) map[string]string
		edits []func(t *testing.T, files map[string]string)
	}{
		{
			name:  "image_by_default",
			edits: []func(*testing.T, map[string]string){edit("recipe.toml", `default = "prebuilt"`, `default = "image"`)},
		},
		{
			name:  "no_env",
			edits: []func(*testing.T, map[string]string){edit("recipe.toml", "\n[source.image.env]\nAUTOBRR__HOST = \"{{inputs.host}}\"\nAUTOBRR__PORT = \"{{inputs.port}}\"\n", "")},
		},
		{
			name:  "exec",
			edits: []func(*testing.T, map[string]string){edit("recipe.toml", `owner  = "user"`, "owner  = \"user\"\nexec   = [\"--config\", \"/config\", \"--port={{inputs.port}}\", \"{{instance}} {{owner}} {{version}}\"]")},
		},
		{
			name:  "entrypoint",
			edits: []func(*testing.T, map[string]string){edit("recipe.toml", `owner  = "user"`, "owner      = \"user\"\nentrypoint = \"/bin/sh\"\nexec       = [\"/config/start.sh\", \"{{inputs.port}}\"]")},
		},
		{
			name: "own_PUID_when_the_image_runs_as_the_owner",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `AUTOBRR__HOST = "{{inputs.host}}"`, `PUID = "0"`),
			},
		},
		{
			name:  "nested_config",
			edits: []func(*testing.T, map[string]string){edit("recipe.toml", `config = "/config"`, `config = "/var/lib/app.d/config_1"`)},
		},
		{
			name: "registry_with_a_port_and_a_deep_path",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `image  = "ghcr.io/autobrr/autobrr"`, `image  = "registry.example.com:5000/a/b_c/d-e.f"`),
				edit("versions.lock", `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`, `image  = "registry.example.com:5000/a/b_c/d-e.f:v1.92.0"`),
			},
		},
		{
			// The bump bot pins an image of a version some time after its
			// download, or the other way around.
			name: "version_with_an_image_alone",
			edits: []func(*testing.T, map[string]string){
				edit("versions.lock", "[[version.prebuilt]]\narch   = \"amd64\"\nurl    = \"https://example.com/autobrr_1.92.0_linux_x86_64.tar.gz\"\nsha256 = \"ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420\"\n\n[[version.prebuilt]]\narch   = \"arm64\"\nurl    = \"https://example.com/autobrr_1.92.0_linux_arm64.tar.gz\"\n"+afterNewestBuild, ""),
			},
		},
		{
			name:  "one_arch",
			edits: []func(*testing.T, map[string]string){edit("versions.lock", `arch   = ["amd64", "arm64"]`, `arch   = ["arm64"]`)},
		},
		{
			name:  "tag_with_every_mark",
			edits: []func(*testing.T, map[string]string){edit("versions.lock", "autobrr:v1.92.0", "autobrr:release-1.92.0_r2.A")},
		},
		{
			name:  "one_image_per_variant",
			files: func(*testing.T) map[string]string { return newVariantFS() },
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "bins   = [\"torrent\"]\n", "bins   = [\"torrent\"]\n\n[source.image]\nimage  = \"ghcr.io/example/torrent\"\nconfig = \"/config\"\nowner  = \"user\"\nexec   = [\"--line={{variants.libtorrent}}\"]\n"),
				edit("versions.lock", "sha256   = \"afbea1e33bf91e32492a63ed2b193c9c9354b8a96f2a43292b15822ab3c6ee46\"\n", "sha256   = \"afbea1e33bf91e32492a63ed2b193c9c9354b8a96f2a43292b15822ab3c6ee46\"\n"+variantImages),
			},
		},
		{
			name:  "image_alone_with_a_route",
			files: func(*testing.T) map[string]string { return newImageOnlyFS() },
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "[health]\n", "[route]\nport = \"{{inputs.port}}\"\n\n[health]\n"),
			},
		},
		{
			name:  "image_alone_with_data",
			files: func(*testing.T) map[string]string { return newImageOnlyFS() },
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "[health]\n", "[data]\nfiles = [\"{{config_dir}}/boxed.db\"]\n\n[health]\n"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newImageFS
			if tt.files != nil {
				files = tt.files
			}

			dir := files(t)
			for _, change := range tt.edits {
				change(t, dir)
			}

			_, err := Parse(toFS(dir))
			assert.NoError(t, err)
		})
	}
}

func TestParse_Image_Errors(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{
			name:    "unknown_key",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\ntag    = \"latest\"",
			wantErr: "could not parse recipe.toml: unknown key",
		},
		{
			name:    "entrypoint_with_arguments",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nentrypoint = \"/bin/sh -c\"",
			wantErr: "source.image entrypoint '/bin/sh -c' must be the absolute path of a program in the image",
		},
		{
			name:    "entrypoint_without_exec",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nentrypoint = \"/bin/sh\"",
			wantErr: "source.image entrypoint '/bin/sh' has no exec to start",
		},
		{
			name:    "entrypoint_relative",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nentrypoint = \"sh\"",
			wantErr: "source.image entrypoint 'sh' must be the absolute path of a program in the image",
		},
		{
			name:    "an_input_named_as_the_data_root",
			from:    "[inputs.host]",
			to:      "[inputs.data_root]\ntype    = \"string\"\ndefault = \"/srv\"\n\n[inputs.host]",
			wantErr: "input 'data_root' has the name of the setting every app from an image takes",
		},
		{
			name:    "default_not_declared",
			from:    `default = "prebuilt"`,
			to:      `default = "package"`,
			wantErr: "source default 'package' is not a kind this recipe declares",
		},
		{
			name:    "no_default",
			from:    "default = \"prebuilt\"\n",
			to:      "",
			wantErr: "source default '' is not a kind this recipe declares",
		},
		{
			name:    "no_image",
			from:    "image  = \"ghcr.io/autobrr/autobrr\"\n",
			to:      "",
			wantErr: "source.image image '' must be a registry's full name and a path in lower case, such as ghcr.io/autobrr/autobrr, with no tag and no digest",
		},
		{
			name:    "image_with_a_tag",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr.io/autobrr/autobrr:latest"`,
			wantErr: "source.image image 'ghcr.io/autobrr/autobrr:latest' must be a registry's full name and a path",
		},
		{
			name:    "image_with_a_digest",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr.io/autobrr/autobrr@` + testImageDigest + `"`,
			wantErr: "must be a registry's full name and a path",
		},
		{
			// Podman would look a short name up in the registries the
			// machine lists, and take the first that has it.
			name:    "image_with_no_registry",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "autobrr/autobrr"`,
			wantErr: "source.image image 'autobrr/autobrr' must be a registry's full name and a path",
		},
		{
			name:    "image_of_a_bare_name",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "autobrr"`,
			wantErr: "must be a registry's full name and a path",
		},
		{
			name:    "image_in_upper_case",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr.io/Autobrr/autobrr"`,
			wantErr: "must be a registry's full name and a path in lower case",
		},
		{
			name:    "image_with_a_scheme",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "docker://ghcr.io/autobrr/autobrr"`,
			wantErr: "must be a registry's full name and a path",
		},
		{
			name:    "image_with_a_variable",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr.io/{{owner}}/autobrr"`,
			wantErr: "must be a registry's full name and a path",
		},
		{
			// The one registry with no dot in its name is a machine's own,
			// which no recipe that ships can pull from.
			name:    "image_on_localhost",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "localhost:5000/autobrr"`,
			wantErr: "must be a registry's full name and a path",
		},
		{
			name:    "image_with_an_empty_label",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr..io/autobrr/autobrr"`,
			wantErr: "must be a registry's full name and a path",
		},
		{
			name:    "image_with_a_label_that_starts_with_a_hyphen",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr.-io/autobrr/autobrr"`,
			wantErr: "must be a registry's full name and a path",
		},
		{
			name:    "image_too_long",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr.io/` + strings.Repeat("a", 250) + `"`,
			wantErr: "must be a registry's full name and a path",
		},
		{
			name:    "image_with_a_port_too_high",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr.io:99999/autobrr/autobrr"`,
			wantErr: "source.image image 'ghcr.io:99999/autobrr/autobrr' names port 99999, which is not a port between 1 and 65535",
		},
		{
			name:    "image_with_port_zero",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "ghcr.io:0/autobrr/autobrr"`,
			wantErr: "names port 0, which is not a port between 1 and 65535",
		},
		{
			// Podman stores it as docker.io/library/nginx, and the lock
			// would name it otherwise.
			name:    "image_of_docker_hubs_library",
			from:    `image  = "ghcr.io/autobrr/autobrr"`,
			to:      `image  = "docker.io/nginx"`,
			wantErr: "source.image image 'docker.io/nginx' is docker.io/library/nginx on Docker Hub: write it out",
		},
		{
			name:    "config_on_a_system_directory",
			from:    `config = "/config"`,
			to:      `config = "/etc"`,
			wantErr: "source.image config '/etc' is a directory every image has files of its own in: name the app's directory below it",
		},
		{
			name:    "config_in_dev",
			from:    `config = "/config"`,
			to:      `config = "/dev/shm"`,
			wantErr: "source.image config '/dev/shm' is in /dev, which the container runtime fills",
		},
		{
			name:    "config_at_proc",
			from:    `config = "/config"`,
			to:      `config = "/proc"`,
			wantErr: "source.image config '/proc' is in /proc, which the container runtime fills",
		},
		{
			name:    "config_too_long",
			from:    `config = "/config"`,
			to:      `config = "/` + strings.Repeat("a", 255) + `"`,
			wantErr: "must be the absolute path",
		},
		{
			name:    "secret_in_an_argument",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"--token={{secrets.token}}\"]\n\n[secrets.token]\nlength = 32",
			wantErr: "source.image exec argument 1: variable 'secrets.token' is a secret, which only the template of a file can hold",
		},
		{
			name:    "package_beside_an_image_alone",
			from:    "[source.prebuilt]\nbins = [\"autobrr\", \"autobrrctl\"]\n",
			to:      "[source.package]\nname = \"autobrr\"\n",
			wantErr: "source declares image and package, and an app from a package has that one source",
		},
		{
			name:    "no_config",
			from:    "config = \"/config\"\n",
			to:      "",
			wantErr: "source.image config '' must be the absolute path the image keeps its config at, such as /config",
		},
		{
			name:    "relative_config",
			from:    `config = "/config"`,
			to:      `config = "config"`,
			wantErr: "source.image config 'config' must be the absolute path",
		},
		{
			name:    "config_at_the_root",
			from:    `config = "/config"`,
			to:      `config = "/"`,
			wantErr: "source.image config '/' must be the absolute path",
		},
		{
			name:    "config_with_dot_dot",
			from:    `config = "/config"`,
			to:      `config = "/config/../etc"`,
			wantErr: "source.image config '/config/../etc' must be the absolute path",
		},
		{
			// A colon parts the fields of a volume, and one here would add
			// options to the mount.
			name:    "config_with_a_colon",
			from:    `config = "/config"`,
			to:      `config = "/config:ro"`,
			wantErr: "source.image config '/config:ro' must be the absolute path",
		},
		{
			name:    "config_with_a_variable",
			from:    `config = "/config"`,
			to:      `config = "/{{instance}}"`,
			wantErr: "must be the absolute path",
		},
		{
			name:    "no_owner",
			from:    "owner  = \"user\"\n",
			to:      "",
			wantErr: "source.image owner '' must be user, for an image that runs as any user, or puid, for one that takes PUID and PGID",
		},
		{
			name:    "unknown_owner",
			from:    `owner  = "user"`,
			to:      `owner  = "root"`,
			wantErr: "source.image owner 'root' must be user",
		},
		{
			name:    "exec_as_one_line",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = \"serve --port=1\"",
			wantErr: "could not parse recipe.toml",
		},
		{
			name:    "empty_argument",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"serve\", \"\"]",
			wantErr: "source.image exec argument 2: is empty",
		},
		{
			name:    "argument_of_two_lines",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"serve\\n--port=1\"]",
			wantErr: "source.image exec argument 1: has a control character, such as a line break or a tab",
		},
		{
			// A NUL ends the line of a unit file where it stands.
			name:    "argument_with_a_nul",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"a\\u0000b\"]",
			wantErr: "source.image exec argument 1: has a control character",
		},
		{
			name:    "argument_with_a_tab",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"a\\tb\"]",
			wantErr: "source.image exec argument 1: has a control character",
		},
		{
			name:    "argument_that_is_a_semicolon",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"echo\", \";\", \"b\"]",
			wantErr: "source.image exec argument 2: is a semicolon on its own, which a unit file cannot pass",
		},
		{
			name:    "argument_with_an_unknown_variable",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"--port={{inputs.nope}}\"]",
			wantErr: "source.image exec argument 1: unknown variable 'inputs.nope'",
		},
		{
			name:    "argument_with_the_bin_dir",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"{{bin}}/autobrr\"]",
			wantErr: "source.image exec argument 1: variable 'bin' is a path on the machine, which the container does not have",
		},
		{
			name:    "argument_with_the_config_dir",
			from:    `owner  = "user"`,
			to:      "owner  = \"user\"\nexec   = [\"serve\", \"--config={{config_dir}}\"]",
			wantErr: "source.image exec argument 2: variable 'config_dir' is a path on the machine, which the container does not have",
		},
		{
			name:    "env_with_an_escape",
			from:    `AUTOBRR__HOST = "{{inputs.host}}"`,
			to:      `AUTOBRR__HOST = "a\u001bb"`,
			wantErr: "source.image env AUTOBRR__HOST: has a control character",
		},
		{
			name:    "env_with_the_home",
			from:    `AUTOBRR__HOST = "{{inputs.host}}"`,
			to:      `HOME = "{{home}}"`,
			wantErr: "source.image env HOME: variable 'home' is a path on the machine, which the container does not have",
		},
		{
			name:    "env_with_a_bad_name",
			from:    `AUTOBRR__HOST = "{{inputs.host}}"`,
			to:      `"AUTOBRR-HOST" = "{{inputs.host}}"`,
			wantErr: "invalid source.image env name 'AUTOBRR-HOST': must be letters, digits and underscores",
		},
		{
			name:    "env_of_two_lines",
			from:    `AUTOBRR__HOST = "{{inputs.host}}"`,
			to:      `AUTOBRR__HOST = "a\nb"`,
			wantErr: "source.image env AUTOBRR__HOST: has a control character, such as a line break or a tab",
		},
		{
			name:    "env_with_an_unknown_variable",
			from:    `AUTOBRR__HOST = "{{inputs.host}}"`,
			to:      `AUTOBRR__HOST = "{{inputs.nope}}"`,
			wantErr: "source.image env AUTOBRR__HOST: unknown variable 'inputs.nope'",
		},
		{
			name:    "package_beside_an_image",
			from:    "[source.image]\n",
			to:      "[source.package]\nname = \"autobrr\"\n\n[source.image]\n",
			wantErr: "source declares prebuilt and image and package, and an app from a package has that one source",
		},
		{
			// The download's own directory is no part of what an install
			// from the image has.
			name:    "path_with_the_bin_dir",
			from:    `path = "{{config_dir}}/logs"`,
			to:      `path = "{{config_dir}}/{{bin}}"`,
			wantErr: "variable 'bin' is the directory of a download, which an install from the image does not have",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newImageFS(t)
			require.Contains(t, files["recipe.toml"], tt.from, "the test recipe changed and this case no longer breaks it")

			files["recipe.toml"] = strings.Replace(files["recipe.toml"], tt.from, tt.to, 1)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// brrito reads a path and the environment of a hook on the machine, for
// every source, and an install from the image has no directory of a download.
func TestParse_Image_SharedText(t *testing.T) {
	const wantErr = "variable 'bin' is the directory of a download, which an install from the image does not have"

	t.Run("file_path", func(t *testing.T) {
		files := newImageFS(t)
		edit("recipe.toml", `path     = "{{config_dir}}/config.toml"`, `path     = "{{config_dir}}/{{bin}}/config.toml"`)(t, files)

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, wantErr)
	})

	t.Run("data_path", func(t *testing.T) {
		files := newImageFS(t)
		files["recipe.toml"] += "\n[data]\nfiles = [\"{{config_dir}}/{{bin}}.db\"]\n"

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, wantErr)
	})

	t.Run("hook_env", func(t *testing.T) {
		files := newImageFS(t)
		files["recipe.toml"] += "\n[hooks.post_install]\nscript = \"hooks/setup.sh\"\n\n[hooks.post_install.env]\nCTL = \"{{bin}}/autobrrctl\"\n"
		files["hooks/setup.sh"] = "#!/bin/bash\n"

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "hook post_install env CTL: "+wantErr)
	})

	// A hook runs on the machine, where the config directory is.
	t.Run("hook_env_with_the_config_dir", func(t *testing.T) {
		files := newImageFS(t)
		files["recipe.toml"] += "\n[hooks.post_install]\nscript = \"hooks/setup.sh\"\n\n[hooks.post_install.env]\nCONFIG = \"{{config_dir}}/config.toml\"\n"
		files["hooks/setup.sh"] = "#!/bin/bash\n"

		_, err := Parse(toFS(files))
		assert.NoError(t, err)
	})
}

// The app reads a file in its container, which has none of the machine's
// paths.
func TestParse_Image_Template(t *testing.T) {
	for _, name := range []string{VarBin, VarConfigDir, VarHome} {
		t.Run(name, func(t *testing.T) {
			files := newImageFS(t)
			files["templates/config.toml"] = "path = \"{{" + name + "}}\"\n"

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, "template templates/config.toml: variable '"+name+"' is a path on the machine, which the container does not have")

			// A recipe with a download alone has every one of them.
			files = newTestFS()
			files["templates/config.toml"] = "path = \"{{" + name + "}}\"\n"

			_, err = Parse(toFS(files))
			assert.NoError(t, err)
		})
	}
}

// A seeded file that uses the route is sent to where the recipe can set it.
func TestParse_Image_SeededRoute(t *testing.T) {
	files := newImageOnlyFS()
	edit("recipe.toml", "[health]\n", "[route]\nport = \"{{inputs.port}}\"\n\n[health]\n")(t, files)
	files["templates/config.toml"] = "base = \"{{base_url}}\"\n"

	_, err := Parse(toFS(files))
	assert.ErrorContains(t, err, "is seeded and uses {{base_url}}, which changes after the file is written: set it in source.image env or in a managed file")
}

// A puid image gets PUID and PGID from brrito, so its recipe sets neither.
func TestParse_Image_PUID(t *testing.T) {
	for _, name := range []string{EnvPUID, EnvPGID} {
		t.Run(name, func(t *testing.T) {
			files := newImageFS(t)
			edit("recipe.toml", `owner  = "user"`, `owner  = "puid"`)(t, files)
			edit("recipe.toml", `AUTOBRR__HOST = "{{inputs.host}}"`, name+` = "1000"`)(t, files)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, "source.image env "+name+" is one brrito sets, from the owner of the instance")
		})
	}
}

func TestParse_Image_OnlyErrors(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{
			name:    "default_of_another_kind",
			from:    `default = "image"`,
			to:      `default = "prebuilt"`,
			wantErr: "source default 'prebuilt' is not a kind this recipe declares",
		},
		{
			name:    "service",
			from:    "[health]\n",
			to:      "[service]\nexec = \"boxed serve\"\n\n[health]\n",
			wantErr: "service runs a program on the machine, and the recipe's one source is an image: give source.image exec and env",
		},
		{
			name:    "apt",
			from:    "[source]\n",
			to:      "[apt]\npackages = [\"libicu-dev\"]\n\n[source]\n",
			wantErr: "apt lists what a program on the machine needs beside it, and the recipe's one source is an image",
		},
		{
			name:    "user",
			from:    "[source]\n",
			to:      "[user]\nname = \"boxed\"\nhome = \"/var/lib/boxed\"\n\n[source]\n",
			wantErr: "source.image does not go with user: an app with no owner runs on the machine itself",
		},
		{
			name:    "bin_dir",
			from:    `path = "{{config_dir}}"`,
			to:      `path = "{{config_dir}}/{{bin}}"`,
			wantErr: "unknown variable 'bin'",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newImageOnlyFS()
			require.Contains(t, files["recipe.toml"], tt.from, "the test recipe changed and this case no longer breaks it")

			files["recipe.toml"] = strings.Replace(files["recipe.toml"], tt.from, tt.to, 1)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestParse_Image_LockErrors(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{
			name:    "unknown_key",
			from:    `arch   = ["amd64", "arm64"]`,
			to:      "arch   = [\"amd64\", \"arm64\"]\ntag    = \"v1.92.0\"",
			wantErr: "could not parse versions.lock: unknown key",
		},
		{
			name:    "arch_as_one_name",
			from:    `arch   = ["amd64", "arm64"]`,
			to:      `arch   = "amd64"`,
			wantErr: "could not parse versions.lock",
		},
		{
			name:    "no_arch",
			from:    "arch   = [\"amd64\", \"arm64\"]\n",
			to:      "",
			wantErr: "versions.lock: version 1.92.0: image 'ghcr.io/autobrr/autobrr:v1.92.0' lists no architecture: must be amd64, arm64 or both",
		},
		{
			name:    "unknown_arch",
			from:    `arch   = ["amd64", "arm64"]`,
			to:      `arch   = ["amd64", "riscv64"]`,
			wantErr: "image 'ghcr.io/autobrr/autobrr:v1.92.0' has unknown architecture 'riscv64': must be amd64 or arm64",
		},
		{
			name:    "arch_twice",
			from:    `arch   = ["amd64", "arm64"]`,
			to:      `arch   = ["amd64", "amd64"]`,
			wantErr: "image 'ghcr.io/autobrr/autobrr:v1.92.0' lists architecture amd64 twice",
		},
		{
			name:    "image_twice",
			from:    testLockImage,
			to:      testLockImage + strings.Replace(testLockImage, `["amd64", "arm64"]`, `["arm64"]`, 1),
			wantErr: "version 1.92.0: the arm64 image is listed twice",
		},
		{
			name:    "variant_of_a_recipe_without_any",
			from:    `arch   = ["amd64", "arm64"]`,
			to:      "arch   = [\"amd64\", \"arm64\"]\nvariants = { libtorrent = \"2.1\" }",
			wantErr: "version 1.92.0: amd64,arm64 libtorrent=2.1 image: names variant 'libtorrent', which the recipe does not declare",
		},
		{
			name:    "no_tag",
			from:    `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`,
			to:      `image  = "ghcr.io/autobrr/autobrr"`,
			wantErr: "amd64,arm64 image 'ghcr.io/autobrr/autobrr' must be ghcr.io/autobrr/autobrr and a tag, such as ghcr.io/autobrr/autobrr:1.0.0, with no digest",
		},
		{
			name:    "no_image",
			from:    "image  = \"ghcr.io/autobrr/autobrr:v1.92.0\"\n",
			to:      "",
			wantErr: "amd64,arm64 image '' must be ghcr.io/autobrr/autobrr and a tag",
		},
		{
			// The recipe names the publisher, and a lock cannot move the
			// app to another.
			name:    "another_repository",
			from:    `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`,
			to:      `image  = "ghcr.io/someone/autobrr:v1.92.0"`,
			wantErr: "amd64,arm64 image 'ghcr.io/someone/autobrr:v1.92.0' must be ghcr.io/autobrr/autobrr and a tag",
		},
		{
			name:    "digest_in_the_image",
			from:    `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`,
			to:      `image  = "ghcr.io/autobrr/autobrr:v1.92.0@` + testImageDigest + `"`,
			wantErr: "must be ghcr.io/autobrr/autobrr and a tag",
		},
		{
			name:    "empty_tag",
			from:    `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`,
			to:      `image  = "ghcr.io/autobrr/autobrr:"`,
			wantErr: "must be ghcr.io/autobrr/autobrr and a tag",
		},
		{
			name:    "tag_with_a_space",
			from:    `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`,
			to:      `image  = "ghcr.io/autobrr/autobrr:v1.92.0 --privileged"`,
			wantErr: "must be ghcr.io/autobrr/autobrr and a tag",
		},
		{
			name:    "tag_of_another_version",
			from:    `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`,
			to:      `image  = "ghcr.io/autobrr/autobrr:v1.91.0"`,
			wantErr: "version 1.92.0: amd64,arm64 image 'ghcr.io/autobrr/autobrr:v1.91.0' has a tag that does not name the version",
		},
		{
			name:    "tag_that_names_no_version",
			from:    `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`,
			to:      `image  = "ghcr.io/autobrr/autobrr:latest"`,
			wantErr: "has a tag that does not name the version",
		},
		{
			name:    "no_digest",
			from:    "digest = \"" + testImageDigest + "\"\n",
			to:      "",
			wantErr: "version 1.92.0: amd64,arm64 image digest must be sha256: and 64 lowercase hex characters",
		},
		{
			name:    "digest_without_its_algorithm",
			from:    testImageDigest,
			to:      strings.TrimPrefix(testImageDigest, "sha256:"),
			wantErr: "image digest must be sha256: and 64 lowercase hex characters",
		},
		{
			name:    "digest_in_upper_case",
			from:    testImageDigest,
			to:      "sha256:" + strings.ToUpper(strings.TrimPrefix(testImageDigest, "sha256:")),
			wantErr: "image digest must be sha256: and 64 lowercase hex characters",
		},
		{
			name:    "short_digest",
			from:    testImageDigest,
			to:      testImageDigest[:len(testImageDigest)-1],
			wantErr: "image digest must be sha256: and 64 lowercase hex characters",
		},
		{
			name:    "version_with_neither",
			from:    afterNewestBuild + testLockImage,
			to:      afterNewestBuild + "\n[[version]]\nversion = \"1.91.5\"\n",
			wantErr: "versions.lock: version 1.91.5 has no prebuilt artifact and no image",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newImageFS(t)
			require.Contains(t, files["versions.lock"], tt.from, "the test lock changed and this case no longer breaks it")

			files["versions.lock"] = strings.Replace(files["versions.lock"], tt.from, tt.to, 1)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// An artifact of a kind the recipe does not declare would never be
// installed, so the lock that lists one is refused.
func TestParse_Image_LockKinds(t *testing.T) {
	t.Run("image_of_a_recipe_without_one", func(t *testing.T) {
		files := newImageFS(t)
		edit("recipe.toml", testImageSource, "")(t, files)

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: version 1.92.0 has an image, and the recipe declares no [source.image]")
	})

	t.Run("download_of_a_recipe_without_one", func(t *testing.T) {
		files := newImageOnlyFS()
		files["versions.lock"] += "\n[[version.prebuilt]]\narch   = \"amd64\"\nurl    = \"https://example.com/boxed.tar.gz\"\nsha256 = \"3333333333333333333333333333333333333333333333333333333333333333\"\n"

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: version 2.0.0 has a prebuilt artifact, and the recipe declares no [source.prebuilt]")
	})

	t.Run("version_without_an_image", func(t *testing.T) {
		files := newImageOnlyFS()
		files["versions.lock"] += "\n[[version]]\nversion = \"1.9.0\"\n"

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: version 1.9.0 has no image")
	})

	// A recipe with a download alone is not told about an image.
	t.Run("version_without_a_download", func(t *testing.T) {
		files := newTestFS()
		files["versions.lock"] += "\n[[version]]\nversion = \"1.90.0\"\n"

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: version 1.90.0 has no prebuilt artifact")
		assert.NotContains(t, err.Error(), "no image")
	})
}

// The last colon of a reference parts the tag from the repository. With a
// registry that names a port and no tag, that colon is the port's.
func TestParse_Image_LockRegistryPort(t *testing.T) {
	files := newImageFS(t)
	edit("recipe.toml", `image  = "ghcr.io/autobrr/autobrr"`, `image  = "registry.example.com:5000/autobrr"`)(t, files)
	edit("versions.lock", `image  = "ghcr.io/autobrr/autobrr:v1.92.0"`, `image  = "registry.example.com:5000/autobrr"`)(t, files)

	_, err := Parse(toFS(files))
	assert.ErrorContains(t, err, "image 'registry.example.com:5000/autobrr' must be registry.example.com:5000/autobrr and a tag")
}

// A plain install takes the recipe's default source, so the lock has to
// hold one version of it at least.
func TestParse_Image_LockDefault(t *testing.T) {
	const builds = "[[version.prebuilt]]\narch   = \"amd64\"\nurl    = \"https://example.com/autobrr_1.92.0_linux_x86_64.tar.gz\"\nsha256 = \"ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420\"\n\n[[version.prebuilt]]\narch   = \"arm64\"\nurl    = \"https://example.com/autobrr_1.92.0_linux_arm64.tar.gz\"\n" + afterNewestBuild

	t.Run("no_download", func(t *testing.T) {
		files := newImageFS(t)
		edit("versions.lock", builds, "")(t, files)

		// The older version goes too, which has the one download left.
		older := strings.Index(files["versions.lock"], "[[version]]\nversion = \"1.91.0\"")
		require.Positive(t, older)
		files["versions.lock"] = files["versions.lock"][:older]

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: no version has a prebuilt artifact, and prebuilt is the recipe's default source")

		edit("recipe.toml", `default = "prebuilt"`, `default = "image"`)(t, files)

		_, err = Parse(toFS(files))
		assert.NoError(t, err)
	})

	t.Run("no_image", func(t *testing.T) {
		files := newImageFS(t)
		edit("recipe.toml", `default = "prebuilt"`, `default = "image"`)(t, files)
		edit("versions.lock", testLockImage, "")(t, files)

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: no version has an image, and image is the recipe's default source")
	})
}

// The lock's readers go by a kind of source: the newest version of an image
// is the newest that has one, whatever downloads the versions beside it have.
func TestLock_Newest_Kinds(t *testing.T) {
	files := newImageFS(t)

	// A version newer than any image, with a download alone.
	files["versions.lock"] = strings.Replace(files["versions.lock"], "[[version]]", `[[version]]
version = "1.93.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://github.com/autobrr/autobrr/releases/download/v1.93.0/autobrr_1.93.0_linux_x86_64.tar.gz"
sha256 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

[[version]]`, 1)

	got, err := Parse(toFS(files))
	require.NoError(t, err)

	download, ok := got.Lock.Newest(SourcePrebuilt, "amd64", nil)
	require.True(t, ok)
	assert.Equal(t, "1.93.0", download.Version)

	image, ok := got.Lock.Newest(SourceImage, "amd64", nil)
	require.True(t, ok)
	assert.Equal(t, "1.92.0", image.Version)

	assert.True(t, image.Has(SourceImage, "arm64", nil))
	assert.True(t, image.Has(SourcePrebuilt, "amd64", nil))
	assert.False(t, download.Has(SourceImage, "amd64", nil))
	assert.False(t, image.Has(SourcePackage, "amd64", nil))
	assert.False(t, image.Has(SourceImage, "riscv64", nil))

	_, ok = got.Lock.NewestWithin("1.93", SourceImage, "amd64", nil)
	assert.False(t, ok)

	within, ok := got.Lock.NewestWithin("1", SourceImage, "amd64", nil)
	require.True(t, ok)
	assert.Equal(t, "1.92.0", within.Version)

	_, ok = got.Lock.Newest(SourcePackage, "amd64", nil)
	assert.False(t, ok)
}

// An instance from an image cannot run without what runs a container, which
// no recipe has to say. One from a download of the same recipe can.
func TestRecipe_RequiresFor(t *testing.T) {
	got, err := Parse(toFS(newImageFS(t)))
	require.NoError(t, err)

	assert.Empty(t, got.RequiresFor(SourcePrebuilt))
	assert.Empty(t, got.RequiresFor(""), "no kind is the default, which is the download")
	assert.Equal(t, []string{CapabilityContainerRuntime}, got.RequiresFor(SourceImage))
	assert.Equal(t, []string{CapabilityContainerRuntime}, got.Needs(SourceImage))
	assert.Empty(t, got.Requires, "the recipe's own list is left as it is")

	only, err := Parse(toFS(newImageOnlyFS()))
	require.NoError(t, err)
	assert.Equal(t, []string{CapabilityContainerRuntime}, only.RequiresFor(""))

	// A recipe that names it is not given it twice.
	files := withCapabilities(t, `requires = ["container-runtime"]`)
	named, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, []string{CapabilityContainerRuntime}, named.RequiresFor(SourceImage))
}

// The data root is the one path of the machine's a container has, at the
// same place. What the container starts with can name it, and nothing else:
// a file or a hook is the same for an instance that has no container.
func TestParse_Image_DataRoot(t *testing.T) {
	files := newImageFS(t)
	edit("recipe.toml", `AUTOBRR__HOST = "{{inputs.host}}"`, "AUTOBRR__HOST = \"{{inputs.host}}\"\nHOME = \"{{data_root}}\"")(t, files)
	edit("recipe.toml", `owner  = "user"`, "owner  = \"user\"\nexec   = [\"--downloads={{data_root}}/Downloads\"]")(t, files)

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, "{{data_root}}", got.Source.Image.Env["HOME"])
	assert.NotContains(t, got.Variables(), VarDataRoot)

	for name, change := range map[string]func(t *testing.T, files map[string]string){
		"service": edit("recipe.toml", `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr --config={{data_root}}"`),
		"path":    edit("recipe.toml", `path     = "{{config_dir}}/config.toml"`, `path     = "{{config_dir}}/{{data_root}}/config.toml"`),
		"template": func(_ *testing.T, files map[string]string) {
			files["templates/config.toml"] = "path = \"{{data_root}}\"\n"
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := newImageFS(t)
			change(t, files)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, "unknown variable 'data_root'")
		})
	}
}

// An app that is told where its config is can have the directory at the
// path it has on the machine, and what the container starts with can then
// name it.
func TestParse_Image_ConfigAtItsPath(t *testing.T) {
	files := newImageFS(t)
	edit("recipe.toml", `config = "/config"`, `config = "{{config_dir}}"`)(t, files)
	edit("recipe.toml", `owner  = "user"`, "owner  = \"user\"\nexec   = [\"--config={{config_dir}}\"]")(t, files)
	edit("recipe.toml", `AUTOBRR__HOST = "{{inputs.host}}"`, "AUTOBRR__HOST = \"{{inputs.host}}\"\nXDG_CONFIG_HOME = \"{{config_dir}}\"")(t, files)
	files["templates/config.toml"] = "logPath = \"{{config_dir}}/logs\"\n"

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.True(t, got.Source.Image.AtItsPath())
	assert.Equal(t, "/home/seed/.config/autobrr", got.Source.Image.Mount("/home/seed/.config/autobrr"))

	// The owner's home and the directory of a download are still the
	// machine's alone.
	edit("recipe.toml", `XDG_CONFIG_HOME = "{{config_dir}}"`, `HOME = "{{home}}"`)(t, files)

	_, err = Parse(toFS(files))
	require.ErrorContains(t, err, "source.image env HOME: variable 'home' is a path on the machine, which the container does not have")

	// Any other template is no path the image has.
	files = newImageFS(t)
	edit("recipe.toml", `config = "/config"`, `config = "{{home}}/.config"`)(t, files)

	_, err = Parse(toFS(files))
	require.ErrorContains(t, err, "source.image config '{{home}}/.config' must be the absolute path the image keeps its config at, such as /config, or {{config_dir}} for the path the directory has on the machine")

	plain, err := Parse(toFS(newImageFS(t)))
	require.NoError(t, err)
	assert.False(t, plain.Source.Image.AtItsPath())
	assert.Equal(t, "/config", plain.Source.Image.Mount("/home/seed/.config/autobrr"))
}

func TestRecipe_RanFrom(t *testing.T) {
	both := &Recipe{Source: Source{Default: SourceImage, Prebuilt: &Prebuilt{}, Image: &Image{}}}
	boxed := &Recipe{Source: Source{Default: SourceImage, Image: &Image{}}}
	nginx := &Recipe{Source: Source{Default: SourcePackage, Package: &Package{Name: "nginx"}}}

	assert.Equal(t, SourceImage, both.RanFrom(SourceImage))
	assert.Equal(t, SourcePrebuilt, both.RanFrom(SourcePrebuilt))

	// State from before brrito ran containers records no kind, and is of
	// the download whatever the default has become since.
	assert.Equal(t, SourcePrebuilt, both.RanFrom(""))
	assert.Equal(t, SourceImage, boxed.RanFrom(""))
	assert.Equal(t, SourcePackage, nginx.RanFrom(""))

	for _, kind := range []string{SourcePrebuilt, SourceImage, SourcePackage} {
		assert.Contains(t, Sources(), kind)
	}
}

func TestCheckMount(t *testing.T) {
	const wantErr = "must be an absolute path of letters, digits, dots, underscores and hyphens, with no '..' in it and no slash at its end"

	for _, dir := range []string{"/home/ze0s", "/mnt/media.2/tv_shows-4k", "/" + strings.Repeat("a", 254)} {
		require.NoError(t, CheckMount(dir), dir)
	}

	for _, dir := range []string{
		"", "/", "media", "/mnt/media/", "/mnt//media", "/mnt/../etc", "/mnt/./media", "/mnt/media:ro",
		"/mnt/my media", "/mnt/100%", "/mnt/$HOME", "/" + strings.Repeat("a", 255),
	} {
		require.EqualError(t, CheckMount(dir), wantErr, dir)
	}

	require.EqualError(t, CheckMount("/etc"), "is a directory every image has files of its own in")
	require.EqualError(t, CheckMount("/sys/fs"), "is in /sys, which the container runtime fills")
}
