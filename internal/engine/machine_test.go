package engine

import (
	"context"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	webUnit   = "nginx.service"
	webHealth = "http://127.0.0.1:80/"
)

var (
	webKey     = state.Key{Name: "web"}
	webRequest = Request{Recipe: "web"}
)

// webRecipe is an app that comes as a package, under names that all differ:
// the recipe's, the package's and the unit's.
const webRecipe = `
schema      = 1
name        = "web"
description = "A web server from the distro's package"

[source]
default = "package"

[source.package]
name = "nginx"

[service]
unit = "nginx.service"

[health]
http = "/"
port = "80"
`

// webAptRecipe needs a package beside the one that is the app.
const webAptRecipe = `
schema      = 1
name        = "web"
description = "A web server that needs a package beside its own"

[apt]
packages = ["jq"]

[source]
default = "package"

[source.package]
name = "nginx"

[service]
unit = "nginx.service"
`

// webCatalog holds an app from a package next to the demo app, which runs as
// a user.
func webCatalog(t *testing.T, recipeTOML string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"web/recipe.toml":             {Data: []byte(recipeTOML)},
		"demo/recipe.toml":            {Data: []byte(demoRecipe)},
		"demo/versions.lock":          {Data: []byte(demoLock)},
		"demo/templates/config.toml":  {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
	})
	require.NoError(t, err)

	return c
}

// newWebEngine returns an engine on a machine whose mirrors offer nginx,
// which ships a unit. started says whether the package's scripts start the
// unit, which a policy-rc.d forbids in a container image. The app answers for
// as long as its unit runs.
func newWebEngine(t *testing.T, started bool) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	e.recipes = webCatalog(t, webRecipe)

	f.AddMirrorPackage("nginx", "nginx-common")
	f.AddMirrorPackage("nginx-common")
	f.AddMirrorPackage("jq")
	f.ShipUnit("nginx", webUnit, started)

	f.OnHTTP(func(url string) (int, error) {
		if url != webHealth || f.Unit(webUnit).Active != host.UnitActive {
			return 0, syscall.ECONNREFUSED
		}

		return 200, nil
	})

	return e, f, repo
}

func unitOn(t *testing.T, f *host.Fake, name string) host.UnitState {
	t.Helper()

	unit, err := f.UnitState(t.Context(), name)
	require.NoError(t, err)

	// A run's name differs from one start to the next.
	unit.InvocationID = ""

	return unit
}

func TestInstall_Machine(t *testing.T) {
	for _, started := range []bool{true, false} {
		t.Run("started_by_the_package_"+map[bool]string{false: "no", true: "yes"}[started], func(t *testing.T) {
			e, f, repo := newWebEngine(t, started)
			events := listen(e)

			plan, err := e.Install(t.Context(), webRequest)
			require.NoError(t, err)

			assert.Equal(t, []string{"create package nginx", "create unit " + webUnit}, summary(plan))
			assert.Equal(t, webHealth, plan.Health)

			// The wait is on the package's unit. On the unit brrito would have
			// written, which is not there, it gives up at once.
			assert.Contains(t, *events, "healthy "+webHealth)

			assert.Equal(t, map[string]string{"nginx": "manual", "nginx-common": "auto"}, marks(t, f, "nginx", "nginx-common"))
			assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, unitOn(t, f, webUnit))
			// Started once, by the package or by brrito, and not started over.
			assert.Equal(t, 1, f.Unit(webUnit).Starts)

			got, err := repo.FindByKey(webKey)
			require.NoError(t, err)
			assert.Equal(t, &state.Instance{
				Schema:       1,
				Key:          webKey,
				Recipe:       "web",
				RecipeDigest: digestOf(t, e.recipes, "web"),
				// LockOrigin is empty: a package's version is the release's.
				Source: "package",
				Resources: []state.Resource{
					{Kind: resource.KindPackage, ID: "nginx", Attrs: []byte(`{"installed_by_brrito":true}`)},
					{Kind: resource.KindUnit, ID: webUnit, Attrs: []byte(`{"packaged":true}`)},
				},
			}, got)

			// Nothing of an owner's app is there: no unit file of brrito's, no
			// link to an artifact, and no store.
			assert.Equal(t, map[string]string{"/etc/systemd/system": "dir 0755 0:0"}, picture(t, f, "/etc/systemd/system", testStoreDir))
			assert.Equal(t, []string{"state.json"}, mustReadDir(t, f, testStateDir+"/instances/@machine/web"))

			plan, err = e.Install(t.Context(), webRequest)
			require.NoError(t, err)
			assert.False(t, plan.Changes(), "%v", summary(plan))
			assert.Equal(t, 1, f.Unit(webUnit).Starts)
		})
	}
}

