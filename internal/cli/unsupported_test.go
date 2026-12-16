package cli

import (
	"io/fs"
	"testing"

	"github.com/autobrr/brrito/internal/desired"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A recipe that does not install on the machine's release is a request
// brrito cannot meet, from every command that would install it, and none of
// them leaves an instance or an entry for it.
func TestInstall_Unsupported(t *testing.T) {
	const wantErr = "recipe web does not install on ubuntu-22.04: it ships an nginx too old for the app"

	a, f := newTestApp(t)
	require.NoError(t, f.MkdirAll("/etc", 0o755))
	require.NoError(t, f.WriteFile("/etc/os-release", []byte("ID=ubuntu\nVERSION_ID=\"22.04\"\n"), 0o644))

	for _, args := range [][]string{
		{"install", "web"},
		{"install", "web", "--dry-run"},
		{"install", "web", "--output=json"},
	} {
		out, err := run(t, a, args...)
		require.ErrorContains(t, err, wantErr, "%v", args)
		assert.Equal(t, exitInvalid, exitCode(err), "%v", args)
		assert.Empty(t, out, "%v", args)
	}

	_, err := f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.Equal(t, "NAME  OWNER  RECIPE  VERSION  STATE\n", mustRun(t, a, "list"))
	assert.Zero(t, f.Unit(testWebUnit).Starts, "nothing started the unit")

	// A file that lists it gets the others installed, and says what it
	// could not do.
	writeDesired(t, f, desiredPath, `schema = 1

[[instance]]
recipe = 'web'

[[instance]]
recipe = 'demo'
owner  = 'ze0s'
`)

	_, err = run(t, a, "apply", "--dry-run")
	require.ErrorContains(t, err, wantErr)
	assert.Equal(t, exitInvalid, exitCode(err))

	_, err = run(t, a, "apply")
	require.ErrorContains(t, err, wantErr)
	assert.Equal(t, exitInvalid, exitCode(err))

	assert.Contains(t, mustRun(t, a, "list"), "demo  ze0s")
	assert.NotContains(t, mustRun(t, a, "list"), "web")
	assert.Equal(t, []desired.Instance{{Recipe: "web"}, {Recipe: "demo", Owner: "ze0s"}}, readDesired(t, f))
}

// On a release the recipe does not name, it installs as any other.
func TestInstall_Unsupported_AnotherRelease(t *testing.T) {
	a, f := newTestApp(t)
	require.NoError(t, f.MkdirAll("/etc", 0o755))
	require.NoError(t, f.WriteFile("/etc/os-release", []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644))

	assert.Contains(t, mustRun(t, a, "install", "web"), "web is installed\n")
}
