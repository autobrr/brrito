package build

import (
	"context"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sweepWork = "/var/lib/brrito/cache/build"
	sweepLogs = "/var/lib/brrito/builds"

	sweepKeptLog = sweepLogs + "/forge/1.1.0-aaaaaaaaaaaa.log"
	sweepOldLog  = sweepLogs + "/forge/1.0.0-bbbbbbbbbbbb.log"
	sweepLastLog = sweepLogs + "/anvil/2.0.0-cccccccccccc.log"
)

func sweepBuilder(t *testing.T) (*Builder, *host.Fake) {
	t.Helper()

	f := host.NewFake()

	for name, size := range map[string]int{
		sweepWork + "/tree/src/forge/main.c": 400,
		sweepWork + "/patches/forge/a.patch": 20,
		sweepWork + "/packages":              30,
		sweepWork + "/core":                  1,
		sweepKeptLog:                         50,
		sweepOldLog:                          60,
		sweepLastLog:                         70,
		// No log of a build: a name that is no build's, and one that is
		// with another ending.
		sweepLogs + "/forge/notes.log":                1,
		sweepLogs + "/forge/1.0.0-bbbbbbbbbbbb.log.1": 1,
		sweepLogs + "/README":                         1,
	} {
		require.NoError(t, f.MkdirAll(name[:len(name)-len(baseName(name))-1], 0o755))
		require.NoError(t, f.WriteFile(name, make([]byte, size), 0o644))
	}

	// A directory in place of a log.
	require.NoError(t, f.MkdirAll(sweepLogs+"/forge/3.0.0-dddddddddddd.log", 0o755))

	artifacts := store.NewStore(f, nil, "/opt/brrito/store", "/var/lib/brrito/cache")

	return NewBuilder(f, artifacts, sweepWork, sweepLogs), f
}

func baseName(name string) string {
	for n := len(name) - 1; n >= 0; n-- {
		if name[n] == '/' {
			return name[n+1:]
		}
	}

	return name
}

func keptBuild(app, id string) bool {
	return app == "forge" && id == "1.1.0-aaaaaaaaaaaa"
}

func TestBuilder_Sweep(t *testing.T) {
	wantRemoved := []store.Swept{
		{Kind: KindWork, Path: sweepWork + "/patches", Bytes: 20},
		{Kind: KindWork, Path: sweepWork + "/tree", Bytes: 400},
		{Kind: KindLog, Path: sweepLastLog, Bytes: 70},
		{Kind: KindLog, Path: sweepOldLog, Bytes: 60},
	}

	wantLeft := []store.Left{
		{Path: sweepWork + "/core", Reason: notOurs},
		{Path: sweepLogs + "/README", Reason: notOurs},
		{Path: sweepLogs + "/forge/1.0.0-bbbbbbbbbbbb.log.1", Reason: notOurs},
		{Path: sweepLogs + "/forge/3.0.0-dddddddddddd.log", Reason: notOurs},
		{Path: sweepLogs + "/forge/notes.log", Reason: notOurs},
	}

	t.Run("dry_run", func(t *testing.T) {
		b, f := sweepBuilder(t)

		swept, err := b.Sweep(t.Context(), keptBuild, true)
		require.NoError(t, err)
		assert.ElementsMatch(t, wantRemoved, swept.Removed)
		assert.ElementsMatch(t, wantLeft, swept.Left)

		// Nothing is ended and nothing removed.
		assert.Empty(t, f.Ended())

		for _, removed := range wantRemoved {
			_, err := f.Stat(removed.Path)
			require.NoError(t, err, removed.Path)
		}
	})

	t.Run("removes", func(t *testing.T) {
		b, f := sweepBuilder(t)
		f.PutPackage("podman", false)

		swept, err := b.Sweep(t.Context(), keptBuild, false)
		require.NoError(t, err)
		assert.ElementsMatch(t, wantRemoved, swept.Removed)
		assert.ElementsMatch(t, wantLeft, swept.Left)

		// The unit and the container of a build that was killed are ended
		// once, before the tree goes.
		assert.Equal(t, []string{unitName, containerName}, f.Ended())

		// The list of packages waits for the next build.
		work, err := f.ReadDir(sweepWork)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"core", "packages"}, work)

		// The app with no log left has no directory left.
		apps, err := f.ReadDir(sweepLogs)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"README", "forge"}, apps)

		_, err = f.Stat(sweepKeptLog)
		require.NoError(t, err)
	})

	// With no work directory left there is no build to end, and a machine
	// that never built has neither directory.
	t.Run("nothing_left", func(t *testing.T) {
		f := host.NewFake()
		b := NewBuilder(f, store.NewStore(f, nil, "/opt/brrito/store", "/var/lib/brrito/cache"), sweepWork, sweepLogs)

		swept, err := b.Sweep(t.Context(), keptBuild, false)
		require.NoError(t, err)
		assert.Empty(t, swept.Removed)
		assert.Empty(t, swept.Left)
		assert.Empty(t, f.Ended())

		require.NoError(t, f.MkdirAll(sweepWork, 0o755))
		require.NoError(t, f.WriteFile(sweepWork+"/packages", nil, 0o644))

		swept, err = b.Sweep(t.Context(), keptBuild, false)
		require.NoError(t, err)
		assert.Empty(t, swept.Removed)
		assert.Empty(t, f.Ended())
	})
}

// brokenPodman is a machine whose Podman cannot remove a container.
type brokenPodman struct {
	*host.Fake
}

func (h *brokenPodman) EndContainer(context.Context, string) error {
	return errors.New("podman rm exited 125")
}

// A container that may still write into the tree keeps the tree: the sweep
// fails before it removes any of it.
func TestBuilder_Sweep_CannotEnd(t *testing.T) {
	b, f := sweepBuilder(t)
	b.host = &brokenPodman{Fake: f}

	swept, err := b.Sweep(t.Context(), keptBuild, false)
	require.EqualError(t, err, "could not stop a build that was left running: podman rm exited 125")
	assert.Empty(t, swept.Removed)

	_, err = f.Stat(sweepWork + "/tree/src/forge/main.c")
	require.NoError(t, err)
}