func mustReadDir(t *testing.T, f *host.Fake, name string) []string {
	t.Helper()

	names, err := f.ReadDir(name)
	require.NoError(t, err)

	return names
}

// What the app needs beside its own package is there before the package's
// scripts start the app.
func TestInstall_Machine_AptBeside(t *testing.T) {
	e, f, _ := newWebEngine(t, true)
	e.recipes = webCatalog(t, webAptRecipe)

	plan, err := e.Install(t.Context(), webRequest)
	require.NoError(t, err)

	assert.Equal(t, []string{"create package jq", "create package nginx", "create unit " + webUnit}, summary(plan))
	assert.Equal(t, map[string]string{"jq": "manual", "nginx": "manual"}, marks(t, f, "jq", "nginx"))
	// The recipe names no health check, and the unit that runs is all there
	// is to wait for.
	assert.Empty(t, plan.Health)
}

func TestPlan_Machine_Refuses(t *testing.T) {
	tests := []struct {
		name    string
		req     Request
		wantErr string
	}{
		{
			name:    "owner",
			req:     Request{Recipe: "web", Owner: "ze0s"},
			wantErr: "recipe web is installed once for the machine, and takes no owner",
		},
		{
			name:    "another_name",
			req:     Request{Recipe: "web", Name: "web2"},
			wantErr: "recipe web is installed once for the machine, as web, and takes no other name",
		},
		{
			name:    "version",
			req:     Request{Recipe: "web", Version: "1.26.3"},
			wantErr: "recipe web installs the package nginx in the version this machine's release ships, and takes no version, url or sha256",
		},
		{
			name:    "url",
			req:     Request{Recipe: "web", URL: "https://example.com/nginx.tar.gz", SHA256: testSHA256},
			wantErr: "takes no version, url or sha256",
		},
		{
			name:    "sha256",
			req:     Request{Recipe: "web", SHA256: testSHA256},
			wantErr: "takes no version, url or sha256",
		},
		{
			name:    "set",
			req:     Request{Recipe: "web", Set: map[string]string{"port": "8080"}},
			wantErr: "recipe web has no input or variant 'port'",
		},
		{
			name:    "secret",
			req:     Request{Recipe: "web", Secrets: map[string]string{"password": "hunter2"}},
			wantErr: "recipe web has no secret 'password'",
		},
		{
			// brrito never guesses who an app belongs to.
			name:    "app_of_a_user_without_an_owner",
			req:     Request{Recipe: "demo"},
			wantErr: "recipe demo runs as a user, and no owner was given",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newWebEngine(t, true)

			_, err := e.Plan(t.Context(), tt.req)
			require.ErrorContains(t, err, tt.wantErr)
			// What the user asked for is what is wrong, and not the machine.
			assert.True(t, errors.IsInvalid(err))

			_, err = e.Install(t.Context(), tt.req)
			require.ErrorContains(t, err, tt.wantErr)

			keys, err := repo.List()
			require.NoError(t, err)
			assert.Empty(t, keys)
			assert.Equal(t, map[string]string{"nginx": "missing"}, marks(t, f, "nginx"))
		})
	}
}

