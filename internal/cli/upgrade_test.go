package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testTorrentLink = "/var/lib/brrito/instances/ze0s/torrent/current"

func TestUpgrade(t *testing.T) {
	a, f := newTestApp(t)

	// A machine with nothing on it has nothing to upgrade.
	assert.Empty(t, mustRun(t, a, "upgrade"))

	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")

	// The version the install named holds the app where it is, and the
	// upgrade says why it did nothing.
	assert.Equal(t, `ze0s/torrent is up to date on 5.3.0
ze0s/torrent is held from 5.3.1 by its version in /etc/brrito/brrito.toml
`, mustRun(t, a, "upgrade"))

	// A program reads the same from the plan.
	assert.Contains(t, mustRun(t, a, "upgrade", "-o", "json"), `"version":"5.3.0","held_from":"5.3.1"`)

	// No install or apply moves the app to a version its entry allows:
	// that is the upgrade's to do.
	out := mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "latest")
	assert.Equal(t, "ze0s/torrent 5.3.0 libtorrent=2.1 is up to date\n", out)
	assert.Equal(t, "ze0s/torrent 5.3.0 libtorrent=2.1 is up to date\n", mustRun(t, a, "apply"))

	out = mustRun(t, a, "upgrade", "--dry-run")
	assert.Contains(t, out, "ze0s/torrent 5.3.1 libtorrent=2.1\n  update artifact "+testTorrentLink+"\n")

	before, err := f.Readlink(testTorrentLink)
	require.NoError(t, err)

	out = mustRun(t, a, "upgrade", "--dry-run", "-o", "json")
	assert.Contains(t, out, `"version":"5.3.1","running":"5.3.0"`)

	still, err := f.Readlink(testTorrentLink)
	require.NoError(t, err)
	assert.Equal(t, before, still, "a dry run moves nothing")

	out = mustRun(t, a, "upgrade")
	assert.Equal(t, []string{
		"update artifact " + testTorrentLink,
		"restart unit brrito-torrent.service",
		"ze0s/torrent is moved from 5.3.0 to 5.3.1",
	}, lines(out))

	after, err := f.Readlink(testTorrentLink)
	require.NoError(t, err)
	assert.NotEqual(t, before, after)

	// The entry is the user's, and an upgrade leaves it as it is.
	assert.Equal(t, []desired.Instance{{Recipe: "torrent", Owner: "ze0s", Version: "latest"}}, readDesired(t, f))

	assert.Equal(t, "ze0s/torrent is up to date on 5.3.1\n", mustRun(t, a, "upgrade"))
	assert.Equal(t, "ze0s/torrent is up to date on 5.3.1\n", mustRun(t, a, "upgrade", "torrent"))
	assert.Equal(t, "ze0s/torrent 5.3.1 libtorrent=2.1 is up to date\n", mustRun(t, a, "upgrade", "--dry-run"))

	// A program gets the plan of an app that stayed too, with no version
	// it ran before.
	out = mustRun(t, a, "upgrade", "-o", "json")
	assert.Contains(t, out, `"version":"5.3.1"`)
	assert.Contains(t, out, `"changes":false`)
	assert.NotContains(t, out, `"running"`)
	assert.Len(t, lines(out), 1)
}

// With --output=json the plan follows the events of the app it is of.
func TestUpgrade_JSON(t *testing.T) {
	a, _ := newTestApp(t)

	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "latest")

	out := lines(mustRun(t, a, "upgrade", "-o", "json"))
	require.NotEmpty(t, out)

	for _, event := range out[:len(out)-1] {
		assert.Contains(t, event, `"type":`)
	}

	assert.Contains(t, out[len(out)-1], `"version":"5.3.1","running":"5.3.0"`)
}

// An app keeps its variant through an upgrade, and with it the newest
// version built for it.
func TestUpgrade_Variant(t *testing.T) {
	a, _ := newTestApp(t)

	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--set", "libtorrent=1.2")
	assert.Equal(t, "ze0s/torrent is up to date on 5.3.0\n", mustRun(t, a, "upgrade"))
}

func TestUpgrade_LeftAlone(t *testing.T) {
	a, f := newTestApp(t)

	archive := testArchive(t)
	hash := sha256.Sum256(archive)

	require.NoError(t, f.MkdirAll("/root", 0o700))
	require.NoError(t, f.WriteFile("/root/demo.tar.gz", archive, 0o600))

	mustRun(t, a, "install", "web")
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--url=/root/demo.tar.gz", "--sha256="+hex.EncodeToString(hash[:]))
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "latest")

	// An entry of an app that is not installed yet is the apply's.
	entries := readDesired(t, f)
	writeDesired(t, f, desiredPath, readFile(t, f, desiredPath)+"\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\nname = \"second\"\n")

	out := mustRun(t, a, "upgrade")
	assert.Equal(t, []string{
		"web comes as a package, which apt upgrades",
		"ze0s/demo runs a build of your own, which only --url or --version changes",
		"ze0s/second is not installed, and brrito apply installs it",
		"update artifact " + testTorrentLink,
		"restart unit brrito-torrent.service",
		"ze0s/torrent is moved from 5.3.0 to 5.3.1",
	}, lines(out))

	assert.Equal(t, []string{"web", "demo", "torrent"}, listed(t, a))
	assert.Len(t, readDesired(t, f), len(entries)+1)

	// Named, the same is said of the one app.
	assert.Equal(t, "web comes as a package, which apt upgrades\n", mustRun(t, a, "upgrade", "web"))
	assert.Equal(t, "ze0s/demo runs a build of your own, which only --url or --version changes\n", mustRun(t, a, "upgrade", "ze0s/demo"))
}

