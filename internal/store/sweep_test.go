package store

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sweepKept     = testAppDir + "/1.92.0-aaaaaaaaaaaa"
	sweepUnused   = testAppDir + "/1.91.0-bbbbbbbbbbbb"
	sweepStaging  = testAppDir + "/1.93.0-cccccccccccc.partial"
	sweepOnlyApp  = testDir + "/qui"
	sweepOnly     = sweepOnlyApp + "/1.0.0-dddddddddddd"
	sweepSources  = testCache + "/sources"
	sweepStranger = testAppDir + "/1.92.0-aaaaaaaaaaaa.bak"
)

// sweepFixture is a store with an artifact in use, one nothing uses, what a
// kill left, and entries the store never made.
func sweepFixture(t *testing.T) *host.Fake {
	t.Helper()

	f := host.NewFake()

	for name, size := range map[string]int{
		sweepKept + "/files/autobrr":       1000,
		sweepUnused + "/files/autobrr":     700,
		sweepUnused + "/files/docs/README": 30,
		sweepStaging + "/files/autobrr":    5,
		sweepOnly + "/files/qui":           40,
		sweepStranger + "/files/autobrr":   9,

		testDownloads + "/" + strings.Repeat("a", 64):              100,
		testDownloads + "/" + strings.Repeat("b", 64) + ".partial": 10,
		testDownloads + "/notes.txt":                               1,
		sweepSources + "/" + strings.Repeat("c", 64):               2000,
		sweepSources + "/" + strings.Repeat("D", 64):               1,
		testCache + "/elsewhere/file":                              1,
	} {
		require.NoError(t, f.MkdirAll(parent(name), 0o755))
		require.NoError(t, f.WriteFile(name, make([]byte, size), 0o644))
	}

	// The link every artifact has to its program.
	require.NoError(t, f.MkdirAll(sweepUnused+"/bin", 0o755))
	require.NoError(t, f.Symlink("../files/autobrr", sweepUnused+"/bin/autobrr"))

	// A directory in place of a download, a file in place of an app, and a
	// link in place of an app, to a directory that holds what looks like
	// an artifact.
	require.NoError(t, f.MkdirAll(testDownloads+"/"+strings.Repeat("e", 64), 0o755))
	require.NoError(t, f.WriteFile(testDir+"/README", nil, 0o644))
	require.NoError(t, f.MkdirAll("/srv/theirs/1.0.0-ffffffffffff", 0o755))
	require.NoError(t, f.Symlink("/srv/theirs", testDir+"/linked"))

	return f
}

func parent(name string) string {
	return name[:strings.LastIndex(name, "/")]
}

func keepOne(dir string) bool {
	return dir == sweepKept
}