// The name of the recipe is the instance's name, given or not.
func TestInstall_Machine_NamedAsItsRecipe(t *testing.T) {
	e, _, repo := newWebEngine(t, true)

	_, err := e.Install(t.Context(), Request{Recipe: "web", Name: "web"})
	require.NoError(t, err)

	keys, err := repo.List()
	require.NoError(t, err)
	assert.Equal(t, []state.Key{webKey}, keys)
}

// A name is used once on a machine, with an owner or without.
func TestInstall_Machine_NameTaken(t *testing.T) {
	t.Run("by_a_users_instance", func(t *testing.T) {
		e, f, _ := newWebEngine(t, true)
		f.OnHTTP(func(string) (int, error) { return 200, nil })

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "web"})
		require.NoError(t, err)

		_, err = e.Install(t.Context(), webRequest)
		require.EqualError(t, err, "instance name 'web' is taken by ze0s/web, and a name can be used once on a machine")
		assert.True(t, errors.IsInvalid(err))
	})

	t.Run("by_the_machines_instance", func(t *testing.T) {
		e, _, _ := newWebEngine(t, true)

		_, err := e.Install(t.Context(), webRequest)
		require.NoError(t, err)

		_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "web"})
		require.EqualError(t, err, "instance name 'web' is taken by web, and a name can be used once on a machine")
		assert.True(t, errors.IsInvalid(err))
	})
}

// A machine that has the package keeps it as it has it.
func TestInstall_Machine_PackageWasThere(t *testing.T) {
	tests := []struct {
		name string
		auto bool
		// stopped stops the unit before the install.
		stopped     bool
		wantSummary []string
		wantAttrs   string
		wantStarts  int
		// wantRemoved is the package's mark after a remove.
		wantRemoved string
	}{
		{
			name:        "by_hand_and_running",
			wantSummary: []string{"none package nginx", "none unit " + webUnit},
			wantAttrs:   `{}`,
			wantStarts:  1,
			wantRemoved: "manual",
		},
		{
			name:        "by_hand_and_stopped",
			stopped:     true,
			wantSummary: []string{"none package nginx", "update unit " + webUnit},
			wantAttrs:   `{}`,
			wantStarts:  2,
			wantRemoved: "manual",
		},
		{
			// brrito takes the package over, and its new mark is no reason to
			// start the app over.
			name:        "for_anothers_sake_and_running",
			auto:        true,
			wantSummary: []string{"update package nginx", "none unit " + webUnit},
			wantAttrs:   `{"installed_by_brrito":true}`,
			wantStarts:  1,
			wantRemoved: "auto",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newWebEngine(t, true)
			f.PutPackage("nginx", tt.auto)

			if tt.stopped {
				require.NoError(t, f.StopUnit(t.Context(), webUnit))
			}

			events := listen(e)

			plan, err := e.Install(t.Context(), webRequest)
			require.NoError(t, err)

			assert.Equal(t, tt.wantSummary, summary(plan))
			assert.JSONEq(t, tt.wantAttrs, packageAttrs(t, repo, webKey)["nginx"])
			assert.Equal(t, tt.wantStarts, f.Unit(webUnit).Starts)
			assert.NotContains(t, *events, "restart unit "+webUnit)
			assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, unitOn(t, f, webUnit))

			require.NoError(t, e.Remove(t.Context(), webKey, false))

			assert.Equal(t, map[string]string{"nginx": tt.wantRemoved}, marks(t, f, "nginx"))

			// The package keeps the mark it had. The app is stopped all the
			// same, as a remove was asked for, whoever installed it.
			assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, unitOn(t, f, webUnit))
		})
	}
}

