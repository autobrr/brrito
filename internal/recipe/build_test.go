package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testBuildRecipe = `schema      = 1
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
bins   = ["torrent-nox"]

[source.build]
script   = "build/build.sh"
patches  = ["build/patches/libtorrent/010-fix.patch", "build/patches/torrent/010-version.patch", "build/patches/torrent/020-racing.patch"]
bins     = ["bin/torrent-nox"]
builders = ["container", "host"]

[source.build.container]
image    = "docker.io/library/alpine:3.23@sha256:1111111111111111111111111111111111111111111111111111111111111111"
packages = ["build-base", "cmake", "linux-headers", "g++"]

[source.build.host]
packages = ["build-essential", "cmake", "qt6-base-dev"]
runtime  = ["libqt6network6"]

[source.build.host.unsupported]
debian-12                     = "it ships Qt 6.4, and the client needs Qt 6.6"
"ubuntu-22.04"                = "it ships Qt 6.2, and the client needs Qt 6.6"
"ubuntu-26.04 libtorrent=1.2" = "its Boost 1.90 cannot build libtorrent 1.2"

[service]
exec = "{{bin}}/torrent-nox --port={{inputs.port}}"
`

const testBuildLock = `schema = 1

[[version]]
version = "5.3.1"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "2.1" }
url      = "https://example.com/5.3.1_v2.1.3/x86_64-torrent-nox"
sha256   = "afbea1e33bf91e32492a63ed2b193c9c9354b8a96f2a43292b15822ab3c6ee46"

[[version.build]]
variants = { libtorrent = "2.1" }

[[version.build.source]]
name   = "torrent"
url    = "https://github.com/example/torrent/archive/refs/tags/release-5.3.1.tar.gz"
sha256 = "5b97c28f890a86788288cbcdf2b1f587e4804c8383f97e0f7aa8c5f2f4e2af68"

[[version.build.source]]
name   = "libtorrent"
url    = "https://github.com/arvidn/libtorrent/releases/download/v2.1.3/libtorrent-rasterbar-2.1.3.tar.gz"
sha256 = "de05681acc564651211b4351af7d633a7a225587f0604611d657729dec299ae6"

[[version.build.source]]
name    = "qtbase"
url     = "https://download.qt.io/archive/qt/6.10/6.10.2/submodules/qtbase-everywhere-src-6.10.2.tar.xz"
sha256  = "1111111111111111111111111111111111111111111111111111111111111111"
builder = "container"

[[version.build]]
variants = { libtorrent = "1.2" }

[[version.build.source]]
name   = "torrent"
url    = "https://github.com/example/torrent/archive/refs/tags/release-5.3.1.tar.gz"
sha256 = "5b97c28f890a86788288cbcdf2b1f587e4804c8383f97e0f7aa8c5f2f4e2af68"

[[version.build.source]]
name   = "libtorrent"
url    = "https://github.com/arvidn/libtorrent/releases/download/v1.2.20/libtorrent-rasterbar-1.2.20.tar.bz2"
sha256 = "2222222222222222222222222222222222222222222222222222222222222222"

[[version]]
version = "5.3.0"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "2.1" }
url      = "https://example.com/5.3.0_v2.1.3/x86_64-torrent-nox"
sha256   = "df48808e03c401e83e0e92a4960619467450ceb2ac9dcc669f2a1d2944967d41"
`

const testBuildScript = `#!/bin/sh
cmake -S "$BRRITO_SRC_TORRENT" -B build -DCMAKE_INSTALL_PREFIX="$BRRITO_OUT"
cmake --build build --parallel "$BRRITO_JOBS"
cmake --install build --strip
`

// testBuildPatches is the line of the test recipe that lists its patches.
const testBuildPatches = `patches  = ["build/patches/libtorrent/010-fix.patch", "build/patches/torrent/010-version.patch", "build/patches/torrent/020-racing.patch"]`

// testPatch is a patch as diff -u writes one.
const testPatch = `--- a/src/app/main.cpp
+++ b/src/app/main.cpp
@@ -130,7 +130,7 @@
 int main(int argc, char *argv[])
 {
-    const QString version = QStringLiteral(TORRENT_VERSION);
+    const QString version = QStringLiteral(TORRENT_VERSION " (patched)");
     return run(version);
 }
`

// newBuildFS returns a valid recipe directory of an app that comes as a
// download and as a build. Its newest version has a build of both variant
// values, and the older one the download alone. A test breaks one thing in
// it.
func newBuildFS() map[string]string {
	return map[string]string{
		"recipe.toml":                             testBuildRecipe,
		"versions.lock":                           testBuildLock,
		"build/build.sh":                          testBuildScript,
		"build/patches/libtorrent/010-fix.patch":  testPatch,
		"build/patches/torrent/010-version.patch": testPatch,
		"build/patches/torrent/020-racing.patch":  "From 1234 Mon Sep 17 00:00:00 2001\nSubject: racing\n\n" + testPatch,
	}
}

const testBuildOnlyRecipe = `schema      = 1
name        = "rtorrent"
description = "A torrent client brrito compiles"

[source]
default = "build"

[source.build]
script   = "build/build.sh"
bins     = ["bin/rtorrent"]
builders = ["host"]

[source.build.host]
packages = ["build-essential", "libcurl4-openssl-dev"]

[service]
exec = "{{bin}}/rtorrent -n"
`

const testBuildOnlyLock = `schema = 1

[[version]]
version = "0.16.29"

[[version.build]]

[[version.build.source]]
name   = "rtorrent"
url    = "https://github.com/rakshasa/rtorrent/releases/download/v0.16.29/rtorrent-0.16.29.tar.gz"
sha256 = "3333333333333333333333333333333333333333333333333333333333333333"
`

// newBuildOnlyFS returns a valid recipe directory of an app whose one source
// is a build, with no variants and no patches.
func newBuildOnlyFS() map[string]string {
	return map[string]string{
		"recipe.toml":    testBuildOnlyRecipe,
		"versions.lock":  testBuildOnlyLock,
		"build/build.sh": "#!/bin/sh\nmake install PREFIX=\"$BRRITO_OUT\"\n",
	}
}

