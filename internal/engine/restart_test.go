package engine

import (
	"context"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRestart(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	require.ErrorIs(t, e.Restart(t.Context(), demoKey), state.ErrNotFound)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	before := picture(t, f, "/")
	starts := f.Unit(demoUnit).Starts
	events := listen(e)

	require.NoError(t, e.Restart(t.Context(), demoKey))

	assert.Equal(t, starts+1, f.Unit(demoUnit).Starts)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
	assert.Equal(t, []string{
		"restart unit brrito-demo.service",
		"health_wait http://127.0.0.1:7474/healthz",
		"healthy http://127.0.0.1:7474/healthz",
	}, *events)

	// A restart writes nothing: no file, no state and no journal.
	assert.Equal(t, before, picture(t, f, "/"))
}

// A restart starts an app that was stopped, or that systemd gave up on.
func TestRestart_Stopped(t *testing.T) {
	for _, active := range []string{host.UnitInactive, host.UnitFailed} {
		t.Run(active, func(t *testing.T) {
			e, f, _ := newEngine(t)
			healthy(f)

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			f.SetUnitActive(demoUnit, active)

			require.NoError(t, e.Restart(t.Context(), demoKey))
			assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
		})
	}
}

// The wait is the one an install has: an app that does not come back fails
// the restart, and is left as it is for the user to look at.
func TestRestart_Unhealthy(t *testing.T) {
	t.Run("never_answers", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, repo := newEngine(t)
			e.healthInterval = defaultHealthInterval
			healthy(f)

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			before, err := repo.FindByKey(demoKey)
			require.NoError(t, err)

			f.OnHTTP(func(string) (int, error) { return 503, nil })

			start := time.Now()

			err = e.Restart(t.Context(), demoKey)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 1m0s: http://127.0.0.1:7474/healthz answered 503")
			assert.Equal(t, defaultHealthTimeout, time.Since(start))

			// Nothing is undone. The app runs, and state holds it as before.
			assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

			after, err := repo.FindByKey(demoKey)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	})

	t.Run("recipe_sets_the_wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, _ := newEngine(t)
			e.healthInterval = defaultHealthInterval
			healthy(f)

			recipeTOML := strings.Replace(demoRecipe, `http = "/healthz"`, "http = \"/healthz\"\ntimeout = \"5m\"", 1)
			require.NotEqual(t, demoRecipe, recipeTOML)

			e.recipes = demoCatalog(t, recipeTOML)

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			f.OnHTTP(func(string) (int, error) { return 503, nil })

			start := time.Now()

			err = e.Restart(t.Context(), demoKey)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 5m0s: http://127.0.0.1:7474/healthz answered 503")
			assert.Equal(t, 5*time.Minute, time.Since(start))
		})
	})

	t.Run("does_not_start", func(t *testing.T) {
		e, f, _ := newEngine(t)
		healthy(f)

		_, err := e.Install(t.Context(), demoRequest)
		require.NoError(t, err)

		f.FailUnit(demoUnit)

		err = e.Restart(t.Context(), demoKey)
		require.ErrorContains(t, err, "could not restart instance: ze0s/demo")
		require.ErrorContains(t, err, demoUnit)
	})
}

// An instance without a unit has nothing to restart: an app that comes as a
// package and runs no service, or an instance an apply left half done.
func TestRestart_NoUnit(t *testing.T) {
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

	starts := f.Unit(demoUnit).Starts

	err = e.Restart(t.Context(), demoKey)
	require.EqualError(t, err, "instance ze0s/demo has no unit, and so nothing to restart")
	assert.Equal(t, starts, f.Unit(demoUnit).Starts)
}

