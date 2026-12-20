package bump

import (
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/recipe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The test recipe with an extra download, ffmpeg, and no image.
var (
	extraRecipe = strings.Replace(
		strings.Replace(testRecipe, "bins = [\"app\"]\n", "bins = [\"app\"]\n\n[source.prebuilt.extra.ffmpeg]\nformat = \"tar.xz\"\n", 1),
		"\n[source.image]\nimage  = \"ghcr.io/example/app\"\nconfig = \"/config\"\nowner  = \"user\"\n", "", 1)

	extraUpstream = strings.Split(testUpstream, "\n[image]")[0] + `
[prebuilt.extra.ffmpeg]
from     = "github-release"
repo     = "example/ffmpeg"
match    = '^v(\d+\.\d+\.\d+-\d+)$'
amd64    = "https://github.com/example/ffmpeg/releases/download/{{tag}}/ffmpeg_{{version}}_linux64.tar.xz"
arm64    = "https://github.com/example/ffmpeg/releases/download/{{tag}}/ffmpeg_{{version}}_linuxarm64.tar.xz"
checksum = ["github-digest"]
verify   = "none"
`
)

// ffmpegRelease publishes a release of example/ffmpeg, an age before
// testNow, with a download per architecture.
func (w *world) ffmpegRelease(version string, age time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()

	tag := "v" + version
	assets := make([]map[string]any, 0, 2)

	for _, arch := range []string{"linux64", "linuxarm64"} {
		name := "ffmpeg_" + version + "_" + arch + ".tar.xz"
		data := []byte("ffmpeg " + version + " " + arch)
		w.files["github.com/example/ffmpeg/releases/download/"+tag+"/"+name] = data
		assets = append(assets, map[string]any{"name": name, "digest": "sha256:" + sha(data)})
	}

	w.releases["example/ffmpeg"] = append([]map[string]any{{
		"tag_name":     tag,
		"draft":        false,
		"prerelease":   false,
		"published_at": testNow.Add(-age).Format(time.RFC3339),
		"assets":       assets,
	}}, w.releases["example/ffmpeg"]...)
}

func ffmpegURL(version, arch string) string {
	name := map[string]string{"amd64": "linux64", "arm64": "linuxarm64"}[arch]

	return "https://github.com/example/ffmpeg/releases/download/v" + version + "/ffmpeg_" + version + "_" + name + ".tar.xz"
}

// extraLockOf is the lock of app versions, each with the ffmpeg given.
func (w *world) extraLockOf(ffmpeg string, versions ...string) string {
	lock := recipe.Lock{Schema: 1}

	for _, version := range versions {
		v := recipe.LockVersion{Version: version}

		for _, arch := range []string{"amd64", "arm64"} {
			url := "https://github.com/example/app/releases/download/v" + version + "/app-" + version + "-" + arch + ".tar.gz"
			name := map[string]string{"amd64": "linux64", "arm64": "linuxarm64"}[arch]
			v.Prebuilt = append(v.Prebuilt, recipe.Artifact{
				Arch:   arch,
				URL:    url,
				SHA256: sha([]byte("app " + version + " " + arch)),
				Extra:  []recipe.ArtifactExtra{{Name: "ffmpeg", URL: ffmpegURL(ffmpeg, arch), SHA256: sha([]byte("ffmpeg " + ffmpeg + " " + name))}},
			})
		}

		lock.Versions = append(lock.Versions, v)
	}

	return string(lock.Format(nil))
}

func newExtraFixture(t *testing.T) *fixture {
	t.Helper()

	f := newFixture(t, "")
	f.files["recipe.toml"] = extraRecipe
	f.files["upstream.toml"] = extraUpstream

	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 72*time.Hour, "amd64", "arm64")
	f.world.ffmpegRelease("8.1.3-1", 40*24*time.Hour)

	f.files["versions.lock"] = f.world.extraLockOf("8.1.3-1", "1.0.0")
	require.NoError(t, f.host.WriteFile(testDir+"/versions.lock", []byte(f.files["versions.lock"]), 0o644))

	return f
}