func TestRemove_Machine(t *testing.T) {
	for _, purge := range []bool{false, true} {
		t.Run("purge_"+map[bool]string{false: "no", true: "yes"}[purge], func(t *testing.T) {
			e, f, repo := newWebEngine(t, true)

			_, err := e.Install(t.Context(), webRequest)
			require.NoError(t, err)

			events := listen(e)

			require.NoError(t, e.Remove(t.Context(), webKey, purge))

			assert.Equal(t, []string{
				"step delete unit " + webUnit,
				"step_done delete unit " + webUnit,
				"step keep package nginx",
				"step_done keep package nginx",
			}, *events)

			// brrito never removes a package. The app is stopped and out of
			// the boot, and apt autoremove takes the package.
			assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, unitOn(t, f, webUnit))
			assert.Equal(t, map[string]string{"nginx": "auto", "nginx-common": "auto"}, marks(t, f, "nginx", "nginx-common"))

			_, err = repo.FindByKey(webKey)
			require.ErrorIs(t, err, state.ErrNotFound)
			assert.Empty(t, mustReadDir(t, f, testStateDir+"/instances"))

			// An install after it brings the app back.
			plan, err := e.Install(t.Context(), webRequest)
			require.NoError(t, err)
			assert.Equal(t, []string{"update package nginx", "update unit " + webUnit}, summary(plan))
			assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, unitOn(t, f, webUnit))
		})
	}
}

// An install that fails leaves the machine as close to how it was as brrito
// can, which never removes a package.
func TestInstall_Machine_RolledBack(t *testing.T) {
	tests := []struct {
		name string
		// before sets the machine up before the install.
		before func(t *testing.T, f *host.Fake)
		// fail makes the install fail.
		fail      func(e *Engine, f *host.Fake)
		wantErr   string
		wantMarks map[string]string
		wantUnit  host.UnitState
	}{
		{
			name:      "never_healthy",
			before:    func(*testing.T, *host.Fake) {},
			fail:      unhealthy,
			wantErr:   "instance web did not become healthy within 1ms",
			wantMarks: map[string]string{"nginx": "auto"},
			wantUnit:  host.UnitState{Exists: true, Active: host.UnitInactive},
		},
		{
			name:      "unit_does_not_start",
			before:    func(*testing.T, *host.Fake) {},
			fail:      func(_ *Engine, f *host.Fake) { f.FailUnit(webUnit) },
			wantErr:   "could not apply instance: web: could not apply unit: nginx.service",
			wantMarks: map[string]string{"nginx": "auto"},
			wantUnit:  host.UnitState{Exists: true, Active: host.UnitInactive},
		},
		{
			// The admin's nginx runs on, as it was installed.
			name:      "never_healthy_and_was_running",
			before:    func(_ *testing.T, f *host.Fake) { f.PutPackage("nginx", false) },
			fail:      unhealthy,
			wantErr:   "instance web did not become healthy within 1ms",
			wantMarks: map[string]string{"nginx": "manual"},
			wantUnit:  host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive},
		},
		{
			name: "never_healthy_and_was_stopped_and_disabled",
			before: func(t *testing.T, f *host.Fake) {
				t.Helper()
				f.PutPackage("nginx", true)
				require.NoError(t, f.StopUnit(t.Context(), webUnit))
				require.NoError(t, f.DisableUnit(t.Context(), webUnit))
			},
			fail:      unhealthy,
			wantErr:   "instance web did not become healthy within 1ms",
			wantMarks: map[string]string{"nginx": "auto"},
			wantUnit:  host.UnitState{Exists: true, Active: host.UnitInactive},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newWebEngine(t, true)
			tt.before(t, f)
			tt.fail(e, f)

			_, err := e.Install(t.Context(), webRequest)
			require.ErrorContains(t, err, tt.wantErr)

			assert.Equal(t, tt.wantMarks, marks(t, f, "nginx"))
			assert.Equal(t, tt.wantUnit, unitOn(t, f, webUnit))

			keys, err := repo.List()
			require.NoError(t, err)
			assert.Empty(t, keys)
			assert.Empty(t, mustReadDir(t, f, testStateDir+"/instances"))
		})
	}
}

