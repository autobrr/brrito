package cli

import (
	"slices"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRestart(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	starts := f.Unit(testUnit).Starts

	assert.Equal(t, `restart unit brrito-demo.service
wait up to 1m for http://127.0.0.1:7474/healthz
ze0s/demo is restarted
`, mustRun(t, a, "restart", "demo"))
	assert.Equal(t, starts+1, f.Unit(testUnit).Starts)

	// A program gets the events and no closing line.
	assert.Equal(t, []string{
		`{"type":"restart","owner":"ze0s","name":"demo","kind":"unit","id":"brrito-demo.service"}`,
		`{"type":"health_wait","owner":"ze0s","name":"demo","url":"http://127.0.0.1:7474/healthz"}`,
		`{"type":"healthy","owner":"ze0s","name":"demo","url":"http://127.0.0.1:7474/healthz"}`,
	}, lines(mustRun(t, a, "restart", "demo", "--output=json")))

	// It starts an app that is stopped.
	require.NoError(t, f.StopUnit(t.Context(), testUnit))
	mustRun(t, a, "restart", "demo")
	assert.Equal(t, host.UnitActive, f.Unit(testUnit).Active)

	_, err := run(t, a, "restart")
	require.Error(t, err)

	_, err = run(t, a, "restart", "demo", "second")
	require.Error(t, err)
}

// A unit that does not start fails the restart, after the line that says
// what brrito did.
func TestRestart_Fails(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	f.FailUnit(testUnit)

	out, err := run(t, a, "restart", "demo")
	require.ErrorContains(t, err, "could not restart instance: ze0s/demo")
	assert.Equal(t, "restart unit brrito-demo.service\n", out)
	assert.Equal(t, exitFailed, exitCode(err))
}

// An instance without a unit has nothing to restart, which is the user's to
// see and no failure of the machine.
func TestRestart_NoUnit(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	repo := state.NewRepo(f, stateDir)

	instance, err := repo.FindByKey(state.Key{Owner: "ze0s", Name: "demo"})
	require.NoError(t, err)

	instance.Resources = slices.DeleteFunc(instance.Resources, func(r state.Resource) bool {
		return r.Kind == resource.KindUnit
	})
	require.NoError(t, repo.Store(instance))

	out, err := run(t, a, "restart", "demo")
	require.EqualError(t, err, "instance ze0s/demo has no unit, and so nothing to restart")
	assert.Empty(t, out)
	assert.Equal(t, exitInvalid, exitCode(err))
}