// A new version is pinned with the newest extra past its wait, the same on
// both architectures, and the version before keeps the one it had.
func TestBump_Extra(t *testing.T) {
	f := newExtraFixture(t)
	f.world.ffmpegRelease("8.1.3-2", 72*time.Hour)
	// Too young, and listed first by upstream.
	f.world.ffmpegRelease("8.2.0-1", time.Hour)

	report, err := f.bump(t, Options{})
	require.NoError(t, err)
	require.Len(t, report.Added, 1)

	added := report.Added[0]
	require.Len(t, added.Prebuilt, 2)
	assert.Equal(t, []ExtraPin{{
		Name:      "ffmpeg",
		Version:   "8.1.3-2",
		Arch:      "arm64",
		URL:       ffmpegURL("8.1.3-2", "arm64"),
		SHA256:    sha([]byte("ffmpeg 8.1.3-2 linuxarm64")),
		Checksums: []string{"github-digest", "download"},
		Verified:  "none",
	}}, added.Prebuilt[1].Extras)

	lock := f.lock(t)
	assert.Equal(t, []string{"1.1.0", "1.0.0"}, versionsOf(lock))

	newest, _ := lock.Versions[0].Artifact("amd64", nil)
	assert.Equal(t, []recipe.ArtifactExtra{{Name: "ffmpeg", URL: ffmpegURL("8.1.3-2", "amd64"), SHA256: sha([]byte("ffmpeg 8.1.3-2 linux64"))}}, newest.Extra)

	before, _ := lock.Versions[1].Artifact("amd64", nil)
	assert.Equal(t, ffmpegURL("8.1.3-1", "amd64"), before.Extra[0].URL, "a version keeps the extra it was pinned with")
}

// Releases with the same numbers go by upstream's order, which lists the
// newest first, and one the match does not take is never read.
func TestBump_Extra_Revision(t *testing.T) {
	f := newExtraFixture(t)
	f.world.ffmpegRelease("8.1.3-2", 72*time.Hour)
	f.world.ffmpegRelease("8.1.3-3", 50*time.Hour)

	f.world.mu.Lock()
	f.world.releases["example/ffmpeg"] = append([]map[string]any{{
		"tag_name": "nightly", "published_at": testNow.Add(-100 * time.Hour).Format(time.RFC3339),
	}}, f.world.releases["example/ffmpeg"]...)
	f.world.mu.Unlock()

	report, err := f.bump(t, Options{DryRun: true})
	require.NoError(t, err)
	require.Len(t, report.Added, 1)
	assert.Equal(t, "8.1.3-3", report.Added[0].Prebuilt[0].Extras[0].Version)
}

// An extra with no release past its wait holds the version back, as a
// download of the app's own that is not out does.
func TestBump_Extra_Young(t *testing.T) {
	f := newFixture(t, "")
	f.files["recipe.toml"] = extraRecipe
	f.files["upstream.toml"] = extraUpstream
	f.files["versions.lock"] = "schema = 1\n"
	f.world.release("1.0.0", 72*time.Hour, "amd64", "arm64")
	f.world.ffmpegRelease("8.1.3-1", time.Hour)

	report, err := f.bump(t, Options{})
	require.NoError(t, err)

	assert.False(t, report.Changed())
	assert.Equal(t, StatusIncomplete, report.Tracks[0].Status)
	assert.Contains(t, report.Tracks[0].Detail, "example/ffmpeg has no release past its wait of 48h0m0s: 8.1.3-1 is 1h0m0s old")
}

// An extra whose bytes are not what GitHub's digest says fails the run.
func TestBump_Extra_HashDisagrees(t *testing.T) {
	f := newExtraFixture(t)
	f.world.ffmpegRelease("8.1.3-2", 72*time.Hour)
	f.world.set("github.com/example/ffmpeg/releases/download/v8.1.3-2/ffmpeg_8.1.3-2_linuxarm64.tar.xz", []byte("tampered"))

	_, err := f.bump(t, Options{})
	require.ErrorIs(t, err, ErrChecksum)
	assert.ErrorContains(t, err, "extra ffmpeg 8.1.3-2")

	lock := f.lock(t)
	assert.Equal(t, []string{"1.0.0"}, versionsOf(lock), "nothing is written")
}

// A repository with no release the match takes is an error of the file,
// not a version upstream is yet to publish.
func TestBump_Extra_NoRelease(t *testing.T) {
	f := newFixture(t, "")
	f.files["recipe.toml"] = extraRecipe
	f.files["upstream.toml"] = extraUpstream
	f.files["versions.lock"] = "schema = 1\n"
	f.world.release("1.0.0", 72*time.Hour, "amd64", "arm64")

	_, err := f.bump(t, Options{})
	require.ErrorContains(t, err, "extra ffmpeg: example/ffmpeg has no release that match")
}