// aptFailsLate is a machine on which apt installs what it was asked to and
// then fails, as it does when the script of a later package fails. cancel,
// when set, stands for a Ctrl-C at that moment in place of the failure.
type aptFailsLate struct {
	*host.Fake

	cancel context.CancelFunc
}

func (h *aptFailsLate) InstallPackages(ctx context.Context, names []string) error {
	if err := h.Fake.InstallPackages(ctx, names); err != nil {
		return err
	}

	if h.cancel != nil {
		h.cancel()

		return nil
	}

	return errors.New("could not install packages: apt-get exited 100")
}

// The scripts of the package start the unit in the package's step. An apply
// that ends between that step and the unit's own still stops the unit.
func TestInstall_Machine_FailsAfterThePackage(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run("canceled_"+map[bool]string{false: "no", true: "yes"}[canceled], func(t *testing.T) {
			e, f, repo := newWebEngine(t, true)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			machine := &aptFailsLate{Fake: f}
			if canceled {
				machine.cancel = cancel
			}

			e.host = machine

			_, err := e.Install(ctx, webRequest)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "could not undo")

			assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, unitOn(t, f, webUnit))
			assert.Equal(t, map[string]string{"nginx": "auto"}, marks(t, f, "nginx"))

			keys, err := repo.List()
			require.NoError(t, err)
			assert.Empty(t, keys)
			assert.Empty(t, mustReadDir(t, f, testStateDir+"/instances"))
		})
	}
}

// A brrito that is killed once apt installed the package leaves a unit that
// runs and that its own step never reached. State and the journal know of
// it all the same.
func TestInstall_Machine_Killed(t *testing.T) {
	killed := func(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
		t.Helper()

		e, f, _ := newWebEngine(t, true)
		e.host = &installDies{Fake: f}

		assert.PanicsWithValue(t, "killed", func() { _, _ = e.Install(t.Context(), webRequest) })
		require.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, unitOn(t, f, webUnit))

		e, _, repo := withEngine(t, f)
		e.recipes = webCatalog(t, webRecipe)

		assert.Equal(t, []string{"unit " + webUnit, "package nginx"}, recordedOf(t, repo, webKey))

		return e, f, repo
	}

	gone := func(t *testing.T, f *host.Fake, repo *state.Repo) {
		t.Helper()

		assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, unitOn(t, f, webUnit))
		assert.Equal(t, map[string]string{"nginx": "auto"}, marks(t, f, "nginx"))

		keys, err := repo.List()
		require.NoError(t, err)
		assert.Empty(t, keys)
	}

	t.Run("remove", func(t *testing.T) {
		e, f, repo := killed(t)

		require.NoError(t, e.Remove(t.Context(), webKey, false))
		gone(t, f, repo)
	})

	t.Run("next_install_fails", func(t *testing.T) {
		e, f, repo := killed(t)
		unhealthy(e, f)

		_, err := e.Install(t.Context(), webRequest)
		require.ErrorContains(t, err, "instance web did not become healthy")
		gone(t, f, repo)
	})

	t.Run("next_install_finishes", func(t *testing.T) {
		e, f, repo := killed(t)

		plan, err := e.Install(t.Context(), webRequest)
		require.NoError(t, err)
		// A unit an apply left half done starts over.
		assert.Equal(t, []string{"none package nginx", "update unit " + webUnit}, summary(plan))
		assert.Equal(t, []string{"package nginx", "unit " + webUnit}, recordedOf(t, repo, webKey))
		assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, unitOn(t, f, webUnit))

		require.NoError(t, e.Remove(t.Context(), webKey, false))
		gone(t, f, repo)
	})
}

// The wait gives up on a unit that is at rest, whatever answers on the port.
func TestInstall_Machine_StoppedBeforeHealthy(t *testing.T) {
	e, f, _ := newWebEngine(t, true)
	e.healthTimeout = time.Minute

	f.OnHTTP(func(string) (int, error) {
		f.SetUnitActive(webUnit, host.UnitInactive)

		return 200, nil
	})

	_, err := e.Install(t.Context(), webRequest)
	require.EqualError(t, err, "instance web stopped before it became healthy: unit nginx.service is inactive")
}

