package cli

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The site app requires a gateway, and is listed ahead of the web app that
// provides one.
const requiresFile = `schema = 1

[[instance]]
recipe = "demo"
owner = "ze0s"

[[instance]]
recipe = "site"
owner = "ze0s"

[[instance]]
recipe = "web"
`

// order returns where each of the lines starts in out, and fails when one is
// missing.
func order(t *testing.T, out string, lines ...string) []int {
	t.Helper()

	at := make([]int, 0, len(lines))

	for _, line := range lines {
		n := strings.Index(out, line)
		require.GreaterOrEqual(t, n, 0, "%q is not in:\n%s", line, out)

		at = append(at, n)
	}

	return at
}

func TestApply_Requires(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, desiredPath, requiresFile)

	// The provider goes ahead of the app that requires it, and the rest keep
	// the order of the file.
	out := mustRun(t, a, "apply", "--dry-run")
	assert.IsIncreasing(t, order(t, out, "ze0s/demo 2.0.0\n", "web\n", "ze0s/site 2.0.0\n"))

	out = mustRun(t, a, "apply")
	assert.IsIncreasing(t, order(t, out, "ze0s/demo 2.0.0 is installed\n", "web is installed\n", "ze0s/site 2.0.0 is installed\n"))

	// The file is the user's, and stays in their order.
	assert.Equal(t, requiresFile, readFile(t, f, desiredPath))
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}, {Recipe: "site", Owner: "ze0s"}, {Recipe: "web"}}, readDesired(t, f))

	// A file that lists none of them removes the site ahead of the gateway
	// it requires.
	writeDesired(t, f, desiredPath, "schema = 1\n")

	out = mustRun(t, a, "apply", "--dry-run")
	assert.IsIncreasing(t, order(t, out, "remove ze0s/site\n", "remove web\n"))

	out = mustRun(t, a, "apply")
	assert.IsIncreasing(t, order(t, out, "ze0s/site is removed\n", "web is removed\n"))
	assert.Empty(t, listed(t, a))
}

// An app whose requirement nothing meets is refused alone, as bad input, and
// the others are applied.
func TestApply_Requires_Unmet(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"site\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n")

	_, err := run(t, a, "apply")
	require.EqualError(t, err, "recipe site requires gateway, which nothing installed provides to ze0s/site: install web first")
	assert.True(t, errors.IsInvalid(err))
	assert.Equal(t, []string{"demo"}, listed(t, a))
}

func TestInstallAndRemove_Requires(t *testing.T) {
	a, f := newTestApp(t)

	_, err := run(t, a, "install", "site", "--owner=ze0s")
	require.ErrorContains(t, err, "recipe site requires gateway")
	assert.True(t, errors.IsInvalid(err))

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)

	mustRun(t, a, "install", "web")
	mustRun(t, a, "install", "site", "--owner=ze0s")

	// The gateway stays, on the machine and in the file, while an app
	// requires it.
	_, err = run(t, a, "remove", "web")
	require.ErrorContains(t, err, "ze0s/site requires gateway, which web alone provides: remove ze0s/site first")
	assert.True(t, errors.IsInvalid(err))
	assert.Equal(t, []string{"web", "site"}, listed(t, a))
	assert.Equal(t, []desired.Instance{{Recipe: "web"}, {Recipe: "site", Owner: "ze0s"}}, readDesired(t, f))

	mustRun(t, a, "remove", "site")
	mustRun(t, a, "remove", "web")
	assert.Empty(t, listed(t, a))
}

// A file that drops the gateway and keeps the app that requires it is
// refused the same way by the dry run and by the apply.
func TestApply_Requires_ProviderDropped(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "web")
	mustRun(t, a, "install", "site", "--owner=ze0s")

	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"site\"\nowner = \"ze0s\"\n")

	const wantErr = "could not remove instance: web: ze0s/site requires gateway, which web alone provides: remove ze0s/site first"

	out, err := run(t, a, "apply", "--dry-run")
	require.EqualError(t, err, wantErr)
	assert.True(t, errors.IsInvalid(err))
	assert.NotContains(t, out, "remove web")

	_, err = run(t, a, "apply")
	require.EqualError(t, err, wantErr)
	assert.Equal(t, []string{"web", "site"}, listed(t, a))
}

// A file given with --config that drops the gateway under an app that
// requires it is refused before it becomes the machine's. Nothing of it is
// applied, not even a new app, and the file on the machine stays as it was,
// so the apply after goes by that one.
func TestApply_Config_RemoveRefused(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "web")
	mustRun(t, a, "install", "site", "--owner=ze0s")

	commented := "# mine\n" + readFile(t, f, desiredPath)
	require.NoError(t, f.WriteFile(desiredPath, []byte(commented), 0o600))

	writeDesired(t, f, "/root/brrito.toml", "schema = 1\n\n[[instance]]\nrecipe = \"site\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n")

	const wantErr = "could not remove instance: web: ze0s/site requires gateway, which web alone provides: remove ze0s/site first"

	_, err := run(t, a, "apply", "--config=/root/brrito.toml", "--dry-run")
	require.EqualError(t, err, wantErr)

	out, err := run(t, a, "apply", "--config=/root/brrito.toml")
	require.EqualError(t, err, wantErr+"\napplied none of /root/brrito.toml, and /etc/brrito/brrito.toml stays as it was")
	assert.Equal(t, exitInvalid, exitCode(err))
	assert.Empty(t, out)

	assert.Equal(t, commented, readFile(t, f, desiredPath))
	assert.Equal(t, []string{"web", "site"}, listed(t, a))

	out = mustRun(t, a, "apply")
	assert.NotContains(t, out, "is installed")
	assert.NotContains(t, out, "is removed")
}

// Another owner's entry ahead in the file provides nothing to this one, in
// a dry run as on the machine.
func TestApply_Requires_AnotherOwnersEntry(t *testing.T) {
	a, f := newTestApp(t)

	f.AddUser(host.User{Name: "bob", UID: 1001, GID: 1001, Home: "/home/bob"})
	require.NoError(t, f.MkdirAll("/home/bob", 0o755))
	require.NoError(t, f.Chown("/home/bob", 1001, 1001))

	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"egg\"\nowner = \"bob\"\n\n[[instance]]\nrecipe = \"hen\"\nowner = \"ze0s\"\n")

	_, err := run(t, a, "apply", "--dry-run")
	require.ErrorContains(t, err, "recipe hen requires egg, which nothing installed provides to ze0s/hen")
	require.ErrorContains(t, err, "recipe egg requires hen, which nothing installed provides to bob/egg")
}

// Entries that each need the other have no order, which the file is
// refused for before anything is applied.
func TestApply_Requires_Cycle(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"egg\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"hen\"\nowner = \"ze0s\"\n")

	for _, args := range [][]string{{"apply", "--dry-run"}, {"apply"}} {
		_, err := run(t, a, args...)
		require.EqualError(t, err, "invalid "+desiredPath+": ze0s/egg, ze0s/hen each need what another of them provides, so none can go first")
		assert.True(t, errors.IsInvalid(err))
	}

	assert.Empty(t, listed(t, a))
}