func TestUpgrade_Names(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "latest")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--name", "other", "--version", "5.3.0")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--name", "other", "--version", "latest")

	// A name that is not installed is refused before anything moves.
	_, err := run(t, a, "upgrade", "torrent", "missing")
	require.ErrorContains(t, err, "could not find instance: missing")
	assert.True(t, errors.IsInvalid(err))

	out := mustRun(t, a, "upgrade", "other")
	assert.Contains(t, out, "ze0s/other is moved from 5.3.0 to 5.3.1\n")
	assert.NotContains(t, out, "ze0s/torrent")

	// An instance the file does not list is one the next apply removes.
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"torrent\"\nowner = \"ze0s\"\nname = \"other\"\n")

	_, err = run(t, a, "upgrade", "torrent")
	require.EqualError(t, err, "instance ze0s/torrent is not in /etc/brrito/brrito.toml: brrito install adds it")
	assert.True(t, errors.IsInvalid(err))

	// With no name it is left out, which the upgrade says, and stays on its
	// version.
	assert.Equal(t, `ze0s/torrent is not in /etc/brrito/brrito.toml, and is left as it is
ze0s/other is up to date on 5.3.1
`, mustRun(t, a, "upgrade"))
	assert.Contains(t, mustRun(t, a, "status", "torrent"), "Version:  5.3.0\n")
}

// A machine that brrito set up before it kept the file gets the file at its
// first upgrade, and no entry of it holds an app on what it runs.
func TestUpgrade_FirstFile(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")
	require.NoError(t, f.Remove(desiredPath))

	// A dry run writes no file.
	assert.Contains(t, mustRun(t, a, "upgrade", "--dry-run"), "ze0s/torrent 5.3.1 libtorrent=2.1\n")

	_, err := f.Stat(desiredPath)
	require.Error(t, err)

	assert.Contains(t, mustRun(t, a, "upgrade"), "ze0s/torrent is moved from 5.3.0 to 5.3.1\n")
	assert.Equal(t, []desired.Instance{{Recipe: "torrent", Owner: "ze0s"}}, readDesired(t, f))
}

// What else the entry asks for is applied with the upgrade, as an apply
// does, and an entry that is refused leaves the others to run.
func TestUpgrade_AppliesTheEntry(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner", "ze0s")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")

	writeDesired(t, f, desiredPath, `schema = 1

[[instance]]
recipe = "demo"
owner = "ze0s"

[instance.set]
port = 7480

[[instance]]
recipe = "torrent"
owner = "ze0s"
version = "5.4"
`)

	out, err := run(t, a, "upgrade")
	require.EqualError(t, err, "recipe torrent has no version 5.4")
	assert.True(t, errors.IsInvalid(err))
	assert.Contains(t, out, "ze0s/demo stays on 2.0.0, and is changed as /etc/brrito/brrito.toml asks\n")
	assert.Contains(t, readFile(t, f, testConfig+"/managed.conf"), "port=7480\n")
}

// An entry that would move its app down is refused, and the apps after it
// are still upgraded.
func TestUpgrade_NeverDown(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "torrent", "--owner", "ze0s")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--name", "other", "--version", "5.3.0")

	writeDesired(t, f, desiredPath, `schema = 1

[[instance]]
recipe = "torrent"
owner = "ze0s"
version = "5.3.0"

[[instance]]
recipe = "torrent"
owner = "ze0s"
name = "other"
`)

	out, err := run(t, a, "upgrade")
	require.EqualError(t, err, "instance ze0s/torrent runs 5.3.1, and its version 5.3.0 allows 5.3.0 at most: an upgrade moves no app to an older version, which brrito install --version does")
	assert.True(t, errors.IsInvalid(err))
	assert.Contains(t, out, "ze0s/other is moved from 5.3.0 to 5.3.1\n")
	assert.Contains(t, mustRun(t, a, "status", "torrent"), "Version:  5.3.1\n")

	// The install is what moves it down.
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")
	assert.Contains(t, mustRun(t, a, "status", "torrent"), "Version:  5.3.0\n")
}

// An entry that names a build of the user's own is the apply's to install,
// though the app still runs a version of the lock.
func TestUpgrade_EntryWithURL(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")

	writeDesired(t, f, desiredPath, `schema = 1

[[instance]]
recipe = "torrent"
owner = "ze0s"
url = "https://example.com/own/torrent.tar.gz"
sha256 = "0000000000000000000000000000000000000000000000000000000000000000"
`)

	assert.Equal(t, "ze0s/torrent runs a build of your own, which only --url or --version changes\n", mustRun(t, a, "upgrade"))
	assert.Contains(t, mustRun(t, a, "status", "torrent"), "Version:  5.3.0\n")
}

// A canceled upgrade starts no other app, and names those it left.
func TestUpgrade_Canceled(t *testing.T) {
	a, _ := newTestApp(t)

	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "5.3.0")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--version", "latest")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--name", "other", "--version", "5.3.0")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--name", "other", "--version", "latest")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--name", "third", "--version", "5.3.0")
	mustRun(t, a, "install", "torrent", "--owner", "ze0s", "--name", "third", "--version", "latest")

	e, err := a.engine()
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	a.engine = func() (engineService, error) { return cancelAfterInstall{engineService: e, cancel: cancel}, nil }

	command := newRootCommand(a)
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"upgrade"})

	err = execute(ctx, command)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualError(t, err, "upgraded none of ze0s/other, ze0s/third: context canceled")

	a.engine = func() (engineService, error) { return e, nil }

	assert.Contains(t, mustRun(t, a, "status", "torrent"), "Version:  5.3.1\n")
	assert.Contains(t, mustRun(t, a, "status", "other"), "Version:  5.3.0\n")
	assert.Contains(t, mustRun(t, a, "status", "third"), "Version:  5.3.0\n")
}