// An apply that was cut off can leave the app stopped on purpose, or on half
// of its files. Its journal is what says so, and a repair what reads it.
func TestRestart_CutOff(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	require.NoError(t, f.StopUnit(t.Context(), demoUnit))
	require.NoError(t, f.WriteFile(demoJournal, []byte(`{"schema":1}`), 0o600))

	starts := f.Unit(demoUnit).Starts

	err = e.Restart(t.Context(), demoKey)
	require.EqualError(t, err, "an apply of instance ze0s/demo did not finish, and a restart would run the app on what it left: brrito repair demo finishes it")
	assert.Equal(t, starts, f.Unit(demoUnit).Starts)
	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)

	_, err = e.Repair(t.Context(), demoKey)
	require.NoError(t, err)
	require.NoError(t, e.Restart(t.Context(), demoKey))
}

// A proxy that stops with a config it refuses does not start again. Its
// config is tested first, and a proxy that refuses it keeps running.
func TestRestart_Proxy(t *testing.T) {
	e, f, _ := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)

	starts, tests := f.Unit(gateUnit).Starts, nginxTests(f)

	require.NoError(t, e.Restart(t.Context(), gateKey))
	assert.Equal(t, starts+1, f.Unit(gateUnit).Starts)
	assert.Equal(t, tests+1, nginxTests(f))

	f.OnRun(func(host.Command) (host.Result, error) {
		return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] unknown directive \"bogus\" in /etc/nginx/conf.d/mine.conf:1\n"}, nil
	})

	err := e.Restart(t.Context(), gateKey)
	require.EqualError(t, err, "could not restart instance: gate: nginx refuses its config with what is there now, so brrito does not restart it: "+
		"nginx: [emerg] unknown directive \"bogus\" in /etc/nginx/conf.d/mine.conf:1")
	assert.Equal(t, starts+1, f.Unit(gateUnit).Starts)
	assert.Equal(t, host.UnitActive, f.Unit(gateUnit).Active)
}

// The unit is state's, so an instance whose recipe left the catalog still
// restarts. Nothing says where its app answers, and the restart waits for
// nothing.
func TestRestart_RecipeGone(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)

	instance.Recipe = "dropped"
	require.NoError(t, repo.Store(instance))

	f.OnHTTP(func(string) (int, error) { return 0, syscall.ECONNREFUSED })

	starts := f.Unit(demoUnit).Starts
	events := listen(e)

	require.NoError(t, e.Restart(t.Context(), demoKey))
	assert.Equal(t, starts+1, f.Unit(demoUnit).Starts)
	assert.Equal(t, []string{"restart unit brrito-demo.service"}, *events)
}

// An instance that no longer resolves is refused before its app is stopped.
func TestRestart_Unresolved(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	require.NoError(t, f.DeleteUser(t.Context(), "ze0s"))

	starts := f.Unit(demoUnit).Starts

	require.Error(t, e.Restart(t.Context(), demoKey))
	assert.Equal(t, starts, f.Unit(demoUnit).Starts)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
}

// A restart in the middle of an apply would start the app on files the apply
// has half written.
func TestRestart_Locked(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	unlock, err := repo.Lock()
	require.NoError(t, err)

	starts := f.Unit(demoUnit).Starts

	err = e.Restart(t.Context(), demoKey)
	require.ErrorIs(t, err, host.ErrLocked)
	require.ErrorContains(t, err, "could not start restart")
	assert.Equal(t, starts, f.Unit(demoUnit).Starts)

	require.NoError(t, unlock())

	// The lock is kept for the wait, as an apply keeps it: nothing else
	// changes the app while brrito waits for it.
	var during error

	f.OnHTTP(func(string) (int, error) {
		if _, err := repo.Lock(); err != nil {
			during = err
		}

		return 200, nil
	})

	require.NoError(t, e.Restart(t.Context(), demoKey))
	require.ErrorIs(t, during, host.ErrLocked)

	// And let go of after it.
	unlock, err = repo.Lock()
	require.NoError(t, err)
	require.NoError(t, unlock())
}

func TestRestart_Canceled(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())

	f.OnHTTP(func(string) (int, error) {
		cancel()

		return 503, nil
	})

	err = e.Restart(ctx, demoKey)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "could not wait for instance to become healthy: ze0s/demo")
}
