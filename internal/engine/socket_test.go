package engine

import (
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	demoSocket    = testHome + "/.config/demo/rpc.socket"
	demoSocketURL = "unix://" + demoSocket
)

// socketEngine returns an engine whose demo app answers on a Unix socket in
// its config directory, as rTorrent does, and on no port.
func socketEngine(t *testing.T) (*Engine, *host.Fake) {
	t.Helper()

	const health = "[health]\nhttp = \"/healthz\"\nport = \"{{inputs.port}}\"\n"

	require.Contains(t, demoRecipe, health)

	e, f, _ := newEngine(t)
	e.recipes = demoCatalog(t, strings.Replace(demoRecipe, health, "[health]\nsocket = \"{{config_dir}}/rpc.socket\"\n", 1))

	return e, f
}

func TestInstall_HealthSocket(t *testing.T) {
	e, f := socketEngine(t)
	f.ListenSocket(demoSocket)

	events := listen(e)

	plan, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
	assert.Equal(t, demoSocketURL, plan.Health)
	assert.Contains(t, *events, "health_wait "+demoSocketURL)

	// A port that answers is nothing to an app that is asked on its socket.
	f.OnHTTP(func(string) (int, error) { return 503, nil })

	status, err := e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, &Health{URL: demoSocketURL, OK: true}, status.Health)

	// The unit waits to start its program again, and a socket somebody else
	// listens on is not the instance's.
	f.SetUnitActive(demoUnit, host.UnitActivating)

	status, err = e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, &Health{
		URL:    demoSocketURL,
		Detail: "took a connection, but unit brrito-demo.service is activating",
	}, status.Health)

	f.SetUnitActive(demoUnit, host.UnitActive)
	f.CloseSocket(demoSocket)

	status, err = e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, &Health{
		URL:    demoSocketURL,
		Detail: "could not reach socket: " + demoSocket + ": no such file or directory",
	}, status.Health)
}

// An app that never makes its socket fails the install, which undoes it.
func TestInstall_HealthSocket_Never(t *testing.T) {
	e, f := socketEngine(t)
	unhealthy(e, f)

	// What answers on the port the recipe no longer asks does not count.
	f.OnHTTP(func(string) (int, error) { return 200, nil })

	_, err := e.Install(t.Context(), demoRequest)
	require.EqualError(t, err, "instance ze0s/demo did not become healthy within 1ms: could not reach socket: "+demoSocket+": no such file or directory")

	_, err = e.Status(t.Context(), demoKey)
	require.Error(t, err)
}

// The kernel holds a socket's path to 107 bytes, and an app could only say
// so in its log after the install waited for it.
func TestPlan_HealthSocket_PathTooLong(t *testing.T) {
	e, f := socketEngine(t)

	home := "/home/" + strings.Repeat("a", 80)
	f.AddUser(host.User{Name: "long", UID: 1001, GID: 1001, Home: home})
	require.NoError(t, f.MkdirAll(home, 0o755))
	require.NoError(t, f.Chown(home, 1001, 1001))

	_, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "long"})
	require.ErrorContains(t, err, "instance long/demo would answer on the socket "+home+"/.config/demo/rpc.socket, a path of 110 bytes, and a socket's takes 107 at most: it needs a shorter name, or an owner with a shorter home")
	assert.True(t, errors.IsInvalid(err))

	// A path of the 107 bytes is one like any other.
	home = "/home/" + strings.Repeat("b", 77)
	f.AddUser(host.User{Name: "fits", UID: 1002, GID: 1002, Home: home})
	require.NoError(t, f.MkdirAll(home, 0o755))
	require.NoError(t, f.Chown(home, 1002, 1002))

	plan, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "fits"})
	require.NoError(t, err)
	assert.Len(t, plan.Health, len("unix://")+107)
}
