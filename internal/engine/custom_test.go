package engine

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ownURL    = "https://example.com/own/torrent"
	ownSHA256 = "4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
)

var torrentKey = state.Key{Owner: "ze0s", Name: "torrent"}

// A custom build stays until a request names another one or a version from
// the lock, and a repair, a doctor or a plain install keeps it.
func TestInstall_Custom(t *testing.T) {
	e, _, repo := newEngine(t)

	plan, err := e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", URL: ownURL, SHA256: ownSHA256})
	require.NoError(t, err)
	assert.Equal(t, "custom", plan.Instance.Version)
	assert.Equal(t, ownURL, plannedArtifact(t, plan).URL)
	assert.Equal(t, ownSHA256, plannedArtifact(t, plan).SHA256)
	assert.Equal(t, "binary", string(plannedArtifact(t, plan).Format), "the format is the recipe's")
	assert.Equal(t, []string{"torrent"}, plannedArtifact(t, plan).Bins)

	recorded, err := repo.FindByKey(torrentKey)
	require.NoError(t, err)
	assert.Equal(t, "custom", recorded.Version)
	assert.Equal(t, ownURL, recorded.URL)
	assert.Equal(t, ownSHA256, recorded.SHA256)
	assert.Equal(t, map[string]string{"libtorrent": "2.1"}, recorded.Variants)
	// The recipe rendered the instance, and no lock picked its artifact.
	assert.Equal(t, digestOf(t, e.recipes, "torrent"), recorded.RecipeDigest)
	assert.Empty(t, recorded.LockOrigin)

	plan, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s"})
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))
	assert.Equal(t, ownURL, plan.Instance.URL)

	plan, err = e.Doctor(t.Context(), torrentKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))

	status, err := e.Status(t.Context(), torrentKey)
	require.NoError(t, err)
	assert.Equal(t, ownURL, status.Instance.URL)

	// The variants describe the one download, so another needs a build too.
	_, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.2"}})
	require.EqualError(t, err, "instance ze0s/torrent runs a custom build: give the url of a build with libtorrent=1.2, or a version from the lock")

	// So does the build it runs, named again as brrito.toml names it.
	_, err = e.Plan(t.Context(), Request{
		Recipe: "torrent",
		Owner:  "ze0s",
		Set:    map[string]string{"libtorrent": "1.2"},
		URL:    ownURL,
		SHA256: strings.ToUpper(ownSHA256),
	})
	require.EqualError(t, err, "instance ze0s/torrent runs a custom build: give the url of a build with libtorrent=1.2, or a version from the lock")

	plan, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", URL: ownURL, SHA256: ownSHA256, Set: map[string]string{"port": "8091"}})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"libtorrent": "2.1"}, plan.Instance.Variants)

	// With a URL it is another custom build, and inputs change as ever.
	plan, err = e.Install(t.Context(), Request{
		Recipe: "torrent",
		Owner:  "ze0s",
		Set:    map[string]string{"libtorrent": "1.2", "port": "8090"},
		URL:    "/root/torrent-1.2",
		SHA256: strings.ToUpper(ownSHA256),
	})
	require.NoError(t, err)
	assert.Equal(t, "custom", plan.Instance.Version)
	assert.Equal(t, "/root/torrent-1.2", plannedArtifact(t, plan).URL)
	assert.Equal(t, ownSHA256, plannedArtifact(t, plan).SHA256, "the sha256 is kept in lower case")
	assert.Equal(t, map[string]string{"libtorrent": "1.2"}, plan.Instance.Variants)
	assert.Equal(t, "8090", plan.Instance.Inputs["port"])

	// A version is the way back to the lock.
	plan, err = e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.0"})
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/5.3.0_v1.2/torrent", plannedArtifact(t, plan).URL)

	recorded, err = repo.FindByKey(torrentKey)
	require.NoError(t, err)
	assert.Equal(t, "5.3.0", recorded.Version)
	assert.Empty(t, recorded.URL)
	assert.Empty(t, recorded.SHA256)
	assert.Equal(t, recipe.LockEmbedded, recorded.LockOrigin)
}

// The version of a custom build is a name the user gives it, which the next
// custom build keeps.
func TestPlan_Custom_Version(t *testing.T) {
	e, _, _ := newEngine(t)

	plan, err := e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.1-own", URL: ownURL, SHA256: ownSHA256})
	require.NoError(t, err)
	assert.Equal(t, "5.3.1-own", plan.Instance.Version)
	assert.True(t, strings.HasPrefix(plannedArtifact(t, plan).Dir, "/opt/brrito/store/torrent/5.3.1-own-"), "the store names the directory after it: %s", plannedArtifact(t, plan).Dir)

	plan, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", URL: ownURL + "-2", SHA256: ownSHA256})
	require.NoError(t, err)
	assert.Equal(t, "5.3.1-own", plan.Instance.Version)
}

// A custom build named after a version the lock lists is still the custom
// build, and asking for that version moves to the lock's build of it.
func TestPlan_Custom_NamedAfterAVersion(t *testing.T) {
	e, _, _ := newEngine(t)

	_, err := e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.1", URL: ownURL, SHA256: ownSHA256})
	require.NoError(t, err)

	plan, err := e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s"})
	require.NoError(t, err)
	assert.Equal(t, ownURL, plannedArtifact(t, plan).URL)

	plan, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.1"})
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/5.3.1_v2.1/torrent", plannedArtifact(t, plan).URL)
	assert.Empty(t, plan.Instance.URL)

	// A name the lock does not list is no version to go back to, and the
	// custom build is not taken for one.
	_, err = e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.2.0", URL: ownURL, SHA256: ownSHA256})
	require.NoError(t, err)

	_, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.2.0"})
	require.EqualError(t, err, "recipe torrent has no version 5.2.0")
}