func TestParse_Build(t *testing.T) {
	got, err := Parse(toFS(newBuildFS()))
	require.NoError(t, err)

	assert.False(t, got.Machine())
	assert.Equal(t, []string{SourcePrebuilt, SourceBuild}, got.Source.Kinds())
	assert.Contains(t, got.Variables(), VarBin)

	build := got.Source.Build
	require.NotNil(t, build)
	assert.Equal(t, "build/build.sh", build.Script)
	assert.Equal(t, []string{"bin/torrent-nox"}, build.Bins)
	assert.Equal(t, []string{BuilderContainer, BuilderHost}, build.Builders)
	assert.Equal(t, "docker.io/library/alpine:3.23@sha256:1111111111111111111111111111111111111111111111111111111111111111", build.Container.Image)

	// The script and the patches are loaded with the recipe, so a build
	// needs nothing but the binary and the lock.
	assert.Equal(t, testBuildScript, got.Scripts["build/build.sh"])
	assert.Len(t, got.Patches, 3)
	assert.Equal(t, testPatch, got.Patches["build/patches/torrent/010-version.patch"])

	newest, ok := got.Lock.Find("5.3.1")
	require.True(t, ok)

	modern, ok := newest.Build(map[string]string{"libtorrent": "2.1"})
	require.True(t, ok)
	assert.Len(t, modern.Sources, 3)
	assert.Equal(t, []string{"torrent", "libtorrent"}, sourceNames(modern.SourcesFor(BuilderHost)))
	assert.Equal(t, []string{"torrent", "libtorrent", "qtbase"}, sourceNames(modern.SourcesFor(BuilderContainer)))

	// A source is the same tarball on every architecture.
	for _, arch := range []string{"amd64", "arm64"} {
		assert.True(t, newest.Has(SourceBuild, arch, map[string]string{"libtorrent": "1.2"}), arch)
	}

	assert.False(t, newest.Has(SourceBuild, "riscv64", map[string]string{"libtorrent": "2.1"}))
	assert.False(t, newest.Has(SourceBuild, "amd64", nil), "a build is found by all of its variants")

	older, ok := got.Lock.Find("5.3.0")
	require.True(t, ok)
	assert.False(t, older.Has(SourceBuild, "amd64", map[string]string{"libtorrent": "2.1"}))

	// The newest version of a build is the newest that has one.
	newestBuild, ok := got.Lock.Newest(SourceBuild, "arm64", map[string]string{"libtorrent": "2.1"})
	require.True(t, ok)
	assert.Equal(t, "5.3.1", newestBuild.Version)
}

func sourceNames(sources []BuildSource) []string {
	names := make([]string, 0, len(sources))
	for _, s := range sources {
		names = append(names, s.Name)
	}

	return names
}

func TestParse_Build_Only(t *testing.T) {
	got, err := Parse(toFS(newBuildOnlyFS()))
	require.NoError(t, err)

	assert.Equal(t, []string{SourceBuild}, got.Source.Kinds())
	assert.Equal(t, SourceBuild, got.RanFrom(""))
	assert.Empty(t, got.Patches)
	assert.Nil(t, got.Source.Build.Container)

	newest, ok := got.Lock.Newest(SourceBuild, "amd64", nil)
	require.True(t, ok)
	assert.Equal(t, "0.16.29", newest.Version)
}

func TestSource_Kinds_Build(t *testing.T) {
	assert.Equal(t, []string{SourcePrebuilt, SourceImage, SourceBuild, SourcePackage}, Source{Prebuilt: &Prebuilt{}, Image: &Image{}, Build: &Build{}, Package: &Package{}}.Kinds())
	assert.Contains(t, Sources(), SourceBuild)
}

func TestBuildHost_UnsupportedFor(t *testing.T) {
	got, err := Parse(toFS(newBuildFS()))
	require.NoError(t, err)

	host := got.Source.Build.Host

	reason, ok := host.UnsupportedFor("debian-12", map[string]string{"libtorrent": "2.1"})
	assert.True(t, ok)
	assert.Equal(t, "it ships Qt 6.4, and the client needs Qt 6.6", reason)

	reason, ok = host.UnsupportedFor("ubuntu-26.04", map[string]string{"libtorrent": "1.2"})
	assert.True(t, ok)
	assert.Equal(t, "its Boost 1.90 cannot build libtorrent 1.2", reason)

	_, ok = host.UnsupportedFor("ubuntu-26.04", map[string]string{"libtorrent": "2.1"})
	assert.False(t, ok)

	_, ok = host.UnsupportedFor("debian-13", map[string]string{"libtorrent": "1.2"})
	assert.False(t, ok)

	// A release the table does not name, or one brrito cannot read.
	_, ok = host.UnsupportedFor("", map[string]string{"libtorrent": "1.2"})
	assert.False(t, ok)
}

func TestBuildHost_PackagesFor(t *testing.T) {
	host := &BuildHost{
		Packages: []string{"build-essential"},
		Runtime:  []string{"libssl3"},
		Release: map[string]BuildHostRelease{
			"ubuntu-24.04": {Packages: []string{"qt6-base-dev"}, Runtime: []string{"libssl3t64"}},
		},
	}

	packages, err := host.PackagesFor("ubuntu-24.04")
	require.NoError(t, err)
	assert.Equal(t, []string{"build-essential", "qt6-base-dev"}, packages)

	runtime, err := host.RuntimeFor("ubuntu-24.04")
	require.NoError(t, err)
	assert.Equal(t, []string{"libssl3", "libssl3t64"}, runtime)

	// A release the table does not name has no packages to give, as a newer
	// release brrito does not know yet, or one it cannot read.
	for _, release := range []string{"debian-13", "debian-14", ""} {
		_, err = host.PackagesFor(release)
		require.EqualError(t, err, "the host build's packages are listed for ubuntu-24.04, and not for this machine's release "+release)

		_, err = host.RuntimeFor(release)
		require.Error(t, err)
	}

	// With no table, every release gets the same.
	host.Release = nil

	packages, err = host.PackagesFor("debian-14")
	require.NoError(t, err)
	assert.Equal(t, []string{"build-essential"}, packages)
}

func TestBuildSource_Compression(t *testing.T) {
	tests := map[string]string{
		"https://example.com/a-1.0.tar.gz":            "gz",
		"https://example.com/a-1.0.tar.xz":            "xz",
		"https://example.com/a-1.0.tar.bz2":           "bz2",
		"https://example.com/a-1.0.tar.xz?download=1": "xz",
		"https://example.com/a-1.0.tar.xz#a.tar.gz":   "xz",
		"https://example.com/a-1.0.zip":               "",
	}
	for url, want := range tests {
		assert.Equal(t, want, BuildSource{URL: url}.Compression(), url)
	}
}

func TestBuildSource_File(t *testing.T) {
	tests := map[string]string{
		"https://example.com/a-1.0.tar.gz":                                "",
		"https://example.com/p/a-1.0-py3-none-any.whl":                    "a-1.0-py3-none-any.whl",
		"https://example.com/p/a-1.0-py3-none-any.whl?download=1":         "a-1.0-py3-none-any.whl",
		"https://example.com/download?file=a-1.0-py3-none-any.whl":        "",
		"https://example.com/p/a-1.0-cp313-cp313-manylinux_2_17_i686.whl": "a-1.0-cp313-cp313-manylinux_2_17_i686.whl",
	}
	for url, want := range tests {
		assert.Equal(t, want, BuildSource{URL: url}.File(), url)
	}
}

