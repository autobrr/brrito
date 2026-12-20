package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const (
	sonarrPrebuiltSHA   = "c63c8e96cb7ac10291e9e011bdf64b94783fb1c5bcb6398804621fc56858c9b4"
	rtorrentPrebuiltSHA = "c6c4347e856555c93759b9c075934d5968f566342aa07e323d9b8f97610c445d"
	sonarrImageDigest   = "sha256:791e14bcd492ce0db21f05800a72b1a42db211946ca502e3d155b655914a9d35"
	qbittorrentSource   = "5b97c28f890a86788288cbcdf2b1f587e4804c8383f97e0f7aa8c5f2f4e2af68"
	qtbaseURL           = "qt/6.10/6.10.3/submodules/qtbase-everywhere-src-6.10.3.tar.xz"
	qtbaseSHA           = "383dc907816338f0cba72088a524c07458dfc69ce684ca9132fcc4fe91c24b0b"
	otherSHA            = "0000000000000000000000000000000000000000000000000000000000000000"
)

func TestDiffRecipe(t *testing.T) {
	type want struct {
		native, container, refusal, hostBuild, containerBuild, init, engine bool
	}

	tests := []struct {
		name   string
		app    string
		change func(f *fixture)
		want   want
	}{
		{
			name:   "a download alone runs native",
			app:    "sonarr",
			change: func(f *fixture) { f.edit("recipes/sonarr/versions.lock", sonarrPrebuiltSHA, otherSHA) },
			want:   want{native: true},
		},
		{
			name:   "an image alone runs container",
			app:    "sonarr",
			change: func(f *fixture) { f.edit("recipes/sonarr/versions.lock", sonarrImageDigest, "sha256:"+otherSHA) },
			want:   want{container: true},
		},
		{
			name: "a new version runs native and container",
			app:  "sonarr",
			change: func(f *fixture) {
				f.edit("recipes/sonarr/versions.lock", "[[version]]\nversion = \"5.0.0.3119\"", `[[version]]
version = "5.0.0.4000"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/Sonarr.5.0.0.4000.linux-x64.tar.gz"
sha256 = "`+otherSHA+`"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "ghcr.io/hotio/sonarr:nightly-5.0.0.4000"
digest = "sha256:`+otherSHA+`"

[[version]]
version = "5.0.0.3119"`)
			},
			want: want{native: true, container: true},
		},
		{
			name: "the recipe beyond its lock runs native and container, since it has an image",
			app:  "sonarr",
			change: func(f *fixture) {
				f.edit("recipes/sonarr/recipe.toml", `[source.prebuilt]`, "[source.prebuilt]\n# a comment changes nothing")
				f.edit("recipes/sonarr/recipe.toml", `homepage    = "`, `homepage    = "https://example.com/#`)
			},
			want: want{native: true, container: true},
		},
		{
			name: "a comment runs nothing",
			app:  "sonarr",
			change: func(f *fixture) {
				f.edit("recipes/sonarr/recipe.toml", `[source.prebuilt]`, "[source.prebuilt]\n# a comment")
			},
		},
		{
			name: "a template runs native and container",
			app:  "sonarr",
			change: func(f *fixture) {
				f.write("recipes/sonarr/templates/config.xml", "<Config></Config>\n")
			},
			want: want{native: true, container: true},
		},
		{
			name: "a recipe without an image runs native",
			app:  "nginx",
			change: func(f *fixture) {
				f.edit("recipes/nginx/recipe.toml", `"Web server and reverse proxy"`, `"Web server"`)
			},
			want: want{native: true},
		},
		{
			name: "the container runtime runs container and its refusal",
			app:  "podman",
			change: func(f *fixture) {
				f.edit("recipes/podman/recipe.toml", `debian-12      = []`, `debian-12      = ["uidmap"]`)
			},
			want: want{container: true, refusal: true},
		},
		{
			name:   "a build source both builders take runs the host build",
			app:    "qbittorrent",
			change: func(f *fixture) { f.editAll("recipes/qbittorrent/versions.lock", qbittorrentSource, otherSHA) },
			want:   want{hostBuild: true},
		},
		{
			name: "a source only the container builder takes runs the container build",
			app:  "qbittorrent",
			change: func(f *fixture) {
				f.editAll("recipes/qbittorrent/versions.lock", qtbaseURL, "qt/6.11/6.11.0/submodules/qtbase-everywhere-src-6.11.0.tar.xz")
				f.editAll("recipes/qbittorrent/versions.lock", qtbaseSHA, otherSHA)
			},
			want: want{containerBuild: true},
		},
		{
			name: "a version that keeps the container builder's sources runs no container build",
			app:  "qbittorrent",
			change: func(f *fixture) {
				// Every download, image and qBittorrent source of 5.3.1
				// moves to 5.3.2, and Qt stays.
				f.editAll("recipes/qbittorrent/versions.lock", "5.3.1", "5.3.2")
			},
			want: want{native: true, container: true, hostBuild: true},
		},
		{
			name:   "the build script runs the host build",
			app:    "rtorrent",
			change: func(f *fixture) { f.edit("recipes/rtorrent/build/build.sh", "set -eu\n", "set -eux\n") },
			want:   want{hostBuild: true},
		},
		{
			name: "the container builder's image runs the container build",
			app:  "rtorrent",
			change: func(f *fixture) {
				f.edit("recipes/rtorrent/recipe.toml", `"build-base", "pkgconf",`, `"build-base", "pkgconf", "file",`)
			},
			want: want{containerBuild: true},
		},
		{
			name: "the host build's packages run the host build",
			app:  "rtorrent",
			change: func(f *fixture) {
				f.edit("recipes/rtorrent/recipe.toml", `runtime  = ["zlib1g"]`, `runtime  = ["zlib1g", "libbrotli1"]`)
			},
			want: want{hostBuild: true},
		},
		{
			name: "the recipe of an app with a build runs its build too",
			app:  "qbittorrent",
			change: func(f *fixture) {
				f.edit("recipes/qbittorrent/recipe.toml", `default     = "2.1"`, `default     = "1.2"`)
			},
			want: want{native: true, container: true, hostBuild: true},
		},
		{
			name: "deluge builds on the host alone",
			app:  "deluge",
			change: func(f *fixture) {
				f.edit("recipes/deluge/recipe.toml", `packages = ["build-essential", "cmake", "ninja-build", "libssl-dev"]`, `packages = ["build-essential", "cmake", "ninja-build", "libssl-dev", "file"]`)
			},
			want: want{hostBuild: true},
		},
		{
			name:   "a new recipe runs every runtime and TestInit",
			app:    "lidarr",
			change: func(f *fixture) { f.copyRecipe("sonarr", "lidarr") },
			want:   want{native: true, container: true, init: true},
		},
		{
			name:   "a new recipe with a build runs its build",
			app:    "rtorrent2",
			change: func(f *fixture) { f.copyRecipe("rtorrent", "rtorrent2") },
			want:   want{native: true, container: true, hostBuild: true, init: true},
		},
		{
			name:   "a removed recipe runs the engine matrix",
			app:    "qui",
			change: func(f *fixture) { f.remove("recipes/qui") },
			want:   want{engine: true},
		},
		{
			name:   "a recipe that does not load runs the engine matrix",
			app:    "qui",
			change: func(f *fixture) { f.edit("recipes/qui/recipe.toml", `[source]`, `[source]\nunknown = 1`) },
			want:   want{engine: true},
		},
		{
			name:   "a file the recipe does not read runs nothing",
			app:    "qui",
			change: func(f *fixture) { f.write("recipes/qui/upstream.toml", "repo = \"autobrr/qui\"\n") },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			tt.change(f)

			c := diffRecipe(tt.app, f.base.recipes, f.head.recipes)

			got := want{
				native: c.native, container: c.container, refusal: c.refusal,
				hostBuild: c.hostBuild, containerBuild: c.containerBuild, init: c.init, engine: c.engine,
			}
			assert.Equal(t, tt.want, got, "why: %v", c.why)
			assert.NotEmpty(t, c.why)
		})
	}
}
