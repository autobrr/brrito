package cli

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/desired"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testRoute      = "/etc/nginx/brrito/routes/routed.conf"
	testRoutedUnit = testUnitDir + "/brrito-routed.service"
)

// The app with a route is listed ahead of the proxy that serves it.
const routedFile = `schema = 1

[[instance]]
recipe = "routed"
owner = "ze0s"

[[instance]]
recipe = "gate"
`

func TestApply_Route(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, desiredPath, routedFile)

	// The proxy goes first, and the dry run shows the app with the route
	// it gets once the proxy is there.
	out := mustRun(t, a, "apply", "--dry-run")
	assert.IsIncreasing(t, order(t, out, "gate\n", "ze0s/routed 2.0.0\n", "  create proxy_file "+testRoute+"\n"))

	out = mustRun(t, a, "apply")
	assert.IsIncreasing(t, order(t, out,
		"gate is installed\n",
		"brrito secret gate prints its password\n",
		"ze0s/routed 2.0.0 is installed\n",
		"routed is served at /routed/\n",
	))
	assert.Contains(t, readFile(t, f, testRoute), "location /routed/ {")
	assert.Contains(t, readFile(t, f, testRoutedUnit), "--base=/routed/")

	assert.Contains(t, mustRun(t, a, "apply", "--dry-run", "-o", "json"), `"route":"/routed/"`)
	assert.Contains(t, mustRun(t, a, "secret", "gate"), "password")

	// A file that drops the proxy takes the route with it: the remove of
	// the proxy tells the app it is at the root again, while nginx is
	// there to be told of the route.
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"routed\"\nowner = \"ze0s\"\n")

	out = mustRun(t, a, "apply", "--dry-run")
	assert.IsIncreasing(t, order(t, out, "ze0s/routed 2.0.0\n", "  delete proxy_file "+testRoute+"\n", "remove gate\n"))

	out = mustRun(t, a, "apply")
	assert.IsIncreasing(t, order(t, out,
		"ze0s/routed 2.0.0 is up to date\n",
		"update unit brrito-routed.service\n",
		"delete proxy_file "+testRoute+"\n",
		"delete proxy_file /etc/nginx/conf.d/brrito.conf\n",
		"gate is removed\n",
	))
	assert.NotContains(t, out, "is served at", "the route is about to go")
	assert.Contains(t, readFile(t, f, testRoutedUnit), "--base=/\n")

	_, err := f.Lstat(testRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)

	out = mustRun(t, a, "apply")
	assert.Contains(t, out, "ze0s/routed 2.0.0 is up to date\n")
	assert.NotContains(t, out, "is served at")
}

// An install changes one instance, and says when the others need an apply
// to get their routes from the proxy it brought. A remove of the proxy
// takes their routes itself.
func TestInstall_Route_Hint(t *testing.T) {
	a, f := newTestApp(t)

	// No app has a route, so there is nothing to say.
	mustRun(t, a, "install", "demo", "--owner=ze0s")
	assert.NotContains(t, mustRun(t, a, "install", "gate"), "brrito apply")
	assert.Equal(t, "delete unit gate.service\n", firstLine(mustRun(t, a, "remove", "gate")))

	out := mustRun(t, a, "install", "routed", "--owner=ze0s")
	assert.NotContains(t, out, "is served at")

	out = mustRun(t, a, "install", "gate")
	assert.Contains(t, out, "brrito apply routes routed through gate\n")

	_, err := f.Lstat(testRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)

	// A proxy that was there says it once.
	assert.NotContains(t, mustRun(t, a, "install", "gate", "--set", "user=ze0s"), "brrito apply")

	// A repair that gives the proxy its server says it as well.
	assert.NotContains(t, mustRun(t, a, "repair", "gate"), "brrito apply")
	require.NoError(t, f.Remove("/etc/nginx/conf.d/brrito.conf"))
	assert.Contains(t, mustRun(t, a, "repair", "gate"), "gate is repaired\nbrrito apply routes routed through gate\n")

	assert.Contains(t, mustRun(t, a, "apply"), "routed is served at /routed/\n")
	assert.Contains(t, readFile(t, f, testRoute), "auth_basic \"brrito\";")

	// An app installed while the proxy is there gets its route at once.
	assert.Contains(t, mustRun(t, a, "install", "routed", "--owner=ze0s", "--name=second"), "second is served at /second/\n")

	// The remove of an app says nothing of routes.
	mustRun(t, a, "install", "routed", "--owner=ze0s", "--name=third")
	assert.NotContains(t, mustRun(t, a, "remove", "third"), "brrito apply")

	out = mustRun(t, a, "remove", "gate")
	assert.IsIncreasing(t, order(t, out,
		"delete proxy_file "+testRoute+"\n",
		"delete proxy_file /etc/nginx/brrito/routes/second.conf\n",
		"delete unit gate.service\n",
		"gate is removed\n",
	))
	assert.NotContains(t, out, "brrito apply")
	assert.Contains(t, readFile(t, f, testRoutedUnit), "--base=/\n")

	_, err = f.Lstat(testRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)

	// Nothing is left for an apply to do.
	out = mustRun(t, a, "apply")
	assert.Contains(t, out, "ze0s/routed 2.0.0 is up to date\n")
	assert.NotContains(t, out, "update ")
}

func firstLine(out string) string {
	line, _, _ := strings.Cut(out, "\n")

	return line + "\n"
}

func TestInstall_Route_BasicAuth(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "gate")
	mustRun(t, a, "install", "routed", "--owner=ze0s", "--set", "basic_auth=false")

	assert.NotContains(t, readFile(t, f, testRoute), "auth_basic")

	// The file keeps it as it keeps an input, so an apply leaves it off.
	assert.Equal(t, []desired.Instance{{Recipe: "gate"}, {Recipe: "routed", Owner: "ze0s", Set: map[string]string{"basic_auth": "false"}}}, readDesired(t, f))
	assert.Contains(t, readFile(t, f, desiredPath), "basic_auth = false")

	mustRun(t, a, "apply")
	assert.NotContains(t, readFile(t, f, testRoute), "auth_basic")
	assert.Contains(t, mustRun(t, a, "status", "routed"), "basic_auth")

	_, err := run(t, a, "install", "routed", "--owner=ze0s", "--set", "basic_auth=off")
	require.ErrorContains(t, err, "basic_auth is 'off' and has to be true or false")

	_, err = run(t, a, "install", "demo", "--owner=ze0s", "--set", "basic_auth=false")
	require.ErrorContains(t, err, "recipe demo has no input or variant 'basic_auth'")
}
