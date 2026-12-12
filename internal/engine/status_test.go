package engine

import (
	"slices"
	"syscall"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFind(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Find("demo")
	require.ErrorIs(t, err, state.ErrNotFound)

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	key, err := e.Find("demo")
	require.NoError(t, err)
	assert.Equal(t, demoKey, key)

	key, err = e.Find("ze0s/demo")
	require.NoError(t, err)
	assert.Equal(t, demoKey, key)

	for _, name := range []string{"demo2", "other/demo", "ze0s", "ze0s/"} {
		_, err = e.Find(name)
		require.ErrorIs(t, err, state.ErrNotFound, name)
	}
}

func TestPlan_NameTaken(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	f.AddUser(host.User{Name: "other", UID: 1001, GID: 1001, Home: "/home/other"})
	require.NoError(t, f.MkdirAll("/home/other", 0o755))

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	before := picture(t, f, testHome, "/home/other", testUnitDir, testStateDir)

	// The unit is named after the instance, so a second owner with the
	// same name would take over the first one's unit.
	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "other"})
	require.EqualError(t, err, "instance name 'demo' is taken by ze0s/demo, and a name can be used once on a machine")

	assert.Equal(t, before, picture(t, f, testHome, "/home/other", testUnitDir, testStateDir))

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "other", Name: "demo-other"})
	require.NoError(t, err)
}

func TestPlan_RootOwner(t *testing.T) {
	e, f, _ := newEngine(t)
	f.AddUser(host.User{Name: "root", Home: "/root"})

	_, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "root"})
	require.EqualError(t, err, "instance root/demo would run as root, and apps do not run as root")
}

func TestStatus(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	plan, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	status, err := e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, &Status{
		Instance: plan.Instance,
		Unit:     demoUnit,
		Enabled:  true,
		Active:   host.UnitActive,
		Health:   &Health{URL: "http://127.0.0.1:7474/healthz", OK: true},
	}, status)

	// The app hangs: its unit runs and it answers with an error.
	f.OnHTTP(func(string) (int, error) { return 503, nil })

	status, err = e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, host.UnitActive, status.Active)
	assert.Equal(t, &Health{URL: "http://127.0.0.1:7474/healthz", Detail: "answered 503"}, status.Health)

	// A redirect is not an answer from the app.
	f.OnHTTP(func(string) (int, error) { return 302, nil })

	status, err = e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, &Health{URL: "http://127.0.0.1:7474/healthz", Detail: "answered 302"}, status.Health)

	// The unit waits to start its program again after a crash, and another
	// program answers on the port.
	f.SetUnitActive(demoUnit, host.UnitActivating)
	f.OnHTTP(func(string) (int, error) { return 200, nil })

	status, err = e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, &Health{
		URL:    "http://127.0.0.1:7474/healthz",
		Detail: "answered 200, but unit brrito-demo.service is activating",
	}, status.Health)

	require.NoError(t, f.StopUnit(t.Context(), demoUnit))
	healthy(f)

	status, err = e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, host.UnitInactive, status.Active)
	assert.True(t, status.Enabled)
	assert.Equal(t, &Health{
		URL:    "http://127.0.0.1:7474/healthz",
		Detail: "could not reach: http://127.0.0.1:7474/healthz: connection refused",
	}, status.Health)

	_, err = e.Status(t.Context(), state.Key{Owner: "ze0s", Name: "nope"})
	require.ErrorIs(t, err, state.ErrNotFound)
}

// An apply that was killed before the unit step leaves an instance with no
// unit, and whatever answers on its port is not the instance.
func TestStatus_NoUnit(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)

	instance.Resources = slices.DeleteFunc(instance.Resources, func(r state.Resource) bool {
		return r.Kind == resource.KindUnit
	})
	require.NoError(t, repo.Store(instance))

	f.OnHTTP(func(string) (int, error) { return 200, nil })

	status, err := e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Empty(t, status.Unit)
	assert.Equal(t, &Health{
		URL:    "http://127.0.0.1:7474/healthz",
		Detail: "answered 200, but the instance has no unit",
	}, status.Health)
}

func TestStatus_RecipeGone(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	// A later brrito no longer ships the recipe. The instance still runs.
	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)

	instance.Recipe = "dropped"
	require.NoError(t, repo.Store(instance))

	status, err := e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, demoUnit, status.Unit)
	assert.Equal(t, host.UnitActive, status.Active)
	assert.Nil(t, status.Health)

	// It can still be removed, which goes by state alone.
	require.NoError(t, e.Remove(t.Context(), demoKey, true))
}

func TestList(t *testing.T) {
	e, f, _ := newEngine(t)
	f.OnHTTP(func(string) (int, error) { return 200, nil })

	statuses, err := e.List(t.Context())
	require.NoError(t, err)
	assert.Empty(t, statuses)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "second", Version: "1.0.0"})
	require.NoError(t, err)

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	require.NoError(t, f.StopUnit(t.Context(), demoUnit))

	statuses, err = e.List(t.Context())
	require.NoError(t, err)
	require.Len(t, statuses, 2)

	assert.Equal(t, demoKey, statuses[0].Instance.Key)
	assert.Equal(t, "2.0.0", statuses[0].Instance.Version)
	assert.Equal(t, demoUnit, statuses[0].Unit)
	assert.Equal(t, host.UnitInactive, statuses[0].Active)
	// A list asks no app.
	assert.Nil(t, statuses[0].Health)

	assert.Equal(t, state.Key{Owner: "ze0s", Name: "second"}, statuses[1].Instance.Key)
	assert.Equal(t, "1.0.0", statuses[1].Instance.Version)
	assert.Equal(t, "brrito-second.service", statuses[1].Unit)
	assert.Equal(t, host.UnitActive, statuses[1].Active)
}

func TestLogs(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Logs(t.Context(), demoKey, 50)
	require.ErrorIs(t, err, state.ErrNotFound)

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		assert.Equal(t, "journalctl --unit=brrito-demo.service --lines=50 --no-pager", cmd.String())

		return host.Result{Stdout: "demo started\n"}, nil
	})

	logs, err := e.Logs(t.Context(), demoKey, 50)
	require.NoError(t, err)
	assert.Equal(t, "demo started\n", logs)

	f.OnRun(func(host.Command) (host.Result, error) {
		return host.Result{}, syscall.ENOENT
	})

	_, err = e.Logs(t.Context(), demoKey, 50)
	require.ErrorContains(t, err, "could not read logs of instance: ze0s/demo")
}