func TestStore_Sweep(t *testing.T) {
	wantRemoved := []Swept{
		{Kind: KindArtifact, Path: sweepUnused, Bytes: 700 + 30 + int64(len("../files/autobrr"))},
		{Kind: KindStaging, Path: sweepStaging, Bytes: 5},
		{Kind: KindArtifact, Path: sweepOnly, Bytes: 40},
		{Kind: KindDownload, Path: testDownloads + "/" + strings.Repeat("a", 64), Bytes: 100},
		{Kind: KindDownload, Path: testDownloads + "/" + strings.Repeat("b", 64) + ".partial", Bytes: 10},
		{Kind: KindSource, Path: sweepSources + "/" + strings.Repeat("c", 64), Bytes: 2000},
	}

	wantLeft := []Left{
		{Path: testDir + "/README", Reason: notOurs},
		{Path: sweepStranger, Reason: notOurs},
		{Path: testDir + "/linked", Reason: notOurs},
		{Path: testDownloads + "/" + strings.Repeat("e", 64), Reason: notOurs},
		{Path: testDownloads + "/notes.txt", Reason: notOurs},
		// A sha256 is lowercase wherever brrito writes one.
		{Path: sweepSources + "/" + strings.Repeat("D", 64), Reason: notOurs},
	}

	t.Run("dry_run", func(t *testing.T) {
		f := sweepFixture(t)
		s := NewStore(f, nil, testDir, testCache)

		before := tree(t, f, "/")

		swept, err := s.Sweep(t.Context(), keepOne, true)
		require.NoError(t, err)
		assert.ElementsMatch(t, wantRemoved, swept.Removed)
		assert.ElementsMatch(t, wantLeft, swept.Left)
		assert.Equal(t, before, tree(t, f, "/"))
	})

	t.Run("removes", func(t *testing.T) {
		f := sweepFixture(t)
		s := NewStore(f, nil, testDir, testCache)

		swept, err := s.Sweep(t.Context(), keepOne, false)
		require.NoError(t, err)
		assert.ElementsMatch(t, wantRemoved, swept.Removed)
		assert.ElementsMatch(t, wantLeft, swept.Left)

		// The app that lost its last artifact lost its directory, and the
		// one that keeps one, or anything else, did not.
		assert.ElementsMatch(t, []string{"README", "autobrr", "linked"}, names(t, f, testDir))
		assert.ElementsMatch(t, []string{"1.92.0-aaaaaaaaaaaa", "1.92.0-aaaaaaaaaaaa.bak"}, names(t, f, testAppDir))
		assert.ElementsMatch(t, []string{strings.Repeat("e", 64), "notes.txt"}, names(t, f, testDownloads))
		assert.Equal(t, []string{strings.Repeat("D", 64)}, names(t, f, sweepSources))

		// What a link in the store leads to is not the store's.
		assert.Equal(t, []string{"1.0.0-ffffffffffff"}, names(t, f, "/srv/theirs"))
		// And the cache outside the two directories is not looked at.
		assert.Equal(t, []string{"file"}, names(t, f, testCache+"/elsewhere"))

		again, err := s.Sweep(t.Context(), keepOne, false)
		require.NoError(t, err)
		assert.Empty(t, again.Removed)
	})

	// Staging goes whatever the artifact it was for: nothing is being
	// stored while the caller holds the lock.
	t.Run("staging_of_a_kept_artifact", func(t *testing.T) {
		f := host.NewFake()
		s := NewStore(f, nil, testDir, testCache)

		require.NoError(t, f.MkdirAll(sweepKept+"/files", 0o755))
		require.NoError(t, f.MkdirAll(sweepKept+".partial/files", 0o755))

		swept, err := s.Sweep(t.Context(), keepOne, false)
		require.NoError(t, err)
		assert.Equal(t, []Swept{{Kind: KindStaging, Path: sweepKept + ".partial"}}, swept.Removed)
		assert.Equal(t, []string{"1.92.0-aaaaaaaaaaaa"}, names(t, f, testAppDir))
	})

	t.Run("no_store", func(t *testing.T) {
		s := NewStore(host.NewFake(), nil, testDir, testCache)

		swept, err := s.Sweep(t.Context(), keepOne, false)
		require.NoError(t, err)
		assert.Empty(t, swept.Removed)
		assert.Empty(t, swept.Left)
	})

	t.Run("canceled", func(t *testing.T) {
		f := sweepFixture(t)
		s := NewStore(f, nil, testDir, testCache)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		before := tree(t, f, "/")

		swept, err := s.Sweep(ctx, keepOne, false)
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, swept.Removed)
		assert.Equal(t, before, tree(t, f, "/"))
	})
}

// failingRemove is a machine that cannot remove what is at one path.
type failingRemove struct {
	*host.Fake

	path string
}

func (h *failingRemove) RemoveAll(name string) error {
	if _, err := h.Lstat(name); err == nil && name == h.path {
		return errors.New("device or resource busy")
	}

	return h.Fake.RemoveAll(name)
}