func TestDoctorAndRepair_Machine(t *testing.T) {
	e, f, _ := newWebEngine(t, true)

	_, err := e.Install(t.Context(), webRequest)
	require.NoError(t, err)

	plan, err := e.Doctor(t.Context(), webKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "%v", summary(plan))

	// Someone stopped nginx and took it out of the boot.
	require.NoError(t, f.StopUnit(t.Context(), webUnit))
	require.NoError(t, f.DisableUnit(t.Context(), webUnit))

	plan, err = e.Doctor(t.Context(), webKey)
	require.NoError(t, err)
	assert.Equal(t, []string{"none package nginx", "update unit " + webUnit}, summary(plan))
	assert.Equal(t, []resource.Difference{
		{Field: "enabled", Have: "false", Want: "true"},
		{Field: "active", Have: "inactive", Want: "active"},
	}, plan.Steps[1].Differences)

	_, err = e.Repair(t.Context(), webKey)
	require.NoError(t, err)
	assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, unitOn(t, f, webUnit))

	// An admin removed the package, and brrito installs it again.
	f.RemovePackage("nginx")

	plan, err = e.Repair(t.Context(), webKey)
	require.NoError(t, err)
	assert.Equal(t, []string{"create package nginx", "create unit " + webUnit}, summary(plan))
	assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, unitOn(t, f, webUnit))
}

func TestStatus_Machine(t *testing.T) {
	e, f, _ := newWebEngine(t, true)

	_, err := e.Install(t.Context(), webRequest)
	require.NoError(t, err)

	key, err := e.Find("web")
	require.NoError(t, err)
	assert.Equal(t, webKey, key)

	status, err := e.Status(t.Context(), key)
	require.NoError(t, err)
	assert.Equal(t, webUnit, status.Unit)
	assert.True(t, status.Enabled)
	assert.Equal(t, host.UnitActive, status.Active)
	assert.Equal(t, &Health{URL: webHealth, OK: true}, status.Health)

	require.NoError(t, f.StopUnit(t.Context(), webUnit))

	// Another program answers on the port, which is not the app.
	f.OnHTTP(func(string) (int, error) { return 200, nil })

	status, err = e.Status(t.Context(), key)
	require.NoError(t, err)
	assert.Equal(t, &Health{URL: webHealth, Detail: "answered 200, but unit nginx.service is inactive"}, status.Health)

	statuses, err := e.List(t.Context())
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.Equal(t, webKey, statuses[0].Instance.Key)
	assert.Equal(t, webUnit, statuses[0].Unit)
}

// A package another instance lists beside its app is the same package, and
// stays installed by hand while either needs it.
func TestRemove_Machine_PackageShared(t *testing.T) {
	e, f, _ := newWebEngine(t, true)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"web/recipe.toml": {Data: []byte(webRecipe)},
		"tool/recipe.toml": {Data: []byte(`schema = 1
name = "tool"
description = "An app that needs nginx beside it"

[apt]
packages = ["nginx"]

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["tool"]
`)},
		"tool/versions.lock": {Data: []byte(demoLock)},
	})
	require.NoError(t, err)

	e.recipes = c
	f.OnHTTP(func(string) (int, error) { return 200, nil })

	_, err = e.Install(t.Context(), webRequest)
	require.NoError(t, err)

	_, err = e.Install(t.Context(), toolRequest)
	require.NoError(t, err)

	require.NoError(t, e.Remove(t.Context(), webKey, false))
	assert.Equal(t, map[string]string{"nginx": "manual"}, marks(t, f, "nginx"))

	require.NoError(t, e.Remove(t.Context(), toolKey, false))
	assert.Equal(t, map[string]string{"nginx": "auto"}, marks(t, f, "nginx"))
}