func TestParse_Build_Accepts(t *testing.T) {
	everyRelease := `
[source.build.host.release.debian-13]
packages = ["libboost-dev"]

[source.build.host.release."ubuntu-24.04"]
runtime = ["libqt6network6t64"]

[source.build.host.release."ubuntu-26.04"]
`

	tests := []struct {
		name  string
		files func() map[string]string
		edits []func(t *testing.T, files map[string]string)
	}{
		{
			name:  "build_by_default",
			edits: []func(*testing.T, map[string]string){edit("recipe.toml", `default = "prebuilt"`, `default = "build"`)},
		},
		{
			name:  "no_patches",
			edits: []func(*testing.T, map[string]string){setPatches("")},
		},
		{
			name: "container_alone",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `builders = ["container", "host"]`, `builders = ["container"]`),
				removeTable("[source.build.host.unsupported]"),
				removeTable("[source.build.host]"),
			},
		},
		{
			name: "host_first",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `builders = ["container", "host"]`, `builders = ["host", "container"]`),
			},
		},
		{
			name: "container_without_packages",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "packages = [\"build-base\", \"cmake\", \"linux-headers\", \"g++\"]\n", ""),
			},
		},
		{
			name: "builder_image_on_a_registry_with_a_port",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `image    = "docker.io/library/alpine:3.23@`, `image    = "registry.example.com:5000/builders/alpine:3.23-r1@`),
			},
		},
		{
			name:  "packages_per_release",
			edits: []func(*testing.T, map[string]string){edit("recipe.toml", "\n[service]\n", everyRelease+"\n[service]\n")},
		},
		{
			name: "every_source_for_both_builders",
			edits: []func(*testing.T, map[string]string){
				edit("versions.lock", "builder = \"container\"\n", ""),
			},
		},
		{
			name: "a_source_for_each_builder",
			edits: []func(*testing.T, map[string]string){
				edit("versions.lock", "name   = \"libtorrent\"\nurl    = \"https://github.com/arvidn/libtorrent/releases/download/v1.2.20/libtorrent-rasterbar-1.2.20.tar.bz2\"\nsha256 = \"2222222222222222222222222222222222222222222222222222222222222222\"\n", "name    = \"libtorrent\"\nurl     = \"https://github.com/arvidn/libtorrent/releases/download/v1.2.20/libtorrent-rasterbar-1.2.20.tar.bz2\"\nsha256  = \"2222222222222222222222222222222222222222222222222222222222222222\"\nbuilder = \"host\"\n"),
			},
		},
		{
			// A version can have a build of one variant value and a
			// download of another, as upstream builds what it builds.
			name: "a_build_of_one_variant",
			edits: []func(*testing.T, map[string]string){
				cutFrom("versions.lock", "[[version.build]]\nvariants = { libtorrent = \"1.2\" }", "[[version]]\nversion = \"5.3.0\""),
			},
		},
		{
			name: "a_version_with_a_build_alone",
			edits: []func(*testing.T, map[string]string){
				edit("versions.lock", "[[version.prebuilt]]\narch     = \"amd64\"\nvariants = { libtorrent = \"2.1\" }\nurl      = \"https://example.com/5.3.1_v2.1.3/x86_64-torrent-nox\"\nsha256   = \"afbea1e33bf91e32492a63ed2b193c9c9354b8a96f2a43292b15822ab3c6ee46\"\n", ""),
			},
		},
		{
			name:  "a_build_alone",
			files: newBuildOnlyFS,
		},
		{
			name:  "a_build_with_a_route_and_health",
			files: newBuildOnlyFS,
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "[source]", "[inputs.port]\ntype    = \"port\"\ndefault = 8080\n\n[source]"),
				edit("recipe.toml", "\n[service]\n", "\n[route]\nport = \"{{inputs.port}}\"\n\n[health]\nhttp = \"/\"\nport = \"{{inputs.port}}\"\n\n[service]\n"),
			},
		},
		{
			// apt's packages on a release the host build does not run on
			// are no clash.
			name: "apt_on_a_release_the_host_build_skips",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "\n[service]\n", "\n[apt.release]\ndebian-12 = [\"cmake\"]\ndebian-13 = []\n\"ubuntu-22.04\" = []\n\"ubuntu-24.04\" = []\n\"ubuntu-26.04\" = [\"libfmt9\"]\n\n[service]\n"),
			},
		},
		{
			name: "patch_from_git_format_patch",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `"build/patches/torrent/020-racing.patch"`, `"build/patches/torrent/020-Add-racing-mode.patch"`),
				func(_ *testing.T, files map[string]string) {
					files["build/patches/torrent/020-Add-racing-mode.patch"] = files["build/patches/torrent/020-racing.patch"]
					delete(files, "build/patches/torrent/020-racing.patch")
				},
			},
		},
		{
			// A release is left out for one value and runs the other.
			name: "host_unsupported_for_one_value_of_the_last_release",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2" =`, "debian-13 = \"no\"\n\"ubuntu-24.04\" = \"no\"\n\"ubuntu-26.04 libtorrent=1.2\" ="),
			},
		},
		{
			name:  "a_build_with_apt",
			files: newBuildOnlyFS,
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "\n[service]\n", "\n[apt]\npackages = [\"libcurl4\"]\n\n[service]\n"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newBuildFS
			if tt.files != nil {
				files = tt.files
			}

			dir := files()
			for _, change := range tt.edits {
				change(t, dir)
			}

			_, err := Parse(toFS(dir))
			assert.NoError(t, err)
		})
	}
}

// removeTable takes a table of the recipe out, up to the next table.
func removeTable(header string) func(t *testing.T, files map[string]string) {
	return func(t *testing.T, files map[string]string) {
		t.Helper()

		recipe := files["recipe.toml"]

		start := strings.Index(recipe, header+"\n")
		require.GreaterOrEqual(t, start, 0, "the test recipe changed and this case no longer changes it")

		end := strings.Index(recipe[start+len(header):], "\n[")
		require.GreaterOrEqual(t, end, 0)

		files["recipe.toml"] = recipe[:start] + recipe[start+len(header)+end+1:]
	}
}

// setPatches puts a line of patches in place of the test recipe's, and takes
// out the files of the patches it no longer lists.
func setPatches(line string) func(t *testing.T, files map[string]string) {
	return func(t *testing.T, files map[string]string) {
		t.Helper()

		edit("recipe.toml", testBuildPatches, line)(t, files)

		for name := range files {
			if strings.HasPrefix(name, "build/patches/") && !strings.Contains(line, `"`+name+`"`) {
				delete(files, name)
			}
		}
	}
}

// cutFrom takes the text of a file from one mark up to another out.
func cutFrom(file, from, to string) func(t *testing.T, files map[string]string) {
	return func(t *testing.T, files map[string]string) {
		t.Helper()

		start := strings.Index(files[file], from)
		require.GreaterOrEqual(t, start, 0, "the test recipe changed and this case no longer changes it")

		end := strings.Index(files[file][start:], to)
		require.Positive(t, end)

		files[file] = files[file][:start] + files[file][start+end:]
	}
}