// A sweep that fails says what it removed until then. The artifact it could
// not remove is under its staging name by then, where Add takes it for no
// artifact and the next sweep removes it.
func TestStore_Sweep_RemoveFails(t *testing.T) {
	const staging = sweepOnly + ".partial"

	f := sweepFixture(t)
	s := NewStore(&failingRemove{Fake: f, path: staging}, nil, testDir, testCache)

	swept, err := s.Sweep(t.Context(), keepOne, false)
	require.EqualError(t, err, "could not remove artifact: "+sweepOnly+": device or resource busy")
	assert.Equal(t, []Swept{
		{Kind: KindArtifact, Path: sweepUnused, Bytes: 700 + 30 + int64(len("../files/autobrr"))},
		{Kind: KindStaging, Path: sweepStaging, Bytes: 5},
	}, swept.Removed)

	_, err = f.Stat(sweepOnly)
	require.ErrorIs(t, err, fs.ErrNotExist)

	_, err = f.Stat(staging)
	require.NoError(t, err)

	swept, err = NewStore(f, nil, testDir, testCache).Sweep(t.Context(), keepOne, false)
	require.NoError(t, err)
	assert.Contains(t, kinds(swept), KindStaging+" "+staging)

	_, err = f.Stat(staging)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// What a killed Add left under an artifact's staging name is not in the way
// of removing the artifact.
func TestStore_Sweep_StagingInTheWay(t *testing.T) {
	f := sweepFixture(t)
	require.NoError(t, f.MkdirAll(sweepOnly+".partial/bin", 0o755))

	swept, err := NewStore(f, nil, testDir, testCache).Sweep(t.Context(), keepOne, false)
	require.NoError(t, err)
	assert.Contains(t, kinds(swept), KindArtifact+" "+sweepOnly)

	for _, gone := range []string{sweepOnly, sweepOnly + ".partial"} {
		_, err = f.Stat(gone)
		require.ErrorIs(t, err, fs.ErrNotExist, gone)
	}
}

// kinds lists what a sweep removed, each as its kind and its path.
func kinds(swept Sweep) []string {
	out := make([]string, 0, len(swept.Removed))

	for _, removed := range swept.Removed {
		out = append(out, removed.Kind+" "+removed.Path)
	}

	return out
}

func TestTreeSize(t *testing.T) {
	f := host.NewFake()

	require.NoError(t, f.MkdirAll("/tree/sub", 0o755))
	require.NoError(t, f.WriteFile("/tree/a", make([]byte, 10), 0o644))
	require.NoError(t, f.WriteFile("/tree/sub/b", make([]byte, 5), 0o644))
	require.NoError(t, f.WriteFile("/big", make([]byte, 1000), 0o644))
	// A link counts as itself, and not as what it leads to.
	require.NoError(t, f.Symlink("/big", "/tree/sub/link"))

	size, err := TreeSize(f, "/tree")
	require.NoError(t, err)
	assert.Equal(t, int64(10+5+len("/big")), size)

	size, err = TreeSize(f, "/big")
	require.NoError(t, err)
	assert.Equal(t, int64(1000), size)

	_, err = TreeSize(f, "/missing")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestIsID(t *testing.T) {
	a := Artifact{App: "autobrr", Version: "1.92.0", SHA256: strings.Repeat("a", 64), Format: FormatTarGz, Bins: []string{"autobrr"}}
	b := Build{App: "autobrr", Version: "5.3.1_v2.1+b~1", Hash: strings.Repeat("b", 64), Bins: []string{"bin/autobrr"}}

	assert.True(t, IsID(a.ID()))
	assert.True(t, IsID(b.ID()))

	for _, name := range []string{"1.92.0", "1.92.0-aaaaaaaaaaa", "1.92.0-AAAAAAAAAAAA", "-aaaaaaaaaaaa", "1.92.0-aaaaaaaaaaaa.partial", "a/b-aaaaaaaaaaaa", ""} {
		assert.False(t, IsID(name), name)
	}

	assert.True(t, IsApp("autobrr"))
	assert.False(t, IsApp("Their Files"))
	assert.False(t, IsApp(".."))
}