// A recipe that later renames a bin or changes its format leaves the custom
// build an instance runs as it was stored, as it leaves a version the lock
// dropped. Another layout would be another artifact, which needs the source
// again, and the build may not fit it.
func TestPlan_Custom_RecipeLayoutChanged(t *testing.T) {
	tests := []struct {
		name     string
		from, to string
		lock     func(string) string
		wantBins []string
		wantFmt  string
	}{
		{
			name:     "bin_renamed",
			from:     `bins   = ["torrent"]`,
			to:       `bins   = ["torrent-nox"]`,
			lock:     func(lock string) string { return lock },
			wantBins: []string{"torrent-nox"},
			wantFmt:  "binary",
		},
		{
			name:     "format_changed",
			from:     `format = "binary"`,
			to:       `format = "tar.gz"`,
			lock:     func(lock string) string { return strings.ReplaceAll(lock, "/torrent\"", "/torrent.tar.gz\"") },
			wantBins: []string{"torrent"},
			wantFmt:  "tar.gz",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newEngine(t)

			_, err := e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", URL: "/root/torrent", SHA256: ownSHA256})
			require.NoError(t, err)

			c, err := catalog.NewCatalog(fstest.MapFS{
				"torrent/recipe.toml":          {Data: []byte(strings.Replace(torrentRecipe, tt.from, tt.to, 1))},
				"torrent/versions.lock":        {Data: []byte(tt.lock(torrentLock))},
				"torrent/templates/build.conf": {Data: []byte("libtorrent={{variants.libtorrent}}\n")},
			})
			require.NoError(t, err)

			e, _, _ = withEngine(t, f)
			e.recipes = c

			plan, err := e.Doctor(t.Context(), torrentKey)
			require.NoError(t, err)
			assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))
			assert.Equal(t, []string{"torrent"}, plannedArtifact(t, plan).Bins)
			assert.Equal(t, "binary", string(plannedArtifact(t, plan).Format))

			// The same build named again keeps its layout, under its new name.
			plan, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "own", URL: "/root/torrent", SHA256: ownSHA256})
			require.NoError(t, err)
			assert.Equal(t, []string{"torrent"}, plannedArtifact(t, plan).Bins)
			assert.Equal(t, "binary", string(plannedArtifact(t, plan).Format))

			// Another build comes as the recipe's builds now do, from another
			// place or rebuilt in the same one.
			for _, other := range []Request{
				{URL: "/root/torrent-2", SHA256: ownSHA256},
				{URL: "/root/torrent", SHA256: strings.Repeat("5b", 32)},
			} {
				other.Recipe, other.Owner = "torrent", "ze0s"

				plan, err = e.Plan(t.Context(), other)
				require.NoError(t, err)
				assert.Equal(t, tt.wantBins, plannedArtifact(t, plan).Bins, "%s", other.URL)
				assert.Equal(t, tt.wantFmt, string(plannedArtifact(t, plan).Format), "%s", other.URL)
			}
		})
	}
}

func TestPlan_Custom_Errors(t *testing.T) {
	tests := []struct {
		name    string
		request Request
		wantErr string
	}{
		{
			name:    "no_sha256",
			request: Request{URL: ownURL},
			wantErr: "the build at " + ownURL + " needs its sha256, which brrito checks the download against",
		},
		{
			name:    "sha256_without_url",
			request: Request{SHA256: ownSHA256},
			wantErr: "a sha256 pins the build at a url, and no url was given",
		},
		{
			name:    "bad_sha256",
			request: Request{URL: ownURL, SHA256: "abc"},
			wantErr: "could not use the build at " + ownURL + ": sha256 must be 64 lowercase hex characters",
		},
		{
			name:    "http",
			request: Request{URL: "http://example.com/torrent", SHA256: ownSHA256},
			wantErr: "url 'http://example.com/torrent' is neither an https url nor an absolute path",
		},
		{
			name:    "relative_path",
			request: Request{URL: "torrent", SHA256: ownSHA256},
			wantErr: "url 'torrent' is neither an https url nor an absolute path",
		},
		{
			// The password stays out of the error.
			name:    "password",
			request: Request{URL: "https://ze0s:hunter2@example.com/torrent", SHA256: ownSHA256},
			wantErr: "url must not hold a user or a password: download the build and give its path",
		},
		{
			name:    "no_file",
			request: Request{URL: "https://example.com/", SHA256: ownSHA256},
			wantErr: "url 'https://example.com/' names no file",
		},
		{
			name:    "control_character",
			request: Request{URL: "/root/torrent\nok", SHA256: ownSHA256},
			wantErr: `url "/root/torrent\nok" holds a control character`,
		},
		{
			name:    "version_name",
			request: Request{Version: "../own", URL: ownURL, SHA256: ownSHA256},
			wantErr: "could not use the build at " + ownURL + ": version '../own' has characters outside letters, digits and . _ + ~ -",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _ := newEngine(t)

			tt.request.Recipe, tt.request.Owner = "torrent", "ze0s"

			_, err := e.Plan(t.Context(), tt.request)
			require.EqualError(t, err, tt.wantErr)
		})
	}
}
