package engine

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mediaRecipe runs with an extra download, ffmpeg, whose path its service
// is told.
const mediaRecipe = `
schema      = 1
name        = "media"
description = "A media server that calls ffmpeg"

[inputs.port]
type    = "port"
default = 8096

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["media"]

[source.prebuilt.extra.ffmpeg]
format = "tar.xz"

[service]
exec = "{{bin}}/media --port={{inputs.port}} --ffmpeg={{extra.ffmpeg}}/ffmpeg"
`

const (
	ffmpegOld = "https://example.com/ffmpeg_8.1.3-1_linux64.tar.xz"
	ffmpegNew = "https://example.com/ffmpeg_8.1.3-2_linux64.tar.xz"
)

func mediaVersion(version, ffmpegURL, ffmpegSHA string) string {
	return `
[[version]]
version = "` + version + `"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/media_` + version + `_amd64.tar.gz"
sha256 = "` + strings.Repeat(version[len(version)-1:], 64) + `"

[[version.prebuilt.extra]]
name   = "ffmpeg"
url    = "` + ffmpegURL + `"
sha256 = "` + ffmpegSHA + `"
`
}

var (
	ffmpegOldSHA = strings.Repeat("a", 64)
	ffmpegNewSHA = strings.Repeat("b", 64)

	mediaKey  = state.Key{Owner: "ze0s", Name: "media"}
	mediaLink = testStateDir + "/instances/ze0s/media/current"
)

// mediaEngine is a new engine whose catalog has the media recipe with a
// lock of the versions given.
func mediaEngine(t *testing.T, lock string) (*Engine, *state.Repo) {
	t.Helper()

	e, _, repo := newEngine(t)
	e.recipes = mediaCatalog(t, lock)

	return e, repo
}

func mediaCatalog(t *testing.T, lock string) *catalog.Catalog {
	t.Helper()

	return mediaCatalogOf(t, mediaRecipe, lock)
}

func mediaCatalogOf(t *testing.T, recipeTOML, lock string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"media/recipe.toml":   {Data: []byte(recipeTOML)},
		"media/versions.lock": {Data: []byte("schema = 1\n" + lock)},
	})
	require.NoError(t, err)

	return c
}

// The media recipe as it was before it named its extra, with a lock of one
// version.
func mediaWithoutExtras(t *testing.T, version string) *catalog.Catalog {
	t.Helper()

	recipeTOML := strings.NewReplacer("[source.prebuilt.extra.ffmpeg]\nformat = \"tar.xz\"\n", "", " --ffmpeg={{extra.ffmpeg}}/ffmpeg", "").Replace(mediaRecipe)
	lock, _, _ := strings.Cut(mediaVersion(version, ffmpegOld, ffmpegOldSHA), "\n[[version.prebuilt.extra]]")

	return mediaCatalogOf(t, recipeTOML, lock+"\n")
}

func TestInstall_Extras(t *testing.T) {
	e, repo := mediaEngine(t, mediaVersion("2.0", ffmpegNew, ffmpegNewSHA)+mediaVersion("1.0", ffmpegOld, ffmpegOldSHA))

	plan, err := e.Install(t.Context(), Request{Recipe: "media", Owner: "ze0s", Version: "1.0"})
	require.NoError(t, err)

	artifact := plannedArtifact(t, plan)
	want := []store.Extra{{Name: "ffmpeg", URL: ffmpegOld, SHA256: ffmpegOldSHA, Format: store.FormatTarXz}}
	assert.Equal(t, want, artifact.Extras)

	// The store names the directory after the extras too.
	assert.Equal(t, e.store.Dir(store.Artifact{
		App: "media", Version: "1.0", URL: "https://example.com/media_1.0_amd64.tar.gz", SHA256: strings.Repeat("0", 64),
		Format: store.FormatTarGz, Bins: []string{"media"}, Extras: want,
	}), artifact.Dir)

	// The service finds the extra through the instance's link.
	unit, err := e.host.(interface{ ReadFile(string) ([]byte, error) }).ReadFile("/etc/systemd/system/brrito-media.service")
	require.NoError(t, err)
	assert.Contains(t, string(unit), "ExecStart="+mediaLink+"/bin/media --port=8096 --ffmpeg="+mediaLink+"/extra/ffmpeg/ffmpeg\n")

	// State keeps them, so the instance can be told without the lock.
	recorded, err := repo.FindByKey(mediaKey)
	require.NoError(t, err)

	kept, err := e.recordedArtifact(recorded)
	require.NoError(t, err)
	assert.Equal(t, want, kept.Extras)

	// The upgrade takes the extra the newer version is pinned with.
	plan, err = e.Install(t.Context(), Request{Recipe: "media", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, "2.0", plan.Instance.Version)
	assert.Equal(t, ffmpegNew, plannedArtifact(t, plan).Extras[0].URL)
}

// An instance on a version the lock dropped runs on with the extras state
// recorded, and nothing changes.
func TestPlan_Extras_Running(t *testing.T) {
	e, _ := mediaEngine(t, mediaVersion("1.0", ffmpegOld, ffmpegOldSHA))

	_, err := e.Install(t.Context(), Request{Recipe: "media", Owner: "ze0s"})
	require.NoError(t, err)

	e.recipes = mediaCatalog(t, mediaVersion("2.0", ffmpegNew, ffmpegNewSHA))

	plan, err := e.Plan(t.Context(), Request{Recipe: "media", Owner: "ze0s"})
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))
	assert.Equal(t, ffmpegOld, plannedArtifact(t, plan).Extras[0].URL)
}

