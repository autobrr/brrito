package cli

import (
	"io/fs"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testBoxedPinned = "registry.example.com/demo/boxed@sha256:2222222222222222222222222222222222222222222222222222222222222222"

// leftover returns a machine whose torrent app was upgraded, which left
// the version before it in the store, with that directory and its size.
func leftover(t *testing.T) (*app, *host.Fake, string, int64) {
	t.Helper()

	a, f := newTestApp(t)

	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--version=5.3.0")

	names, err := f.ReadDir(storeDir + "/torrent")
	require.NoError(t, err)
	require.Len(t, names, 1)

	old := filepath.Join(storeDir, "torrent", names[0])

	// The entry is held on its version until it asks for the latest.
	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--version=latest")
	assert.Contains(t, mustRun(t, a, "upgrade"), "ze0s/torrent is moved from 5.3.0 to 5.3.1\n")

	size, err := store.TreeSize(f, old)
	require.NoError(t, err)
	require.Positive(t, size)

	return a, f, old, size
}

func TestGC(t *testing.T) {
	a, f, old, size := leftover(t)

	// Something in the store that brrito did not put there.
	require.NoError(t, f.WriteFile(storeDir+"/torrent/notes.txt", []byte("mine"), 0o644))

	bytes := strconv.FormatInt(size, 10)

	assert.Equal(t, "would remove artifact "+old+" ("+bytes+" B)\n"+
		"left "+storeDir+"/torrent/notes.txt: brrito did not make it\n"+
		"would free "+bytes+" B\n", mustRun(t, a, "gc", "--dry-run"))

	assert.JSONEq(t, `{
		"dry_run": true,
		"removed": [{"kind": "artifact", "id": "`+old+`", "bytes": `+bytes+`}],
		"kept": [],
		"left": [{"id": "`+storeDir+`/torrent/notes.txt", "reason": "brrito did not make it"}],
		"freed_bytes": `+bytes+`
	}`, mustRun(t, a, "gc", "--dry-run", "--output=json"))

	_, err := f.Stat(old)
	require.NoError(t, err)

	assert.Equal(t, "removed artifact "+old+" ("+bytes+" B)\n"+
		"left "+storeDir+"/torrent/notes.txt: brrito did not make it\n"+
		"freed "+bytes+" B\n", mustRun(t, a, "gc"))

	_, err = f.Stat(old)
	require.ErrorIs(t, err, fs.ErrNotExist)

	assert.Equal(t, "left "+storeDir+"/torrent/notes.txt: brrito did not make it\nnothing to remove\n", mustRun(t, a, "gc"))

	assert.JSONEq(t, `{
		"dry_run": false,
		"removed": [],
		"kept": [],
		"left": [{"id": "`+storeDir+`/torrent/notes.txt", "reason": "brrito did not make it"}],
		"freed_bytes": 0
	}`, mustRun(t, a, "gc", "-o", "json"))

	// The app is as it was.
	assert.Contains(t, mustRun(t, a, "doctor"), "ze0s/torrent: ok\n")

	_, err = run(t, a, "gc", "torrent")
	require.Error(t, err)
	assert.True(t, errors.IsInvalid(err))

	_, err = run(t, a, "gc", "--output=yaml")
	require.EqualError(t, err, "unsupported output 'yaml': must be text or json")
}

// A gc says what it kept for the undo of an apply that was cut off, and
// what Podman would not let go of.
func TestGC_KeptAndLeft(t *testing.T) {
	a, f, old, _ := leftover(t)

	mustRun(t, a, "install", "podman")
	mustRun(t, a, "install", "boxed", "--owner", "ze0s", "--source", "image", "--set", "data_root="+testHome)
	mustRun(t, a, "remove", "boxed")

	// Someone made a container of the image brrito pulled.
	f.HoldImage(testBoxedImage)

	// And an apply of the torrent app was killed after it took its notes.
	journal := `{"schema":1,"before":null,"steps":[{"kind":"artifact","id":"` + stateDir + `/instances/ze0s/torrent/current","attrs":{"app":"torrent","version":"5.3.1","dir":"` + old + `"},"snapshot":{"exists":true,"target":"` + old + `"}}]}`
	require.NoError(t, f.WriteFile(stateDir+"/instances/ze0s/torrent/journal.json", []byte(journal), 0o600))

	assert.Equal(t, "kept artifact "+old+": the journal of ze0s/torrent names it, from an apply that was cut off\n"+
		"left image "+testBoxedPinned+": a container uses it\n"+
		"nothing to remove\n", mustRun(t, a, "gc"))

	assert.JSONEq(t, `{
		"dry_run": false,
		"removed": [],
		"kept": [{"kind": "artifact", "id": "`+old+`", "instances": ["ze0s/torrent"]}],
		"left": [{"kind": "image", "id": "`+testBoxedPinned+`", "reason": "a container uses it"}],
		"freed_bytes": 0
	}`, mustRun(t, a, "gc", "--output=json"))
}

// A gc that could not finish prints what it removed, and fails.
func TestGC_Fails(t *testing.T) {
	a, f, old, _ := leftover(t)

	// An apply runs.
	unlock, err := state.NewRepo(f, stateDir).Lock()
	require.NoError(t, err)

	out, err := run(t, a, "gc")
	require.ErrorIs(t, err, host.ErrLocked)
	assert.Empty(t, out)
	assert.Equal(t, exitFailed, exitCode(err))

	require.NoError(t, unlock())

	// A state file that does not read stops a gc before it removes anything.
	path := stateDir + "/instances/ze0s/torrent/state.json"
	content := readFile(t, f, path)
	require.NoError(t, f.WriteFile(path, []byte("{"), 0o600))

	out, err = run(t, a, "gc")
	require.ErrorContains(t, err, "could not tell what instance ze0s/torrent uses, and so what is safe to remove")
	assert.Empty(t, out)

	_, err = f.Stat(old)
	require.NoError(t, err)

	require.NoError(t, f.WriteFile(path, []byte(content), 0o600))
	assert.Contains(t, mustRun(t, a, "gc"), "removed artifact "+old)
}

// A status says what a gc would free once that is more than a gigabyte,
// to a person and not to a program.
func TestStatus_Reclaimable(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "podman")
	mustRun(t, a, "install", "demo", "--owner=ze0s")
	mustRun(t, a, "install", "boxed", "--owner", "ze0s", "--source", "image", "--set", "data_root="+testHome)

	const status = `Instance: ze0s/demo
Recipe:   demo
Source:   prebuilt
Version:  2.0.0
Unit:     brrito-demo.service, active, enabled
Health:   healthy at http://127.0.0.1:7474/healthz
Inputs:
  port = 7474
`

	// The image is large, and an instance runs it.
	f.SetImageSize(testBoxedImage, 2_500_000_000)
	assert.Equal(t, status, mustRun(t, a, "status", "demo"))

	mustRun(t, a, "remove", "boxed")
	assert.Equal(t, status+"\nbrrito gc would free 2.5 GB\n", mustRun(t, a, "status", "demo"))

	out := mustRun(t, a, "status", "demo", "--output=json")
	assert.NotContains(t, out, "gc")
	assert.Len(t, lines(out), 1)

	// At a gigabyte and under, a status says nothing of it.
	f.SetImageSize(testBoxedImage, 1_000_000_000)
	assert.Equal(t, status, mustRun(t, a, "status", "demo"))

	f.SetImageSize(testBoxedImage, 2_500_000_000)
	assert.Contains(t, mustRun(t, a, "gc"), "freed 2.5 GB\n")
	assert.Equal(t, status, mustRun(t, a, "status", "demo"))

	// A status still answers when what is left over cannot be added up.
	path := stateDir + "/instances/ze0s/demo/journal.json"
	require.NoError(t, f.WriteFile(path, []byte("{"), 0o600))
	assert.Equal(t, status, mustRun(t, a, "status", "demo"))
}

func TestFormatBytes(t *testing.T) {
	tests := []struct {
		bytes int64
		want  string
	}{
		{bytes: 0, want: "0 B"},
		{bytes: 999, want: "999 B"},
		{bytes: 1000, want: "1.0 kB"},
		{bytes: 1500, want: "1.5 kB"},
		{bytes: 9_949, want: "9.9 kB"},
		{bytes: 9_950, want: "10 kB"},
		{bytes: 25_400_000, want: "25 MB"},
		{bytes: 999_499_999, want: "999 MB"},
		{bytes: 999_500_000, want: "1.0 GB"},
		{bytes: 2_500_000_000, want: "2.5 GB"},
		{bytes: 1_200_000_000_000, want: "1.2 TB"},
		{bytes: 5_000_000_000_000_000, want: "5000 TB"},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, formatBytes(tt.bytes), tt.bytes)
	}
}