func TestParse_Build_Errors(t *testing.T) {
	tests := []struct {
		name    string
		files   func() map[string]string
		edits   []func(t *testing.T, files map[string]string)
		wantErr string
	}{
		{
			name:    "unknown_key",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `script   = "build/build.sh"`, "script   = \"build/build.sh\"\ndockerfile = \"build/Dockerfile\"")},
			wantErr: "could not parse recipe.toml: unknown key",
		},
		{
			name:    "no_script",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", "script   = \"build/build.sh\"\n", "")},
			wantErr: "invalid recipe torrent: source.build has no script",
		},
		{
			name:    "script_missing",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/compile.sh"`)},
			wantErr: "could not read script of source.build",
		},
		{
			// The path is checked before it is read, so the message says
			// where the script goes.
			name: "script_outside_the_recipe",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "../build/build.sh"`),
			},
			wantErr: "invalid recipe torrent: source.build script '../build/build.sh' must be a .sh file in build/",
		},
		{
			name: "script_absolute",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "/build/build.sh"`),
			},
			wantErr: "source.build script '/build/build.sh' must be a .sh file in build/",
		},
		{
			name: "script_below_build",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/sub/build.sh"`),
				func(_ *testing.T, files map[string]string) { files["build/sub/build.sh"] = testBuildScript },
			},
			wantErr: "source.build script 'build/sub/build.sh' must be a .sh file in build/",
		},
		{
			name: "script_named_like_an_option",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/-x.sh"`),
				func(_ *testing.T, files map[string]string) { files["build/-x.sh"] = testBuildScript },
			},
			wantErr: "source.build script 'build/-x.sh' must be a .sh file in build/",
		},
		{
			name: "script_with_a_space",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/a b.sh"`),
				func(_ *testing.T, files map[string]string) { files["build/a b.sh"] = testBuildScript },
			},
			wantErr: "source.build script 'build/a b.sh' must be a .sh file in build/",
		},
		{
			name: "script_with_a_line_break",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/a\nb.sh"`),
				func(_ *testing.T, files map[string]string) { files["build/a\nb.sh"] = testBuildScript },
			},
			wantErr: "must be a .sh file in build/",
		},
		{
			name: "script_with_no_name",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/.sh"`),
				func(_ *testing.T, files map[string]string) { files["build/.sh"] = testBuildScript },
			},
			wantErr: "source.build script 'build/.sh' must be a .sh file in build/",
		},
		{
			name: "script_outside_build",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "hooks/build.sh"`),
				func(_ *testing.T, files map[string]string) { files["hooks/build.sh"] = testBuildScript },
			},
			wantErr: "source.build script 'hooks/build.sh' must be a .sh file in build/, such as build/build.sh",
		},
		{
			name: "script_among_the_patches",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/patches/build.sh"`),
				func(_ *testing.T, files map[string]string) { files["build/patches/build.sh"] = testBuildScript },
			},
			wantErr: "source.build script 'build/patches/build.sh' must be a .sh file in build/, such as",
		},
		{
			name: "script_not_sh",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/build.py"`),
				func(_ *testing.T, files map[string]string) { files["build/build.py"] = testBuildScript },
			},
			wantErr: "source.build script 'build/build.py' must be a .sh file in build/",
		},
		{
			name: "script_written_unclean",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `script   = "build/build.sh"`, `script   = "build/./build.sh"`),
			},
			wantErr: "source.build script 'build/./build.sh' must be a .sh file in build/",
		},
		{
			// Alpine has no bash.
			name:    "script_in_bash",
			edits:   []func(*testing.T, map[string]string){edit("build/build.sh", "#!/bin/sh\n", "#!/bin/bash\n")},
			wantErr: "source.build script build/build.sh must start with #!/bin/sh",
		},
		{
			name:    "no_bins",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `bins     = ["bin/torrent-nox"]`, `bins     = []`)},
			wantErr: "source.build lists no bins",
		},
		{
			name:    "bin_outside_the_output",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `bins     = ["bin/torrent-nox"]`, `bins     = ["../bin/torrent-nox"]`)},
			wantErr: "source.build bin '../bin/torrent-nox' must be a plain path relative to the directory the script installs into",
		},
		{
			name:    "bin_absolute",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `bins     = ["bin/torrent-nox"]`, `bins     = ["/usr/bin/torrent-nox"]`)},
			wantErr: "source.build bin '/usr/bin/torrent-nox' must be a plain path",
		},
		{
			name:    "bins_with_one_name",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `bins     = ["bin/torrent-nox"]`, `bins     = ["bin/torrent-nox", "sbin/torrent-nox"]`)},
			wantErr: "source.build bins 'bin/torrent-nox' and 'sbin/torrent-nox' have the same file name",
		},
		{
			name:    "patch_missing",
			edits:   []func(*testing.T, map[string]string){func(_ *testing.T, files map[string]string) { delete(files, "build/patches/torrent/020-racing.patch") }},
			wantErr: "could not read patch of source.build",
		},
		{
			name: "patch_outside_patches",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/fix.patch"]`),
				func(_ *testing.T, files map[string]string) { files["build/fix.patch"] = testPatch },
			},
			wantErr: "source.build patch 'build/fix.patch' must be a .patch file in build/patches/<source>/",
		},
		{
			name: "patch_too_deep",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/torrent/src/fix.patch"]`),
				func(_ *testing.T, files map[string]string) { files["build/patches/torrent/src/fix.patch"] = testPatch },
			},
			wantErr: "source.build patch 'build/patches/torrent/src/fix.patch' must be a .patch file in build/patches/<source>/",
		},
		{
			name: "patch_of_a_source_name_that_cannot_be",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/Torrent/fix.patch"]`),
				func(_ *testing.T, files map[string]string) { files["build/patches/Torrent/fix.patch"] = testPatch },
			},
			wantErr: "source.build patch 'build/patches/Torrent/fix.patch' must be a .patch file",
		},
		{
			name: "patch_not_a_patch",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/torrent/fix.diff"]`),
				func(_ *testing.T, files map[string]string) { files["build/patches/torrent/fix.diff"] = testPatch },
			},
			wantErr: "source.build patch 'build/patches/torrent/fix.diff' must be a .patch file",
		},
		{
			name: "patch_hidden",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/torrent/.fix.patch"]`),
				func(_ *testing.T, files map[string]string) { files["build/patches/torrent/.fix.patch"] = testPatch },
			},
			wantErr: "source.build patch 'build/patches/torrent/.fix.patch' must be a .patch file",
		},
		{
			name: "patch_named_like_an_option",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/torrent/-p0.patch"]`),
				func(_ *testing.T, files map[string]string) {
					files["build/patches/torrent/-p0.patch"] = testPatch
					delete(files, "build/patches/torrent/010-version.patch")
				},
			},
			wantErr: "source.build patch 'build/patches/torrent/-p0.patch' must be a .patch file",
		},
		{
			name: "patch_with_a_space",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/torrent/a b.patch"]`),
			},
			wantErr: "source.build patch 'build/patches/torrent/a b.patch' must be a .patch file",
		},
		{
			name: "patch_outside_the_recipe",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/torrent/../../../x.patch"]`),
			},
			wantErr: "invalid recipe torrent: source.build patch 'build/patches/torrent/../../../x.patch' must be a .patch file",
		},
		{
			// It would ship with the recipe and never apply.
			name: "patch_not_listed",
			edits: []func(*testing.T, map[string]string){
				func(_ *testing.T, files map[string]string) {
					files["build/patches/torrent/030-extra.patch"] = testPatch
				},
			},
			wantErr: "invalid recipe torrent: build/patches/torrent/030-extra.patch is in build/patches/ and not in source.build patches: list it, or take it out",
		},
		{
			name: "file_in_patches_not_listed",
			edits: []func(*testing.T, map[string]string){
				func(_ *testing.T, files map[string]string) { files["build/patches/README"] = "notes" },
			},
			wantErr: "build/patches/README is in build/patches/ and not in source.build patches",
		},
		{
			name:    "patch_twice",
			edits:   []func(*testing.T, map[string]string){setPatches(`patches  = ["build/patches/torrent/010-version.patch", "build/patches/torrent/010-version.patch"]`)},
			wantErr: "source.build lists patch 'build/patches/torrent/010-version.patch' twice",
		},
		{
			name:    "patches_out_of_order",
			edits:   []func(*testing.T, map[string]string){setPatches(`patches  = ["build/patches/torrent/020-racing.patch", "build/patches/torrent/010-version.patch"]`)},
			wantErr: "source.build patch 'build/patches/torrent/010-version.patch' is listed after 'build/patches/torrent/020-racing.patch': list the patches in the order of their paths",
		},
		{
			name:    "patch_empty",
			edits:   []func(*testing.T, map[string]string){func(_ *testing.T, files map[string]string) { files["build/patches/torrent/010-version.patch"] = "" }},
			wantErr: "source.build patch build/patches/torrent/010-version.patch holds no unified diff",
		},
		{
			name: "patch_a_context_diff",
			edits: []func(*testing.T, map[string]string){func(_ *testing.T, files map[string]string) {
				files["build/patches/torrent/010-version.patch"] = "*** a/main.cpp\n--- b/main.cpp\n***************\n*** 1 ****\n! a\n--- 1 ----\n! b\n"
			}},
			wantErr: "source.build patch build/patches/torrent/010-version.patch holds no unified diff",
		},
		{
			name: "patch_of_a_wheel",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/cffi/010-fix.patch"]`),
				func(_ *testing.T, files map[string]string) { files["build/patches/cffi/010-fix.patch"] = testPatch },
				edit("versions.lock", "builder = \"container\"\n", "builder = \"container\"\n\n[[version.build.source]]\n"+archSource("amd64")+"\n[[version.build.source]]\n"+archSource("arm64")),
			},
			wantErr: "versions.lock: source.build patch build/patches/cffi/010-fix.patch is for source cffi, which is a file a build takes as it is and brrito does not unpack",
		},
		{
			name: "patch_of_a_source_no_build_has",
			edits: []func(*testing.T, map[string]string){
				setPatches(`patches  = ["build/patches/boost/010-fix.patch"]`),
				func(_ *testing.T, files map[string]string) { files["build/patches/boost/010-fix.patch"] = testPatch },
			},
			wantErr: "versions.lock: source.build patch build/patches/boost/010-fix.patch is for source boost, which no build in the lock has",
		},
		{
			name:    "no_builders",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `builders = ["container", "host"]`, `builders = []`)},
			wantErr: "source.build lists no builders: must be container, host",
		},
		{
			name:    "unknown_builder",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `builders = ["container", "host"]`, `builders = ["container", "docker"]`)},
			wantErr: "source.build builder 'docker' is not one brrito has: container, host",
		},
		{
			name:    "builder_twice",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `builders = ["container", "host"]`, `builders = ["host", "host"]`)},
			wantErr: "source.build lists builder host twice",
		},
		{
			name: "builder_without_its_table",
			edits: []func(*testing.T, map[string]string){
				removeTable("[source.build.container]"),
			},
			wantErr: "source.build lists builder container and has no [source.build.container]",
		},
		{
			name: "table_of_a_builder_not_listed",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `builders = ["container", "host"]`, `builders = ["container"]`),
			},
			wantErr: "source.build has [source.build.host], and builders does not list host",
		},
		{
			name:    "builder_image_without_a_digest",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `alpine:3.23@sha256:1111111111111111111111111111111111111111111111111111111111111111`, `alpine:3.23`)},
			wantErr: "source.build.container image 'docker.io/library/alpine:3.23' must be a registry's full name and a path in lower case, a tag and a sha256 digest",
		},
		{
			name:    "builder_image_without_a_tag",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `alpine:3.23@`, `alpine@`)},
			wantErr: "source.build.container image 'docker.io/library/alpine@sha256:1111111111111111111111111111111111111111111111111111111111111111' must be",
		},
		{
			// The colon is the registry's port, and there is no tag.
			name:    "builder_image_with_a_port_and_no_tag",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `docker.io/library/alpine:3.23@`, `registry.example.com:5000/alpine@`)},
			wantErr: "source.build.container image 'registry.example.com:5000/alpine@sha256:1111111111111111111111111111111111111111111111111111111111111111' must be",
		},
		{
			name:    "builder_image_with_a_short_digest",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `@sha256:1111111111111111111111111111111111111111111111111111111111111111`, `@sha256:1111`)},
			wantErr: "source.build.container image",
		},
		{
			name:    "builder_image_with_a_sha512_digest",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `@sha256:1111111111111111111111111111111111111111111111111111111111111111`, `@sha512:1111111111111111111111111111111111111111111111111111111111111111`)},
			wantErr: "source.build.container image",
		},
		{
			name:    "builder_image_by_a_short_name",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `docker.io/library/alpine:3.23@`, `alpine:3.23@`)},
			wantErr: "source.build.container image 'alpine' must be a registry's full name and a path in lower case, such as docker.io/library/alpine",
		},
		{
			name:    "builder_image_on_docker_hub_without_library",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `docker.io/library/alpine:3.23@`, `docker.io/alpine:3.23@`)},
			wantErr: "source.build.container image 'docker.io/alpine' is docker.io/library/alpine on Docker Hub: write it out",
		},
		{
			name:    "builder_image_in_upper_case",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `docker.io/library/alpine:3.23@`, `docker.io/library/Alpine:3.23@`)},
			wantErr: "source.build.container image 'docker.io/library/Alpine' must be",
		},
		{
			name:    "builder_image_with_a_space",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `docker.io/library/alpine:3.23@`, `docker.io/library/alpine:3.23 @`)},
			wantErr: "source.build.container image",
		},
		{
			name:    "builder_package_like_an_option",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"build-base", "cmake"`, `"build-base", "--allow-untrusted"`)},
			wantErr: "source.build.container package '--allow-untrusted' must be lowercase letters",
		},
		{
			name:    "builder_package_with_a_space",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"build-base", "cmake"`, `"build-base", "cmake ninja"`)},
			wantErr: "source.build.container package 'cmake ninja' must be lowercase letters",
		},
		{
			name:    "builder_package_twice",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"build-base", "cmake"`, `"build-base", "build-base"`)},
			wantErr: "source.build.container lists package 'build-base' twice",
		},
		{
			name:    "host_package_apt_refuses",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `packages = ["build-essential", "cmake", "qt6-base-dev"]`, `packages = ["build-essential", "-o"]`)},
			wantErr: "source.build.host packages: invalid package name '-o'",
		},
		{
			name:    "host_runtime_twice",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `runtime  = ["libqt6network6"]`, `runtime  = ["libqt6network6", "libqt6network6"]`)},
			wantErr: "source.build.host runtime: package 'libqt6network6' is listed twice",
		},
		{
			name:    "host_package_also_runtime",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `runtime  = ["libqt6network6"]`, `runtime  = ["cmake"]`)},
			wantErr: "source.build.host lists 'cmake' in packages and in runtime",
		},
		{
			name: "host_package_also_apt",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "\n[service]\n", "\n[apt]\npackages = [\"libqt6network6\"]\n\n[service]\n"),
			},
			wantErr: "source.build.host lists 'libqt6network6', which apt lists too",
		},
		{
			name: "host_release_missing_one",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "\n[service]\n", "\n[source.build.host.release.debian-13]\npackages = [\"libboost-dev\"]\n\n[service]\n"),
			},
			wantErr: "source.build.host.release does not name ubuntu-24.04, and has to name every release the host build runs on: debian-13, ubuntu-24.04, ubuntu-26.04",
		},
		{
			name: "host_release_where_it_does_not_run",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "\n[service]\n", "\n[source.build.host.release.debian-12]\n[source.build.host.release.debian-13]\n[source.build.host.release.\"ubuntu-24.04\"]\n[source.build.host.release.\"ubuntu-26.04\"]\n\n[service]\n"),
			},
			wantErr: "source.build.host.release names 'debian-12', which is not a release the host build runs on",
		},
		{
			name: "host_release_package_twice",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "\n[service]\n", "\n[source.build.host.release.debian-13]\npackages = [\"cmake\"]\n[source.build.host.release.\"ubuntu-24.04\"]\n[source.build.host.release.\"ubuntu-26.04\"]\n\n[service]\n"),
			},
			wantErr: "source.build.host.release debian-13: source.build.host packages: package 'cmake' is listed twice",
		},
		{
			name:    "host_unsupported_unknown_release",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `debian-12                     =`, `debian-11                     =`)},
			wantErr: "source.build.host.unsupported names 'debian-11', which does not start with a release brrito supports",
		},
		{
			name:    "host_unsupported_empty_reason",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"it ships Qt 6.4, and the client needs Qt 6.6"`, `""`)},
			wantErr: "source.build.host.unsupported debian-12: the reason is empty",
		},
		{
			name: "host_unsupported_everywhere",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2" =`, "debian-13 = \"no\"\n\"ubuntu-24.04\" = \"no\"\n\"ubuntu-26.04\" ="),
			},
			wantErr: "source.build.host.unsupported and the recipe's unsupported leave out every release brrito supports for every variant value, which leaves the host build nowhere to run: drop host from builders",
		},
		{
			// Two keys with values leave the last release out for both of
			// the variant's values.
			name: "host_unsupported_everywhere_by_values",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2" =`, "debian-13 = \"no\"\n\"ubuntu-24.04\" = \"no\"\n\"ubuntu-26.04 libtorrent=2.1\" = \"no\"\n\"ubuntu-26.04 libtorrent=1.2\" ="),
			},
			wantErr: "which leaves the host build nowhere to run: drop host from builders",
		},
		{
			name: "host_unsupported_with_the_recipe",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2" =`, "debian-13 = \"no\"\n\"ubuntu-24.04\" = \"no\"\n\"ubuntu-26.04 libtorrent=1.2\" ="),
				edit("recipe.toml", "[inputs.port]", "[unsupported]\n\"ubuntu-26.04\" = \"no\"\n\n[inputs.port]"),
			},
			wantErr: "source.build.host.unsupported names 'ubuntu-26.04 libtorrent=1.2', and the recipe does not install on ubuntu-26.04 at all",
		},
		{
			name: "host_unsupported_where_the_recipe_is",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", "[inputs.port]", "[unsupported]\ndebian-12 = \"it is too old\"\n\n[inputs.port]"),
			},
			wantErr: "source.build.host.unsupported names 'debian-12', and the recipe does not install on debian-12 at all",
		},
		{
			name:    "host_unsupported_unknown_variant",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2"`, `"ubuntu-26.04 boost=1.90"`)},
			wantErr: "source.build.host.unsupported key 'ubuntu-26.04 boost=1.90' names variant 'boost', which the recipe does not declare",
		},
		{
			name:    "host_unsupported_unknown_value",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2"`, `"ubuntu-26.04 libtorrent=2.0"`)},
			wantErr: "source.build.host.unsupported key 'ubuntu-26.04 libtorrent=2.0' has libtorrent '2.0', which is not one of the variant's values: 1.2, 2.1",
		},
		{
			name:    "host_unsupported_not_a_pair",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2"`, `"ubuntu-26.04 libtorrent"`)},
			wantErr: "source.build.host.unsupported key 'ubuntu-26.04 libtorrent' must be a release, or a release and variant values",
		},
		{
			name:    "host_unsupported_two_spaces",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2"`, `"ubuntu-26.04  libtorrent=1.2"`)},
			wantErr: "source.build.host.unsupported key 'ubuntu-26.04  libtorrent=1.2' must be a release",
		},
		{
			name:    "host_unsupported_trailing_space",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2"`, `"ubuntu-26.04 "`)},
			wantErr: "source.build.host.unsupported key 'ubuntu-26.04 ' must be a release",
		},
		{
			name:    "host_unsupported_value_twice",
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2"`, `"ubuntu-26.04 libtorrent=1.2 libtorrent=2.1"`)},
			wantErr: "must be written 'ubuntu-26.04 libtorrent=2.1'",
		},
		{
			name: "host_unsupported_release_and_a_value",
			edits: []func(*testing.T, map[string]string){
				edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2"`, `"ubuntu-22.04 libtorrent=1.2"`),
			},
			wantErr: "source.build.host.unsupported names 'ubuntu-22.04 libtorrent=1.2', and the host build does not run on ubuntu-22.04 for any variant",
		},
		{
			name:    "with_a_user",
			files:   newBuildOnlyFS,
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", "\n[service]\n", "\n[user]\nname = \"rtorrent\"\nhome = \"/var/lib/rtorrent\"\n\n[service]\n")},
			wantErr: "source.build does not go with user",
		},
		{
			name:    "with_a_package",
			files:   newBuildOnlyFS,
			edits:   []func(*testing.T, map[string]string){edit("recipe.toml", "[source.build]", "[source.package]\nname = \"rtorrent\"\n\n[source.build]")},
			wantErr: "source declares build and package, and an app from a package has that one source",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newBuildFS
			if tt.files != nil {
				files = tt.files
			}

			dir := files()
			for _, change := range tt.edits {
				change(t, dir)
			}

			_, err := Parse(toFS(dir))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestParse_Build_LockErrors(t *testing.T) {
	const torrentSource = "name   = \"torrent\"\nurl    = \"https://github.com/example/torrent/archive/refs/tags/release-5.3.1.tar.gz\"\nsha256 = \"5b97c28f890a86788288cbcdf2b1f587e4804c8383f97e0f7aa8c5f2f4e2af68\"\n"

	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{
			name:    "unknown_key",
			from:    "builder = \"container\"\n",
			to:      "builder = \"container\"\nref     = \"v6.10.2\"\n",
			wantErr: "could not parse versions.lock: unknown key",
		},
		{
			name:    "arch",
			from:    "[[version.build]]\nvariants = { libtorrent = \"2.1\" }\n",
			to:      "[[version.build]]\narch     = \"amd64\"\nvariants = { libtorrent = \"2.1\" }\n",
			wantErr: "could not parse versions.lock: unknown key",
		},
		{
			name:    "no_variants",
			from:    "[[version.build]]\nvariants = { libtorrent = \"2.1\" }\n",
			to:      "[[version.build]]\n",
			wantErr: "versions.lock: version 5.3.1: build: has no value for variant 'libtorrent'",
		},
		{
			name:    "unknown_variant_value",
			from:    `variants = { libtorrent = "1.2" }`,
			to:      `variants = { libtorrent = "2.0" }`,
			wantErr: "versions.lock: version 5.3.1: build libtorrent=2.0: has libtorrent '2.0', which is not one of the variant's values: 1.2, 2.1",
		},
		{
			name:    "build_twice",
			from:    `variants = { libtorrent = "1.2" }`,
			to:      `variants = { libtorrent = "2.1" }`,
			wantErr: "versions.lock: version 5.3.1: the build libtorrent=2.1 is listed twice",
		},
		{
			name:    "no_sources",
			from:    "[[version.build]]\nvariants = { libtorrent = \"1.2\" }\n\n[[version.build.source]]\n" + torrentSource + "\n[[version.build.source]]\nname   = \"libtorrent\"\nurl    = \"https://github.com/arvidn/libtorrent/releases/download/v1.2.20/libtorrent-rasterbar-1.2.20.tar.bz2\"\nsha256 = \"2222222222222222222222222222222222222222222222222222222222222222\"\n",
			to:      "[[version.build]]\nvariants = { libtorrent = \"1.2\" }\n",
			wantErr: "versions.lock: version 5.3.1: build libtorrent=1.2: lists no source",
		},
		{
			name:    "source_twice",
			from:    "name   = \"libtorrent\"\nurl    = \"https://github.com/arvidn/libtorrent/releases/download/v1.2.20",
			to:      "name   = \"torrent\"\nurl    = \"https://github.com/arvidn/libtorrent/releases/download/v1.2.20",
			wantErr: "build libtorrent=1.2: lists source torrent twice",
		},
		{
			name:    "source_name_upper_case",
			from:    `name    = "qtbase"`,
			to:      `name    = "QtBase"`,
			wantErr: "build libtorrent=2.1: source name 'QtBase' must be a lowercase letter, then lowercase letters, digits and underscores, at most 32 characters",
		},
		{
			name:    "source_name_with_a_hyphen",
			from:    `name    = "qtbase"`,
			to:      `name    = "qt-base"`,
			wantErr: "source name 'qt-base' must be",
		},
		{
			name:    "source_name_empty",
			from:    `name    = "qtbase"`,
			to:      `name    = ""`,
			wantErr: "source name '' must be",
		},
		{
			name:    "source_over_http",
			from:    "https://download.qt.io/",
			to:      "http://download.qt.io/",
			wantErr: "build libtorrent=2.1: source qtbase url 'http://download.qt.io/archive/qt/6.10/6.10.2/submodules/qtbase-everywhere-src-6.10.2.tar.xz' is not an https url",
		},
		{
			name:    "source_with_a_password",
			from:    "https://download.qt.io/",
			to:      "https://user:hunter2@download.qt.io/",
			wantErr: "source qtbase url must not hold a user or a password",
		},
		{
			name:    "source_a_git_checkout",
			from:    "https://download.qt.io/archive/qt/6.10/6.10.2/submodules/qtbase-everywhere-src-6.10.2.tar.xz",
			to:      "https://code.qt.io/qt/qtbase.git",
			wantErr: "source qtbase url 'https://code.qt.io/qt/qtbase.git' is not a .tar.gz, .tar.xz, .tar.bz2",
		},
		{
			name:    "source_a_zip",
			from:    "qtbase-everywhere-src-6.10.2.tar.xz",
			to:      "qtbase-everywhere-src-6.10.2.zip",
			wantErr: "source qtbase url",
		},
		{
			// The suffix is the path's, and a query does not make one.
			name:    "source_suffix_in_the_query",
			from:    "qtbase-everywhere-src-6.10.2.tar.xz",
			to:      "download?file=qtbase.tar.xz",
			wantErr: "source qtbase url",
		},
		{
			name:    "source_without_a_sha256",
			from:    "sha256  = \"1111111111111111111111111111111111111111111111111111111111111111\"\n",
			to:      "",
			wantErr: "source qtbase sha256 must be 64 lowercase hex characters",
		},
		{
			name:    "source_sha256_upper_case",
			from:    `sha256  = "1111111111111111111111111111111111111111111111111111111111111111"`,
			to:      `sha256  = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"`,
			wantErr: "source qtbase sha256 must be 64 lowercase hex characters",
		},
		{
			name:    "source_unknown_builder",
			from:    `builder = "container"`,
			to:      `builder = "docker"`,
			wantErr: "source qtbase builder 'docker' is not one source.build lists: container, host",
		},
		{
			name:    "source_unknown_arch",
			from:    `builder = "container"`,
			to:      `arch = "riscv64"`,
			wantErr: "source qtbase has unknown architecture 'riscv64': must be amd64 or arm64",
		},
		{
			name:    "source_for_one_arch_alone",
			from:    `builder = "container"`,
			to:      `arch = "arm64"`,
			wantErr: "build libtorrent=2.1: lists source qtbase for arm64 and not for amd64",
		},
		{
			name:    "source_twice_for_an_arch",
			from:    "builder = \"container\"\n",
			to:      "arch = \"arm64\"\n\n[[version.build.source]]\n" + archSource("amd64") + "\n[[version.build.source]]\n" + archSource("amd64"),
			wantErr: "build libtorrent=2.1: lists source cffi twice",
		},
		{
			name:    "source_for_an_arch_and_for_all",
			from:    "builder = \"container\"\n",
			to:      "\n[[version.build.source]]\n" + archSource("arm64") + "\n[[version.build.source]]\n" + strings.ReplaceAll(archSource("amd64"), "arch   = \"amd64\"\n", ""),
			wantErr: "build libtorrent=2.1: lists source cffi twice",
		},
		{
			// Each builder takes its own list, so a name that is the host's
			// on one architecture and the container's on the other is on
			// neither for both.
			name:    "source_for_an_arch_on_another_builder",
			from:    "builder = \"container\"\n",
			to:      "builder = \"container\"\n\n[[version.build.source]]\n" + archSource("amd64") + "builder = \"host\"\n\n[[version.build.source]]\n" + archSource("arm64") + "builder = \"container\"\n",
			wantErr: "build libtorrent=2.1: lists source cffi for amd64 and not for arm64 on the host builder",
		},
		{
			name:    "source_a_wheel_with_a_space",
			from:    "qtbase-everywhere-src-6.10.2.tar.xz",
			to:      "qt%20base-6.10.2-py3-none-any.whl",
			wantErr: "names a wheel with more than letters, digits and . _ - in its name",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newBuildFS()
			edit("versions.lock", tt.from, tt.to)(t, files)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// archSource is a wheel for one architecture, as a lock lists it.
func archSource(arch string) string {
	machine := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[arch]

	return "name   = \"cffi\"\nurl    = \"https://files.pythonhosted.org/packages/aa/bb/cffi-2.1.1-cp313-cp313-manylinux_2_17_" + machine + ".whl\"\nsha256 = \"4444444444444444444444444444444444444444444444444444444444444444\"\narch   = \"" + arch + "\"\n"
}

// A source with compiled code is listed once per architecture under one
// name, and a build takes its own. A wheel is a source too.
func TestParse_Build_SourcePerArch(t *testing.T) {
	files := newBuildFS()
	edit("versions.lock", "builder = \"container\"\n",
		"builder = \"container\"\n\n[[version.build.source]]\n"+archSource("amd64")+"\n[[version.build.source]]\n"+archSource("arm64")+
			"\n[[version.build.source]]\nname   = \"attrs\"\nurl    = \"https://files.pythonhosted.org/packages/cc/dd/attrs-26.1.0-py3-none-any.whl\"\nsha256 = \"5555555555555555555555555555555555555555555555555555555555555555\"\n")(t, files)

	got, err := Parse(toFS(files))
	require.NoError(t, err)

	newest, ok := got.Lock.Find("5.3.1")
	require.True(t, ok)

	build, ok := newest.Build(map[string]string{"libtorrent": "2.1"})
	require.True(t, ok)

	assert.Equal(t, []string{"torrent", "libtorrent", "cffi", "cffi", "attrs"}, sourceNames(build.SourcesFor(BuilderHost)))

	for arch, machine := range map[string]string{"amd64": "x86_64", "arm64": "aarch64"} {
		sources := build.SourcesOf(BuilderHost, arch)
		require.Equal(t, []string{"torrent", "libtorrent", "cffi", "attrs"}, sourceNames(sources), arch)
		assert.Equal(t, "cffi-2.1.1-cp313-cp313-manylinux_2_17_"+machine+".whl", sources[2].File())
		assert.Equal(t, "attrs-26.1.0-py3-none-any.whl", sources[3].File())
		assert.Empty(t, sources[0].File(), "a tarball is unpacked, and keeps no name")
	}
}

// A build whose every source is limited to one builder has nothing for the
// other to compile.
func TestParse_Build_NoSourceForABuilder(t *testing.T) {
	files := newBuildOnlyFS()
	edit("recipe.toml", `builders = ["host"]`, `builders = ["host", "container"]`)(t, files)
	edit("recipe.toml", "\n[service]\n", "\n[source.build.container]\nimage = \"docker.io/library/alpine:3.23@sha256:1111111111111111111111111111111111111111111111111111111111111111\"\n\n[service]\n")(t, files)
	edit("versions.lock", "sha256 = \"3333333333333333333333333333333333333333333333333333333333333333\"\n", "sha256 = \"3333333333333333333333333333333333333333333333333333333333333333\"\nbuilder = \"host\"\n")(t, files)

	_, err := Parse(toFS(files))
	assert.ErrorContains(t, err, "versions.lock: version 0.16.29: build: has no source the container builder compiles")
}

func TestParse_Build_LockKinds(t *testing.T) {
	t.Run("build_of_a_recipe_without_one", func(t *testing.T) {
		files := newBuildFS()
		removeTable("[source.build.host.unsupported]")(t, files)
		removeTable("[source.build.host]")(t, files)
		removeTable("[source.build.container]")(t, files)
		removeTable("[source.build]")(t, files)

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: version 5.3.1 has a build, and the recipe declares no [source.build]")
	})

	t.Run("version_without_a_build", func(t *testing.T) {
		files := newBuildOnlyFS()
		files["versions.lock"] += "\n[[version]]\nversion = \"0.16.28\"\n"

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: version 0.16.28 has no build")
	})

	t.Run("version_without_a_download_or_a_build", func(t *testing.T) {
		files := newBuildFS()
		files["versions.lock"] += "\n[[version]]\nversion = \"5.2.0\"\n"

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: version 5.2.0 has no prebuilt artifact and no build")
	})

	t.Run("version_without_any_of_three", func(t *testing.T) {
		files := newBuildFS()
		edit("recipe.toml", "\n[source.build]\n", "\n[source.image]\nimage  = \"ghcr.io/example/torrent\"\nconfig = \"/config\"\nowner  = \"user\"\n\n[source.build]\n")(t, files)
		files["versions.lock"] += "\n[[version]]\nversion = \"5.2.0\"\n"

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: version 5.2.0 has no prebuilt artifact, no image and no build")
	})

	t.Run("no_build_and_build_by_default", func(t *testing.T) {
		files := newBuildFS()
		edit("recipe.toml", `default = "prebuilt"`, `default = "build"`)(t, files)
		setPatches("")(t, files)
		cutFrom("versions.lock", "[[version.build]]\nvariants = { libtorrent = \"2.1\" }", "[[version]]\nversion = \"5.3.0\"")(t, files)

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "versions.lock: no version has a build, and build is the recipe's default source")
	})
}

// Every input parsed again fails on the same error, as the checks of maps go
// by name.
func TestParse_Build_ErrorsSameOnEveryRun(t *testing.T) {
	files := newBuildFS()
	edit("recipe.toml", `"ubuntu-26.04 libtorrent=1.2"`, `"ubuntu-26.04 boost=1.90"`)(t, files)
	edit("recipe.toml", `debian-12                     =`, `debian-11                     =`)(t, files)

	_, first := Parse(toFS(files))
	require.Error(t, first)

	for range 20 {
		_, err := Parse(toFS(files))
		require.EqualError(t, err, first.Error())
	}
}

// An instance built in a container cannot be upgraded or repaired without
// what runs one, and one built on the host can. Before a builder is picked,
// a recipe that lists the container is ordered after what provides it.
func TestRecipe_RequiresWith(t *testing.T) {
	got, err := Parse(toFS(newBuildFS()))
	require.NoError(t, err)

	assert.Empty(t, got.RequiresFor(SourceBuild))
	assert.Empty(t, got.RequiresWith(SourceBuild, BuilderHost))
	assert.Equal(t, []string{CapabilityContainerRuntime}, got.RequiresWith(SourceBuild, BuilderContainer))
	assert.Empty(t, got.RequiresWith(SourcePrebuilt, BuilderContainer), "a download has no builder")
	assert.Equal(t, []string{CapabilityContainerRuntime}, got.Needs(SourceBuild))
	assert.Empty(t, got.Needs(SourcePrebuilt))
	assert.Empty(t, got.Requires, "the recipe's own list is left as it is")

	only, err := Parse(toFS(newBuildOnlyFS()))
	require.NoError(t, err)
	assert.Empty(t, only.Needs(""), "a recipe built on the host alone waits for nothing")
}

// Which builder compiles and where the patches are is set as an input is, so
// a recipe with a build has neither name for an input or a variant of its
// own.
func TestParse_Build_SettingNames(t *testing.T) {
	for name, tt := range map[string]struct {
		edit    func(t *testing.T, files map[string]string)
		wantErr string
	}{
		"input_builder": {
			edit:    edit("recipe.toml", "[inputs.port]", "[inputs.builder]\ntype    = \"string\"\ndefault = \"host\"\n\n[inputs.port]"),
			wantErr: "input 'builder' has the name of the setting every app from a build takes",
		},
		"input_patches": {
			edit:    edit("recipe.toml", "[inputs.port]", "[inputs.patches]\ntype    = \"string\"\ndefault = \"/tmp\"\n\n[inputs.port]"),
			wantErr: "input 'patches' has the name of the setting every app from a build takes",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := newBuildFS()
			tt.edit(t, files)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