// A custom build of the app takes the extras of the newest download the
// lock pins, and keeps them when the lock moves on.
func TestInstall_Extras_Custom(t *testing.T) {
	e, _ := mediaEngine(t, mediaVersion("2.0", ffmpegNew, ffmpegNewSHA)+mediaVersion("1.0", ffmpegOld, ffmpegOldSHA))

	plan, err := e.Install(t.Context(), Request{Recipe: "media", Owner: "ze0s", URL: ownURL, SHA256: ownSHA256})
	require.NoError(t, err)
	assert.Equal(t, ffmpegNew, plannedArtifact(t, plan).Extras[0].URL)

	e.recipes = mediaCatalog(t, mediaVersion("3.0", ffmpegOld, ffmpegOldSHA))

	plan, err = e.Plan(t.Context(), Request{Recipe: "media", Owner: "ze0s"})
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))
	assert.Equal(t, ffmpegNew, plannedArtifact(t, plan).Extras[0].URL)

	// Another custom build is another download, and takes the newest's.
	plan, err = e.Plan(t.Context(), Request{Recipe: "media", Owner: "ze0s", URL: ownURL + "-2", SHA256: ownSHA256})
	require.NoError(t, err)
	assert.Equal(t, ffmpegOld, plannedArtifact(t, plan).Extras[0].URL)
}

// A custom build has no extras to take when the lock pins no download for
// the machine.
func TestInstall_Extras_CustomWithoutLock(t *testing.T) {
	e, _ := mediaEngine(t, mediaVersion("1.0", ffmpegOld, ffmpegOldSHA))
	e.arch = "arm64"

	_, err := e.Install(t.Context(), Request{Recipe: "media", Owner: "ze0s", URL: ownURL, SHA256: ownSHA256})
	require.EqualError(t, err, "recipe media runs with ffmpeg, which its lock pins beside each download, and it has no arm64 download to take them from")
}

// An instance on a version the lock dropped, stored before the recipe named
// its extra, cannot run on without it, and is told the version to move to.
func TestPlan_Extras_RunningWithout(t *testing.T) {
	e, _, _ := newEngine(t)
	e.recipes = mediaWithoutExtras(t, "1.0")

	_, err := e.Install(t.Context(), Request{Recipe: "media", Owner: "ze0s"})
	require.NoError(t, err)

	e.recipes = mediaCatalog(t, mediaVersion("2.0", ffmpegNew, ffmpegNewSHA))

	_, err = e.Plan(t.Context(), Request{Recipe: "media", Owner: "ze0s"})
	require.Error(t, err)
	assert.EqualError(t, err, "instance ze0s/media runs media 1.0, which the recipe no longer lists: install a version it lists, such as 2.0")
}

// A custom build stored before the recipe named its extra is stored again
// with the extras of the newest download the lock pins.
func TestPlan_Extras_CustomWithout(t *testing.T) {
	e, _, _ := newEngine(t)
	e.recipes = mediaWithoutExtras(t, "1.0")

	_, err := e.Install(t.Context(), Request{Recipe: "media", Owner: "ze0s", URL: ownURL, SHA256: ownSHA256})
	require.NoError(t, err)

	e.recipes = mediaCatalog(t, mediaVersion("2.0", ffmpegNew, ffmpegNewSHA))

	plan, err := e.Plan(t.Context(), Request{Recipe: "media", Owner: "ze0s"})
	require.NoError(t, err)
	assert.True(t, plan.Changes())
	assert.Equal(t, ffmpegNew, plannedArtifact(t, plan).Extras[0].URL)
}
