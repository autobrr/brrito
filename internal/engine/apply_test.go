package engine

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	demoUnit     = "brrito-demo.service"
	demoUnitPath = "/etc/systemd/system/" + demoUnit
	demoDir      = testStateDir + "/instances/ze0s/demo"
	demoLink     = demoDir + "/current"
	demoJournal  = demoDir + "/journal.json"
	demoConfig   = testHome + "/.config/demo"

	testUnitDir = "/etc/systemd/system"
)

var demoKey = state.Key{Owner: "ze0s", Name: "demo"}

// demoHome is the owner's home after an install of the demo recipe on its
// defaults.
func demoHome() map[string]string {
	return map[string]string{
		testHome:                     "dir 0755 1000:1000",
		testHome + "/.config":        "dir 0755 1000:1000",
		demoConfig:                   "dir 0700 1000:1000",
		demoConfig + "/logs":         "dir 0755 1000:1000",
		demoConfig + "/config.toml":  "file 0600 1000:1000 host = \"127.0.0.1\"\nport = 7474\n",
		demoConfig + "/managed.conf": "file 0644 1000:1000 peer_port=10000\n",
	}
}

// emptyHome is the owner's home before brrito did anything.
func emptyHome() map[string]string {
	return map[string]string{testHome: "dir 0755 1000:1000"}
}

// noInstances is the state directory with no instance in it. The lock file
// and the directory for instances stay once brrito made them.
func noInstances() map[string]string {
	return map[string]string{
		testStateDir:                "dir 0755 0:0",
		testStateDir + "/instances": "dir 0755 0:0",
		testStateDir + "/lock":      "file 0600 0:0 ",
	}
}

func storeDir(version string) string {
	return testStoreDir + "/demo/" + store.Artifact{Version: version, SHA256: testSHA256, Format: store.FormatTarGz, Bins: []string{"demo"}}.ID()
}

// healthy makes the demo app answer for as long as its unit runs.
func healthy(f *host.Fake) {
	f.OnHTTP(func(string) (int, error) {
		if f.Unit(demoUnit).Active != host.UnitActive {
			return 0, syscall.ECONNREFUSED
		}

		return 200, nil
	})
}

// unhealthy makes the app never answer, and the engine give up on it at once.
func unhealthy(e *Engine, f *host.Fake) {
	f.OnHTTP(nil)

	e.healthTimeout = time.Millisecond
}

// listen collects the engine's events, one line each.
func listen(e *Engine) *[]string {
	var lines []string

	e.OnEvent(func(event Event) {
		line := event.Type.String()

		switch event.Type {
		case EventStep, EventStepDone:
			line += " " + event.Action.String() + " " + event.Kind + " " + event.ID
		case EventRestart:
			line += " " + event.Kind + " " + event.ID
		case EventHealthWait, EventHealthy:
			line += " " + event.URL
		case EventBuild, EventBuilt:
			line += " " + event.ID + " " + event.Builder
		case EventRollback:
			line += " " + event.Err.Error()
		case EventRetry:
			line += " " + event.URL
		}

		lines = append(lines, line)
	})

	return &lines
}

// recorded lists the resources state holds of the demo instance, one line each.
func recorded(t *testing.T, repo *state.Repo) []string {
	t.Helper()

	return recordedOf(t, repo, demoKey)
}

// recordedOf lists the resources state holds of an instance, one line each.
func recordedOf(t *testing.T, repo *state.Repo, key state.Key) []string {
	t.Helper()

	instance, err := repo.FindByKey(key)
	require.NoError(t, err)

	lines := make([]string, 0, len(instance.Resources))
	for _, r := range instance.Resources {
		lines = append(lines, r.Kind+" "+r.ID)
	}

	return lines
}

func assertNotInstalled(t *testing.T, f *host.Fake, repo *state.Repo) {
	t.Helper()

	assert.Equal(t, emptyHome(), picture(t, f, testHome))
	assert.Equal(t, map[string]string{testUnitDir: "dir 0755 0:0"}, picture(t, f, testUnitDir))
	assert.Equal(t, noInstances(), picture(t, f, testStateDir))
	assert.Equal(t, host.FakeUnit{Active: host.UnitInactive}, withoutStarts(f.Unit(demoUnit)))

	_, err := repo.FindByKey(demoKey)
	assert.ErrorIs(t, err, state.ErrNotFound)
}

// withoutStarts drops what a unit did in the past, to compare what it is now.
func withoutStarts(unit host.FakeUnit) host.FakeUnit {
	unit.Starts = 0
	unit.Started = ""

	return unit
}

// A value with quotes and backslashes reaches the config as the value, and
// one that no file can hold never gets that far.
func TestInstall_ValueEscaped(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	host := `@a "b" \c`

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"host": host}})
	require.NoError(t, err)

	data, err := f.ReadFile(demoConfig + "/config.toml")
	require.NoError(t, err)
	assert.Equal(t, "host = \"@a \\\"b\\\" \\\\c\"\nport = 7474\n", string(data))

	var config struct {
		Host string `toml:"host"`
	}
	require.NoError(t, toml.Unmarshal(data, &config))
	assert.Equal(t, host, config.Host)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "second", Set: map[string]string{"host": "a\x1b[2Jb"}})
	require.EqualError(t, err, "invalid value for input 'host': value has a control character, such as a line break or a tab, at byte 1")
}

// Each file is escaped for its own format: QSettings reads a leading @ as a
// type, and TOML does not.
func TestInstall_ValueEscapedPerFormat(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	recipes, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":            {Data: []byte(demoRecipe)},
		"demo/versions.lock":          {Data: []byte(demoLock)},
		"demo/templates/config.toml":  {Data: []byte("host = \"{{inputs.host}}\"\n")},
		"demo/templates/managed.conf": {Data: []byte("host=\"{{inputs.host}}\"\n")},
	})
	require.NoError(t, err)

	e.recipes = recipes

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"host": "@a"}})
	require.NoError(t, err)

	data, err := f.ReadFile(demoConfig + "/config.toml")
	require.NoError(t, err)
	assert.Equal(t, "host = \"@a\"\n", string(data))

	data, err = f.ReadFile(demoConfig + "/managed.conf")
	require.NoError(t, err)
	assert.Equal(t, "host=\"@@a\"\n", string(data))
}

func TestInstall_New(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	events := listen(e)

	plan, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	assert.Equal(t, demoHome(), picture(t, f, testHome))

	target, err := f.Readlink(demoLink)
	require.NoError(t, err)
	assert.Equal(t, storeDir("2.0.0"), target)

	// The program the unit starts is there, through the link.
	_, err = f.Stat(demoLink + "/bin/demo")
	require.NoError(t, err)

	unit := f.Unit(demoUnit)
	assert.True(t, unit.Enabled)
	assert.Equal(t, host.UnitActive, unit.Active)
	assert.Equal(t, 1, unit.Starts)
	assert.Contains(t, unit.Started, "ExecStart="+demoLink+"/bin/demo --config="+demoConfig+" --port=7474\n")

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, plan.Instance, *instance)
	assert.Equal(t, "2.0.0", instance.Version)
	assert.Equal(t, map[string]string{"host": "127.0.0.1", "port": "7474", "peer_port": "10000"}, instance.Inputs)

	assert.Equal(t, []string{
		"package ca-certificates",
		"artifact " + demoLink,
		"dir " + demoConfig,
		"dir " + demoConfig + "/logs",
		"file " + demoConfig + "/config.toml",
		"file " + demoConfig + "/managed.conf",
		"unit " + demoUnit,
	}, recorded(t, repo))

	// The journal goes once the apply is committed.
	names, err := f.ReadDir(demoDir)
	require.NoError(t, err)
	assert.Equal(t, []string{"current", "state.json"}, names)

	assert.Equal(t, []string{
		"step create artifact " + demoLink,
		"step_done create artifact " + demoLink,
		"step create dir " + demoConfig,
		"step_done create dir " + demoConfig,
		"step create dir " + demoConfig + "/logs",
		"step_done create dir " + demoConfig + "/logs",
		"step create file " + demoConfig + "/config.toml",
		"step_done create file " + demoConfig + "/config.toml",
		"step create file " + demoConfig + "/managed.conf",
		"step_done create file " + demoConfig + "/managed.conf",
		"step create unit " + demoUnit,
		"step_done create unit " + demoUnit,
		"health_wait http://127.0.0.1:7474/healthz",
		"healthy http://127.0.0.1:7474/healthz",
	}, *events)
}

func TestInstall_Again(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	before := picture(t, f, testHome, testUnitDir, testStateDir)
	events := listen(e)

	plan, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	assert.False(t, plan.Changes())
	assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
	// Nothing changed, so the app was left running.
	assert.Equal(t, 1, f.Unit(demoUnit).Starts)

	assert.Equal(t, []string{
		"health_wait http://127.0.0.1:7474/healthz",
		"healthy http://127.0.0.1:7474/healthz",
	}, *events)
}

func TestInstall_Change(t *testing.T) {
	tests := []struct {
		name string
		req  Request
		// wantEvents are the events up to the health wait.
		wantEvents []string
		wantStarts int
	}{
		{
			// The unit is as it should be, and the app has to read its
			// config again all the same.
			name: "managed_file",
			req:  Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"peer_port": "51413"}},
			wantEvents: []string{
				"step update file " + demoConfig + "/managed.conf",
				"step_done update file " + demoConfig + "/managed.conf",
				"restart unit " + demoUnit,
			},
			wantStarts: 2,
		},
		{
			// The unit runs through the link, so its file is the same for
			// every version.
			name: "version",
			req:  Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"},
			wantEvents: []string{
				"step update artifact " + demoLink,
				"step_done update artifact " + demoLink,
				"restart unit " + demoUnit,
			},
			wantStarts: 2,
		},
		{
			// A unit whose file changed restarts as its own step, and once.
			name: "unit_and_managed_file",
			req:  Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"port": "8080", "peer_port": "51413"}},
			wantEvents: []string{
				"step update file " + demoConfig + "/managed.conf",
				"step_done update file " + demoConfig + "/managed.conf",
				"step update unit " + demoUnit,
				"step_done update unit " + demoUnit,
			},
			wantStarts: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newEngine(t)
			healthy(f)

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			events := listen(e)

			_, err = e.Install(t.Context(), tt.req)
			require.NoError(t, err)

			require.Greater(t, len(*events), 2)
			assert.Equal(t, tt.wantEvents, (*events)[:len(*events)-2])
			assert.Equal(t, tt.wantStarts, f.Unit(demoUnit).Starts)
			assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

			_, err = f.Stat(demoJournal)
			assert.ErrorIs(t, err, syscall.ENOENT)
		})
	}
}

// A seeded file is written once, so an input that only it holds never reaches
// an app that is already installed. The service's environment is rewritten
// with the unit, and carries the change.
func TestInstall_Change_Environment(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
	assert.Contains(t, f.Unit(demoUnit).Started, "Environment=\"DEMO_HOST=127.0.0.1\"\n")

	events := listen(e)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"host": "0.0.0.0"}})
	require.NoError(t, err)

	require.Greater(t, len(*events), 2)
	assert.Equal(t, []string{
		"step update unit " + demoUnit,
		"step_done update unit " + demoUnit,
	}, (*events)[:len(*events)-2])

	config, err := f.ReadFile(demoConfig + "/config.toml")
	require.NoError(t, err)
	assert.Equal(t, "host = \"127.0.0.1\"\nport = 7474\n", string(config))

	unit := f.Unit(demoUnit)
	assert.Equal(t, 2, unit.Starts)
	assert.Contains(t, unit.Started, "Environment=\"DEMO_HOST=0.0.0.0\"\n")

	// An input set to nothing still reaches the app, as nothing.
	empty := demoRequest
	empty.Set = map[string]string{"host": ""}

	_, err = e.Install(t.Context(), empty)
	require.NoError(t, err)
	assert.Contains(t, f.Unit(demoUnit).Started, "Environment=\"DEMO_HOST=\"\n")
}

func TestInstall_Upgrade(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
	require.NoError(t, err)

	plan, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "2.0.0"})
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", plan.Instance.Version)

	target, err := f.Readlink(demoLink)
	require.NoError(t, err)
	assert.Equal(t, storeDir("2.0.0"), target)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version)
	assert.Len(t, instance.Resources, 7)

	// The version before stays in the store, for a way back.
	_, err = f.Stat(storeDir("1.0.0") + "/bin/demo")
	require.NoError(t, err)
}

func TestInstall_SecondInstance(t *testing.T) {
	e, f, repo := newEngine(t)
	f.OnHTTP(func(string) (int, error) { return 200, nil })

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	plan, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "demo2"})
	require.NoError(t, err)

	// The second one moved off every port the first holds.
	assert.Equal(t, map[string]string{"host": "127.0.0.1", "port": "7475", "peer_port": "10001"}, plan.Instance.Inputs)
	assert.Equal(t, "http://127.0.0.1:7475/healthz", plan.Health)

	second := picture(t, f, testHome+"/.config/demo2", testStateDir+"/instances/ze0s/demo2")

	require.NoError(t, e.Remove(t.Context(), demoKey, true))

	// Removing one leaves the other whole and running.
	assert.Equal(t, second, picture(t, f, testHome+"/.config/demo2", testStateDir+"/instances/ze0s/demo2"))
	assert.Equal(t, host.UnitActive, f.Unit("brrito-demo2.service").Active)
	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)

	keys, err := repo.List()
	require.NoError(t, err)
	assert.Equal(t, []state.Key{{Owner: "ze0s", Name: "demo2"}}, keys)
}

// restartDelay is how long systemd waits to start a crashed program again,
// as the unit's RestartSec says, and a bit. The bit keeps a restart off the
// instants the engine checks at.
const restartDelay = 5*time.Second + 100*time.Millisecond

func TestInstall_HealthWait(t *testing.T) {
	t.Run("answers_late", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, _ := newEngine(t)
			e.healthInterval = defaultHealthInterval

			// The unit is up at once and the app takes its time.
			checks := 0

			f.OnHTTP(func(string) (int, error) {
				checks++
				if checks < 5 {
					return 503, nil
				}

				return 204, nil
			})

			start := time.Now()

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			assert.Equal(t, 5, checks)
			assert.Equal(t, 4*defaultHealthInterval, time.Since(start))
		})
	})

	t.Run("never_answers", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, repo := newEngine(t)
			e.healthInterval = defaultHealthInterval
			f.OnHTTP(func(string) (int, error) { return 503, nil })

			start := time.Now()

			_, err := e.Install(t.Context(), demoRequest)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 1m0s: http://127.0.0.1:7474/healthz answered 503")

			assert.Equal(t, defaultHealthTimeout, time.Since(start))
			assertNotInstalled(t, f, repo)
		})
	})

	// An app with every path behind a login of its own answers a check,
	// which has none to give, with 401. Any other app that does is not up.
	t.Run("asks_for_a_login", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, repo := newEngine(t)
			e.healthInterval = defaultHealthInterval
			f.OnHTTP(func(string) (int, error) { return 401, nil })

			_, err := e.Install(t.Context(), demoRequest)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 1m0s: http://127.0.0.1:7474/healthz answered 401")
			assertNotInstalled(t, f, repo)

			recipeTOML := strings.Replace(demoRecipe, `http = "/healthz"`, "http = \"/healthz\"\nlogin = true", 1)
			require.NotEqual(t, demoRecipe, recipeTOML)

			e.recipes = demoCatalog(t, recipeTOML)

			plan, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)
			assert.True(t, plan.HealthLogin)

			status, err := e.Status(t.Context(), demoKey)
			require.NoError(t, err)
			assert.Equal(t, &Health{URL: "http://127.0.0.1:7474/healthz", OK: true}, status.Health)

			require.NoError(t, e.Restart(t.Context(), demoKey))

			// No other status counts for it.
			f.OnHTTP(func(string) (int, error) { return 403, nil })

			err = e.Restart(t.Context(), demoKey)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 1m0s: http://127.0.0.1:7474/healthz answered 403")

			// With the login turned off in the app nothing is in front of
			// its route, and it is not up as brrito set it up.
			f.OnHTTP(func(string) (int, error) { return 200, nil })

			err = e.Restart(t.Context(), demoKey)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 1m0s: http://127.0.0.1:7474/healthz answered 200 without the login it has to ask for")

			status, err = e.Status(t.Context(), demoKey)
			require.NoError(t, err)
			assert.Equal(t, &Health{URL: "http://127.0.0.1:7474/healthz", Detail: "answered 200 without the login it has to ask for"}, status.Health)
		})
	})

	t.Run("recipe_sets_the_wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, repo := newEngine(t)
			e.healthInterval = defaultHealthInterval

			recipeTOML := strings.Replace(demoRecipe, `http = "/healthz"`, "http = \"/healthz\"\ntimeout = \"5m\"", 1)
			require.NotEqual(t, demoRecipe, recipeTOML)

			e.recipes = demoCatalog(t, recipeTOML)

			var waits []time.Duration

			e.OnEvent(func(event Event) {
				if event.Type == EventHealthWait {
					waits = append(waits, event.Timeout)
				}
			})

			f.OnHTTP(func(string) (int, error) { return 503, nil })

			start := time.Now()

			_, err := e.Install(t.Context(), demoRequest)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 5m0s: http://127.0.0.1:7474/healthz answered 503")

			assert.Equal(t, 5*time.Minute, time.Since(start))
			assert.Equal(t, []time.Duration{5 * time.Minute}, waits)
			assertNotInstalled(t, f, repo)
		})
	})

	t.Run("answers_at_once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, _ := newEngine(t)
			e.healthInterval = defaultHealthInterval

			checks := 0

			f.OnHTTP(func(string) (int, error) {
				checks++

				return 200, nil
			})

			start := time.Now()

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			// The first answer counts once the unit is still on the same run
			// one check later.
			assert.Equal(t, 2, checks)
			assert.Equal(t, defaultHealthInterval, time.Since(start))
		})
	})

	t.Run("crashes_once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, repo := newEngine(t)
			e.healthInterval = defaultHealthInterval

			// The first run dies before it answers, and systemd starts the
			// program again after RestartSec. The restart lands between two
			// checks, so which comes first is fixed.
			crashed := false

			f.OnHTTP(func(string) (int, error) {
				if !crashed {
					crashed = true
					f.SetUnitActive(demoUnit, host.UnitActivating)
					time.AfterFunc(restartDelay, func() { f.SetUnitActive(demoUnit, host.UnitActive) })

					return 0, syscall.ECONNREFUSED
				}

				return 200, nil
			})

			start := time.Now()

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			// The check at 5.5 s finds the new run, and the one at 6 s
			// finds it still there.
			assert.Equal(t, 6*time.Second, time.Since(start))

			_, err = repo.FindByKey(demoKey)
			require.NoError(t, err)
		})
	})

	t.Run("crash_loop_and_the_port_taken", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, repo := newEngine(t)
			e.healthInterval = defaultHealthInterval

			// Another program holds the port and answers. The app dies at
			// once on every start, since it can't listen, and a check lands
			// in the moment its unit is active.
			f.OnHTTP(func(string) (int, error) {
				f.SetUnitActive(demoUnit, host.UnitActivating)
				time.AfterFunc(restartDelay, func() {
					if f.Unit(demoUnit).Active == host.UnitActivating {
						f.SetUnitActive(demoUnit, host.UnitActive)
					}
				})

				return 200, nil
			})

			start := time.Now()

			_, err := e.Install(t.Context(), demoRequest)
			require.EqualError(t, err, "instance ze0s/demo stopped before it became healthy: unit brrito-demo.service started it 4 times")

			// It gave up at the check after the third restart, and not at
			// the deadline.
			assert.Equal(t, 33*defaultHealthInterval, time.Since(start))
			assertNotInstalled(t, f, repo)
		})
	})

	t.Run("up_after_two_restarts", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, _ := newEngine(t)
			e.healthInterval = defaultHealthInterval

			// The app ends twice before it stays up, and the unit starts it
			// again each time. Three starts are not enough to give up.
			restarts := 0

			f.OnHTTP(func(string) (int, error) {
				if restarts < 2 {
					restarts++
					f.SetUnitActive(demoUnit, host.UnitActive)

					return 0, syscall.ECONNREFUSED
				}

				return 200, nil
			})

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			assert.Equal(t, 2, restarts)
		})
	})

	t.Run("restarts_between_checks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, repo := newEngine(t)
			e.healthInterval = defaultHealthInterval

			// A drop-in made RestartSec shorter than the time between two
			// checks. The app dies and is back by the next check, and every
			// check finds another run while another program answers.
			f.OnHTTP(func(string) (int, error) {
				f.SetUnitActive(demoUnit, host.UnitActive)

				return 200, nil
			})

			start := time.Now()

			_, err := e.Install(t.Context(), demoRequest)
			require.EqualError(t, err, "instance ze0s/demo stopped before it became healthy: unit brrito-demo.service started it 4 times")

			// Each check found another run, and the fourth ended the wait.
			assert.Equal(t, 3*defaultHealthInterval, time.Since(start))

			assertNotInstalled(t, f, repo)
		})
	})

	t.Run("cut_off", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, f, _ := newEngine(t)
			e.healthInterval = defaultHealthInterval

			// The app answers 503, and then hangs past the deadline. A check
			// the deadline cut off says nothing about the app.
			checks := 0

			f.OnHTTP(func(string) (int, error) {
				checks++
				if checks == 1 {
					return 503, nil
				}

				time.Sleep(time.Minute)

				return 0, syscall.ETIMEDOUT
			})

			_, err := e.Install(t.Context(), demoRequest)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 1m0s: http://127.0.0.1:7474/healthz answered 503")
		})
	})

	t.Run("unit_unreadable", func(t *testing.T) {
		e, f, repo := newEngine(t)

		h := &unitStateFails{Fake: f}
		e.host = h

		// systemd can't say what the unit does during the wait, after the
		// app was asked once.
		f.OnHTTP(func(string) (int, error) {
			h.fail = true

			return 503, nil
		})

		_, err := e.Install(t.Context(), demoRequest)
		require.ErrorIs(t, err, syscall.EIO)
		require.ErrorContains(t, err, "could not wait for instance to become healthy: ze0s/demo")

		assertNotInstalled(t, f, repo)
	})

	t.Run("stops", func(t *testing.T) {
		for _, active := range []string{host.UnitInactive, host.UnitFailed} {
			t.Run(active, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					e, f, repo := newEngine(t)

					// The app ends twice and the unit starts it again. Then
					// something stops the unit, or systemd gives up on
					// starting the program. A unit at rest has no run, and
					// that is not a fourth start.
					checks := 0

					f.OnHTTP(func(string) (int, error) {
						checks++
						if checks < 3 {
							f.SetUnitActive(demoUnit, host.UnitActive)
						} else {
							f.SetUnitActive(demoUnit, active)
						}

						return 0, syscall.ECONNREFUSED
					})

					start := time.Now()

					_, err := e.Install(t.Context(), demoRequest)
					require.EqualError(t, err, "instance ze0s/demo stopped before it became healthy: unit brrito-demo.service is "+active)

					// It gave up at the check after the stop, and not at the
					// deadline.
					assert.Equal(t, 3*e.healthInterval, time.Since(start))

					// The undo takes the unit away, failed or not.
					assertNotInstalled(t, f, repo)
				})
			})
		}
	})

	t.Run("refused", func(t *testing.T) {
		// On a fake clock, since a slow machine can spend the millisecond
		// before the first check, and the error then says the app was never
		// asked.
		synctest.Test(t, func(t *testing.T) {
			e, f, _ := newEngine(t)
			unhealthy(e, f)

			_, err := e.Install(t.Context(), demoRequest)
			require.EqualError(t, err, "instance ze0s/demo did not become healthy within 1ms: could not reach: http://127.0.0.1:7474/healthz: connection refused")
		})
	})

	t.Run("canceled", func(t *testing.T) {
		e, f, repo := newEngine(t)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		f.OnHTTP(func(string) (int, error) {
			cancel()

			return 503, nil
		})

		_, err := e.Install(ctx, demoRequest)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "could not wait for instance to become healthy: ze0s/demo")

		// The undo ran, canceled or not.
		assertNotInstalled(t, f, repo)
	})
}

func TestInstall_RolledBack_New(t *testing.T) {
	tests := []struct {
		name    string
		fail    func(e *Engine, f *host.Fake)
		wantErr string
		// wantStored is whether the artifact reached the store, where it stays.
		wantStored bool
	}{
		{
			name: "download_fails",
			fail: func(e *Engine, _ *host.Fake) {
				artifacts, ok := e.store.(*fakeStore)
				if ok {
					artifacts.err = errors.New("connection reset")
				}
			},
			wantErr: "could not apply instance: ze0s/demo: could not store artifact: demo 2.0.0: connection reset",
		},
		{
			name:       "unit_fails_to_start",
			fail:       func(_ *Engine, f *host.Fake) { f.FailUnit(demoUnit) },
			wantErr:    "could not apply instance: ze0s/demo: could not apply unit: " + demoUnit,
			wantStored: true,
		},
		{
			name:       "app_never_answers",
			fail:       unhealthy,
			wantErr:    "instance ze0s/demo did not become healthy within 1ms",
			wantStored: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newEngine(t)
			healthy(f)
			tt.fail(e, f)

			events := listen(e)

			_, err := e.Install(t.Context(), demoRequest)
			require.ErrorContains(t, err, tt.wantErr)

			assertNotInstalled(t, f, repo)

			require.NotEmpty(t, *events)
			assert.Equal(t, "rollback "+err.Error(), (*events)[len(*events)-1])

			_, err = f.Stat(storeDir("2.0.0"))
			if tt.wantStored {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, syscall.ENOENT)
			}
		})
	}
}

func TestInstall_RolledBack_Retry(t *testing.T) {
	e, f, repo := newEngine(t)
	unhealthy(e, f)

	_, err := e.Install(t.Context(), demoRequest)
	require.Error(t, err)

	assertNotInstalled(t, f, repo)

	// Nothing of the failed try is in the way of the next one.
	e, _, _ = withEngine(t, f)
	healthy(f)

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	assert.Equal(t, demoHome(), picture(t, f, testHome))
	assert.Len(t, recorded(t, repo), 7)
}

func TestInstall_RolledBack_Change(t *testing.T) {
	// The change takes a new version, a new managed file and a new unit file.
	change := Request{
		Recipe:  "demo",
		Owner:   "ze0s",
		Version: "2.0.0",
		Set:     map[string]string{"port": "8080", "peer_port": "51413"},
	}

	tests := []struct {
		name string
		req  Request
		fail func(e *Engine, f *host.Fake)
		// wantStarts counts the first install too.
		wantStarts int
	}{
		{
			// Nothing the app runs on was touched, so the app is not either.
			name: "download_fails",
			req:  change,
			fail: func(e *Engine, _ *host.Fake) {
				artifacts, ok := e.store.(*fakeStore)
				if ok {
					artifacts.err = errors.New("connection reset")
				}
			},
			wantStarts: 1,
		},
		{
			// The app restarted on the new unit file, and once more on the
			// one put back.
			name:       "app_never_answers",
			req:        change,
			fail:       unhealthy,
			wantStarts: 3,
		},
		{
			// The unit file stayed the same, and the app still started
			// over on the new config.
			name:       "app_never_answers_after_restart",
			req:        Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"peer_port": "51413"}},
			fail:       unhealthy,
			wantStarts: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newEngine(t)
			healthy(f)

			_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
			require.NoError(t, err)

			before := picture(t, f, testHome, testUnitDir, testStateDir)
			started := f.Unit(demoUnit).Started

			tt.fail(e, f)

			_, err = e.Install(t.Context(), tt.req)
			require.Error(t, err)

			// State and the journal are part of the picture: the instance
			// is recorded as it was, and no journal is left.
			assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))

			assert.Equal(t, host.FakeUnit{
				Enabled: true,
				Active:  host.UnitActive,
				Started: started,
				Starts:  tt.wantStarts,
			}, f.Unit(demoUnit))
		})
	}
}

// watchHost notes whether the app runs each time a file is written.
type watchHost struct {
	*host.Fake

	path    string
	running []bool
}

func (h *watchHost) WriteFile(name string, data []byte, perm fs.FileMode) error {
	if name == h.path {
		h.running = append(h.running, h.Unit(demoUnit).Active == host.UnitActive)
	}

	return h.Fake.WriteFile(name, data, perm)
}

func TestInstall_RolledBack_StopsFirst(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	watch := &watchHost{Fake: f, path: demoConfig + "/managed.conf"}
	e.host = watch

	unhealthy(e, f)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"peer_port": "51413"}})
	require.Error(t, err)

	// The apply writes the file under the running app and restarts it. The
	// undo stops the app before it puts the file back.
	assert.Equal(t, []bool{true, false}, watch.running)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
}

func TestInstall_RolledBack_Stopped(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	// The user stopped the app, and an apply starts it again.
	require.NoError(t, f.StopUnit(t.Context(), demoUnit))

	unhealthy(e, f)

	_, err = e.Install(t.Context(), demoRequest)
	require.Error(t, err)

	// It did not answer, so it is back to stopped, as the user left it.
	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)
	assert.True(t, f.Unit(demoUnit).Enabled)
	assert.Equal(t, 2, f.Unit(demoUnit).Starts)
}

func TestInstall_StaleResource(t *testing.T) {
	stale := demoConfig + "/old.conf"

	// install leaves a demo instance whose state lists one file more than
	// the recipe has, as after a recipe that dropped it.
	install := func(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
		t.Helper()

		e, f, repo := newEngine(t)
		healthy(f)

		_, err := e.Install(t.Context(), demoRequest)
		require.NoError(t, err)

		file := resource.NewFile(f, stale, []byte("old\n"), resource.ModeManaged, 0o644, resource.Owner{UID: 1000, GID: 1000})
		require.NoError(t, file.Apply(t.Context()))

		attrs, err := file.Attrs()
		require.NoError(t, err)

		instance, err := repo.FindByKey(demoKey)
		require.NoError(t, err)

		instance.Resources = append(instance.Resources, state.Resource{Kind: resource.KindFile, ID: stale, Attrs: attrs})
		require.NoError(t, repo.Store(instance))

		return e, f, repo
	}

	t.Run("deleted", func(t *testing.T) {
		e, f, repo := install(t)

		plan, err := e.Install(t.Context(), demoRequest)
		require.NoError(t, err)

		steps := summary(plan)
		assert.Equal(t, "delete file "+stale, steps[len(steps)-1])

		assert.Equal(t, demoHome(), picture(t, f, testHome))
		assert.NotContains(t, recorded(t, repo), "file "+stale)
		// The app restarted without the file.
		assert.Equal(t, 2, f.Unit(demoUnit).Starts)
	})

	t.Run("deleted_after_unit_change", func(t *testing.T) {
		e, f, _ := install(t)
		events := listen(e)

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"port": "8080"}})
		require.NoError(t, err)

		// The unit restarted on its new file while the old file was still
		// there, so the app starts over once more without it.
		assert.Equal(t, []string{
			"step update unit " + demoUnit,
			"step_done update unit " + demoUnit,
			"step delete file " + stale,
			"step_done delete file " + stale,
			"restart unit " + demoUnit,
			"health_wait http://127.0.0.1:8080/healthz",
			"healthy http://127.0.0.1:8080/healthz",
		}, *events)
		assert.Equal(t, 3, f.Unit(demoUnit).Starts)
	})

	t.Run("kept", func(t *testing.T) {
		e, f, repo := newEngine(t)
		healthy(f)

		_, err := e.Install(t.Context(), demoRequest)
		require.NoError(t, err)

		// A recipe dropped a file that started as a seed. The user may
		// have made it theirs since.
		seeded := demoConfig + "/seeded.conf"

		file := resource.NewFile(f, seeded, []byte("mine\n"), resource.ModeSeed, 0o644, resource.Owner{UID: 1000, GID: 1000})
		require.NoError(t, file.Apply(t.Context()))

		attrs, err := file.Attrs()
		require.NoError(t, err)

		instance, err := repo.FindByKey(demoKey)
		require.NoError(t, err)

		instance.Resources = append(instance.Resources, state.Resource{Kind: resource.KindFile, ID: seeded, Attrs: attrs})
		require.NoError(t, repo.Store(instance))

		plan, err := e.Install(t.Context(), demoRequest)
		require.NoError(t, err)

		steps := summary(plan)
		assert.Equal(t, "keep file "+seeded, steps[len(steps)-1])

		// brrito forgot the file and left it, and nothing the app runs on
		// changed, so the app was left running too.
		data, err := f.ReadFile(seeded)
		require.NoError(t, err)
		assert.Equal(t, "mine\n", string(data))
		assert.NotContains(t, recorded(t, repo), "file "+seeded)
		assert.Equal(t, 1, f.Unit(demoUnit).Starts)
	})

	t.Run("put_back", func(t *testing.T) {
		e, f, repo := install(t)
		before := picture(t, f, testHome, testUnitDir, testStateDir)

		unhealthy(e, f)

		_, err := e.Install(t.Context(), demoRequest)
		require.Error(t, err)

		assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
		assert.Contains(t, recorded(t, repo), "file "+stale)
	})
}

// dyingHost is a machine on which brrito dies right after it wrote one file.
type dyingHost struct {
	*host.Fake

	path string
}

func (h *dyingHost) WriteFile(name string, data []byte, perm fs.FileMode) error {
	err := h.Fake.WriteFile(name, data, perm)

	if name == h.path {
		panic("killed")
	}

	return err
}

func TestInstall_Killed(t *testing.T) {
	// killed leaves a machine on which an install died with the managed
	// file written and the unit not yet.
	killed := func(t *testing.T) (*host.Fake, *state.Repo) {
		t.Helper()

		e, f, repo := newEngine(t)
		e.host = &dyingHost{Fake: f, path: demoConfig + "/managed.conf"}

		assert.PanicsWithValue(t, "killed", func() {
			_, _ = e.Install(t.Context(), demoRequest)
		})

		_, err := f.Stat(demoConfig + "/managed.conf")
		require.NoError(t, err)

		// State knows of all that is on the machine, and the journal of
		// what was there before.
		assert.Equal(t, []string{
			"package ca-certificates",
			"artifact " + demoLink,
			"dir " + demoConfig,
			"dir " + demoConfig + "/logs",
			"file " + demoConfig + "/config.toml",
			"file " + demoConfig + "/managed.conf",
		}, recorded(t, repo))

		_, err = f.Stat(demoJournal)
		require.NoError(t, err)

		_, err = f.Stat(demoUnitPath)
		require.ErrorIs(t, err, syscall.ENOENT)

		return f, repo
	}

	t.Run("next_install_finishes", func(t *testing.T) {
		f, repo := killed(t)

		e, _, _ := withEngine(t, f)
		healthy(f)

		plan, err := e.Install(t.Context(), demoRequest)
		require.NoError(t, err)

		assert.Equal(t, []string{
			"none package ca-certificates",
			"none artifact " + demoLink,
			"none dir " + demoConfig,
			"none dir " + demoConfig + "/logs",
			"none file " + demoConfig + "/config.toml",
			// It was written and not yet handed to its owner.
			"update file " + demoConfig + "/managed.conf",
			"create unit " + demoUnit,
		}, summary(plan))

		assert.Equal(t, demoHome(), picture(t, f, testHome))
		assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
		assert.Len(t, recorded(t, repo), 7)

		_, err = f.Stat(demoJournal)
		require.ErrorIs(t, err, syscall.ENOENT)
	})

	t.Run("next_install_fails", func(t *testing.T) {
		f, repo := killed(t)

		e, _, _ := withEngine(t, f)
		unhealthy(e, f)

		_, err := e.Install(t.Context(), demoRequest)
		require.Error(t, err)

		// The journal of the first try is what the undo goes by, so it
		// takes away what that try made too.
		assertNotInstalled(t, f, repo)
	})

	t.Run("remove", func(t *testing.T) {
		f, repo := killed(t)

		e, _, _ := withEngine(t, f)

		require.NoError(t, e.Remove(t.Context(), demoKey, true))

		assert.Equal(t, map[string]string{
			testHome:              "dir 0755 1000:1000",
			testHome + "/.config": "dir 0755 1000:1000",
		}, picture(t, f, testHome))
		assert.Equal(t, noInstances(), picture(t, f, testStateDir))

		_, err := repo.FindByKey(demoKey)
		require.ErrorIs(t, err, state.ErrNotFound)
	})
}

// restartDies is a machine on which brrito dies when it restarts a unit, after
// all else it had to write is written.
type restartDies struct {
	*host.Fake
}

func (h *restartDies) RestartUnit(context.Context, string) error {
	panic("killed")
}

// A brrito that dies between a write and the restart leaves an app that runs on
// what was there before, and every resource as it should be. The journal it
// left is what makes the next run restart the app.
func TestInstall_Killed_BeforeRestart(t *testing.T) {
	tests := []struct {
		name   string
		inputs map[string]string
		// wantStarted is in the unit the app runs on once it restarted.
		wantStarted string
	}{
		{
			// The engine restarts the app after the file, and dies there.
			name:        "managed_file",
			inputs:      map[string]string{"peer_port": "51413"},
			wantStarted: "--port=7474",
		},
		{
			// The unit restarts itself after the reload, and dies there.
			name:        "unit",
			inputs:      map[string]string{"port": "8080"},
			wantStarted: "--port=8080",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newEngine(t)
			healthy(f)

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			change := Request{Recipe: "demo", Owner: "ze0s", Set: tt.inputs}

			e.host = &restartDies{Fake: f}
			assert.PanicsWithValue(t, "killed", func() { _, _ = e.Install(t.Context(), change) })

			// Every resource is as it should be, and the app is not.
			e, _, _ = withEngine(t, f)
			healthy(f)

			doctor, err := e.Doctor(t.Context(), demoKey)
			require.NoError(t, err)

			for _, step := range doctor.Steps[:len(doctor.Steps)-1] {
				assert.Equal(t, ActionNone, step.Action, step.ID)
			}

			unit := doctor.Steps[len(doctor.Steps)-1]
			assert.Equal(t, ActionUpdate, unit.Action)
			assert.Equal(t, []resource.Difference{{Field: "process", Have: "started before an apply that did not finish", Want: "restarted"}}, unit.Differences)

			events := listen(e)

			_, err = e.Install(t.Context(), change)
			require.NoError(t, err)

			assert.Contains(t, *events, "restart unit "+demoUnit)
			assert.Equal(t, 2, f.Unit(demoUnit).Starts)
			assert.Contains(t, f.Unit(demoUnit).Started, tt.wantStarted)

			_, err = f.Stat(demoJournal)
			require.ErrorIs(t, err, syscall.ENOENT)

			// With the journal gone there is nothing to restart for.
			plan, err := e.Install(t.Context(), change)
			require.NoError(t, err)
			assert.False(t, plan.Changes())
			assert.Equal(t, 2, f.Unit(demoUnit).Starts)
		})
	}
}

// statFails is a machine on which one path cannot be looked at.
type statFails struct {
	*host.Fake

	path string
}

func (h *statFails) Stat(name string) (host.FileInfo, error) {
	if name == h.path {
		return host.FileInfo{}, errors.Wrap(syscall.EACCES, "could not stat: %s", name)
	}

	return h.Fake.Stat(name)
}

// A journal that cannot be looked at is not taken for no journal, or an app
// that has to restart would not.
func TestPlan_JournalUnknown(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	e.host = &statFails{Fake: f, path: demoJournal}

	_, err = e.Plan(t.Context(), demoRequest)
	require.ErrorIs(t, err, syscall.EACCES)
}

// A change that dies halfway leaves state with every resource it had, and
// not only the ones the change got to. A remove then takes all of them.
func TestInstall_Killed_Change(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	e.host = &dyingHost{Fake: f, path: demoConfig + "/managed.conf"}

	assert.PanicsWithValue(t, "killed", func() {
		_, _ = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"peer_port": "51413"}})
	})

	assert.Equal(t, []string{
		"package ca-certificates",
		"artifact " + demoLink,
		"dir " + demoConfig,
		"dir " + demoConfig + "/logs",
		"file " + demoConfig + "/config.toml",
		"file " + demoConfig + "/managed.conf",
		"unit " + demoUnit,
	}, recorded(t, repo))

	e, _, _ = withEngine(t, f)

	require.NoError(t, e.Remove(t.Context(), demoKey, true))

	_, err = f.Stat(demoUnitPath)
	require.ErrorIs(t, err, syscall.ENOENT)
	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)
	assert.Equal(t, noInstances(), picture(t, f, testStateDir))
}

// removeDies is a machine on which brrito dies just before it removes one path.
type removeDies struct {
	*host.Fake

	path string
}

func (h *removeDies) Remove(name string) error {
	if name == h.path {
		panic("killed")
	}

	return h.Fake.Remove(name)
}

// A brrito that dies at the end of a rollback leaves state as it was before the
// failed apply, so nothing asks for what failed again.
func TestInstall_RolledBack_Killed(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
	require.NoError(t, err)

	unhealthy(e, f)
	e.host = &removeDies{Fake: f, path: demoJournal}

	assert.PanicsWithValue(t, "killed", func() {
		_, _ = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "2.0.0"})
	})

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", instance.Version)

	target, err := f.Readlink(demoLink)
	require.NoError(t, err)
	assert.Equal(t, storeDir("1.0.0"), target)

	// The next run finds the version that works, restarts the app once and
	// closes the journal.
	e, _, _ = withEngine(t, f)
	healthy(f)

	plan, err := e.Repair(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", plan.Instance.Version)
	assert.Equal(t, []string{
		"none package ca-certificates",
		"none artifact " + demoLink,
		"none dir " + demoConfig,
		"none dir " + demoConfig + "/logs",
		"none file " + demoConfig + "/config.toml",
		"none file " + demoConfig + "/managed.conf",
		"update unit " + demoUnit,
	}, summary(plan))

	_, err = f.Stat(demoJournal)
	require.ErrorIs(t, err, syscall.ENOENT)
}

// The commit puts state in the order of the plan, which is the order a remove
// takes in reverse, whatever order state had before.
func TestInstall_RecordsInPlanOrder(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	want := recorded(t, repo)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)

	slices.Reverse(instance.Resources)
	require.NoError(t, repo.Store(instance))

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"peer_port": "51413"}})
	require.NoError(t, err)

	assert.Equal(t, want, recorded(t, repo))
}

// unitStateFails is a machine on which systemd fails to say what a unit
// does, once, after fail is set.
type unitStateFails struct {
	*host.Fake

	fail bool
}

func (h *unitStateFails) UnitState(ctx context.Context, name string) (host.UnitState, error) {
	if h.fail {
		h.fail = false

		return host.UnitState{}, errors.Wrap(syscall.EIO, "could not read state of unit: %s", name)
	}

	return h.Fake.UnitState(ctx, name)
}

// stuckHost is a machine on which one path cannot be removed.
type stuckHost struct {
	*host.Fake

	path string
}

func (h *stuckHost) RemoveAll(name string) error {
	if name == h.path {
		return errors.Wrap(syscall.EBUSY, "could not remove: %s", name)
	}

	return h.Fake.RemoveAll(name)
}

func TestInstall_UndoFails(t *testing.T) {
	e, f, repo := newEngine(t)
	unhealthy(e, f)

	stuck := &stuckHost{Fake: f, path: demoConfig}
	e.host = stuck

	_, err := e.Install(t.Context(), demoRequest)
	require.ErrorContains(t, err, "instance ze0s/demo did not become healthy within 1ms")
	require.ErrorContains(t, err, "could not undo the failed apply of instance: ze0s/demo")
	require.ErrorIs(t, err, syscall.EBUSY)

	// All that could be undone was.
	assert.Equal(t, map[string]string{
		testHome:              "dir 0755 1000:1000",
		testHome + "/.config": "dir 0755 1000:1000",
		demoConfig:            "dir 0700 1000:1000",
	}, picture(t, f, testHome))
	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)

	_, err = f.Stat(demoUnitPath)
	require.ErrorIs(t, err, syscall.ENOENT)

	// State and the journal stay, as the account of what is left. The
	// journal holds config files as they were, so only root reads it.
	assert.Len(t, recorded(t, repo), 7)

	journal, err := f.Stat(demoJournal)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), journal.Mode.Perm())

	// Once the directory can go, a remove clears the rest.
	stuck.path = ""

	require.NoError(t, e.Remove(t.Context(), demoKey, true))

	assert.Equal(t, map[string]string{
		testHome:              "dir 0755 1000:1000",
		testHome + "/.config": "dir 0755 1000:1000",
	}, picture(t, f, testHome))
	assert.Equal(t, noInstances(), picture(t, f, testStateDir))
}

// Doctor waits for no apply. While one runs, its journal is there and the
// instance is halfway through a change, so a look would report problems
// that are not there.
func TestDoctor_Locked(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	unlock, err := repo.Lock()
	require.NoError(t, err)

	_, err = e.Doctor(t.Context(), demoKey)
	require.ErrorIs(t, err, host.ErrLocked)
	require.ErrorContains(t, err, "could not check instance: ze0s/demo")

	require.NoError(t, unlock())

	plan, err := e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes())

	// Doctor lets go of the lock.
	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
}

func TestInstall_Locked(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	unlock, err := repo.Lock()
	require.NoError(t, err)

	_, err = e.Install(t.Context(), demoRequest)
	require.ErrorContains(t, err, "could not start apply")

	err = e.Remove(t.Context(), demoKey, false)
	require.ErrorContains(t, err, "could not start remove")

	_, untouched := errors.AsType[*UntouchedError](err)
	assert.True(t, untouched)

	assert.Equal(t, emptyHome(), picture(t, f, testHome))

	require.NoError(t, unlock())

	// The lock is free again after an apply, failed or not.
	_, err = e.Install(t.Context(), Request{Recipe: "nope", Owner: "ze0s"})
	require.Error(t, err)

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
}

func TestRepair(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), Request{
		Recipe:  "demo",
		Owner:   "ze0s",
		Version: "1.0.0",
		Set:     map[string]string{"peer_port": "51413"},
	})
	require.NoError(t, err)

	before := picture(t, f, testHome, testUnitDir, testStateDir)

	// Someone edited a file brrito manages, deleted the unit and stopped the app.
	require.NoError(t, f.WriteFile(demoConfig+"/managed.conf", []byte("peer_port=1\n"), 0o600))
	require.NoError(t, f.StopUnit(t.Context(), demoUnit))
	require.NoError(t, f.Remove(demoUnitPath))
	require.NoError(t, f.ReloadUnits(t.Context()))

	drifted := picture(t, f, testHome, testUnitDir, testStateDir)

	plan, err := e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)

	assert.Equal(t, []string{
		"none package ca-certificates",
		"none artifact " + demoLink,
		"none dir " + demoConfig,
		"none dir " + demoConfig + "/logs",
		"none file " + demoConfig + "/config.toml",
		"update file " + demoConfig + "/managed.conf",
		"create unit " + demoUnit,
	}, summary(plan))

	// A doctor only looks.
	assert.Equal(t, drifted, picture(t, f, testHome, testUnitDir, testStateDir))

	// A repair goes by state: it keeps the version and the inputs the
	// instance has, and takes neither the newest nor the defaults.
	plan, err = e.Repair(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", plan.Instance.Version)

	assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

	plan, err = e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
}

func TestRepair_NotInstalled(t *testing.T) {
	e, _, _ := newEngine(t)

	_, err := e.Repair(t.Context(), demoKey)
	require.ErrorIs(t, err, state.ErrNotFound)

	_, err = e.Doctor(t.Context(), demoKey)
	require.ErrorIs(t, err, state.ErrNotFound)
}

// racingRepo is state on a machine where another brrito gets in first: it runs
// once, just before this one takes the lock.
type racingRepo struct {
	*state.Repo

	first func()
}

func (r *racingRepo) Lock() (func() error, error) {
	if first := r.first; first != nil {
		r.first = nil
		first()
	}

	return r.Repo.Lock()
}

// A repair that starts while a remove runs finds the instance gone, and does
// not install it again.
func TestRepair_AfterRemove(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"port": "8080"}})
	require.NoError(t, err)

	e.state = &racingRepo{Repo: repo, first: func() {
		other, _, _ := withEngine(t, f)
		require.NoError(t, other.Remove(t.Context(), demoKey, false))
	}}

	_, err = e.Repair(t.Context(), demoKey)
	require.ErrorIs(t, err, state.ErrNotFound)

	_, err = repo.FindByKey(demoKey)
	require.ErrorIs(t, err, state.ErrNotFound)

	_, err = f.Stat(demoUnitPath)
	require.ErrorIs(t, err, syscall.ENOENT)
}

// Every apply records the recipe that rendered the instance, so an instance
// that a brrito before the digest installed gets one at its next repair, and
// a recipe that changed moves it.
func TestInstall_RecordsRecipe(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	first := digestOf(t, e.recipes, "demo")

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, first, instance.RecipeDigest)
	assert.Equal(t, recipe.LockEmbedded, instance.LockOrigin)

	// A brrito before the digest wrote neither field.
	instance.RecipeDigest, instance.LockOrigin = "", ""
	require.NoError(t, repo.Store(instance))

	plan, err := e.Repair(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes())

	instance, err = repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, first, instance.RecipeDigest)
	assert.Equal(t, recipe.LockEmbedded, instance.LockOrigin)

	// A new brrito with another revision of the recipe, which renders the
	// same files. The apply changes nothing on the machine and still
	// records the revision.
	e, _, _ = withEngine(t, f)
	e.recipes = demoCatalog(t, demoRecipe+"\n# A comment.\n")

	second := digestOf(t, e.recipes, "demo")
	require.NotEqual(t, first, second)

	plan, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes())

	instance, err = repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, second, instance.RecipeDigest)

	// An apply that is rolled back leaves the revision that rendered what
	// the machine went back to.
	e, _, _ = withEngine(t, f)
	e.recipes = demoCatalog(t, demoRecipe+"\n# Another comment.\n")
	unhealthy(e, f)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
	require.Error(t, err)

	instance, err = repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version)
	assert.Equal(t, second, instance.RecipeDigest)
}

func TestRemove(t *testing.T) {
	tests := []struct {
		name  string
		purge bool
		want  map[string]string
		// The app stops before what it runs on goes.
		wantEvents []string
	}{
		{
			// What the app and the user wrote stays. The file brrito manages
			// is brrito's, and goes.
			name: "keeps_config_and_data",
			want: map[string]string{
				testHome:                    "dir 0755 1000:1000",
				testHome + "/.config":       "dir 0755 1000:1000",
				demoConfig:                  "dir 0700 1000:1000",
				demoConfig + "/logs":        "dir 0755 1000:1000",
				demoConfig + "/config.toml": "file 0600 1000:1000 host = \"127.0.0.1\"\nport = 7474\n",
				demoConfig + "/demo.db":     "file 0600 1000:1000 data",
			},
			wantEvents: []string{
				"step delete unit " + demoUnit,
				"step_done delete unit " + demoUnit,
				"step delete file " + demoConfig + "/managed.conf",
				"step_done delete file " + demoConfig + "/managed.conf",
				"step keep file " + demoConfig + "/config.toml",
				"step_done keep file " + demoConfig + "/config.toml",
				"step keep dir " + demoConfig + "/logs",
				"step_done keep dir " + demoConfig + "/logs",
				"step keep dir " + demoConfig,
				"step_done keep dir " + demoConfig,
				"step delete artifact " + demoLink,
				"step_done delete artifact " + demoLink,
				"step keep package ca-certificates",
				"step_done keep package ca-certificates",
			},
		},
		{
			name:  "purge",
			purge: true,
			want: map[string]string{
				testHome:              "dir 0755 1000:1000",
				testHome + "/.config": "dir 0755 1000:1000",
			},
			wantEvents: []string{
				"step delete unit " + demoUnit,
				"step_done delete unit " + demoUnit,
				"step delete file " + demoConfig + "/managed.conf",
				"step_done delete file " + demoConfig + "/managed.conf",
				"step delete file " + demoConfig + "/config.toml",
				"step_done delete file " + demoConfig + "/config.toml",
				"step delete dir " + demoConfig + "/logs",
				"step_done delete dir " + demoConfig + "/logs",
				"step delete dir " + demoConfig,
				"step_done delete dir " + demoConfig,
				"step delete artifact " + demoLink,
				"step_done delete artifact " + demoLink,
				"step keep package ca-certificates",
				"step_done keep package ca-certificates",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newEngine(t)
			healthy(f)

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			// The app wrote its database.
			require.NoError(t, f.WriteFile(demoConfig+"/demo.db", []byte("data"), 0o600))
			require.NoError(t, f.Chown(demoConfig+"/demo.db", 1000, 1000))

			events := listen(e)

			require.NoError(t, e.Remove(t.Context(), demoKey, tt.purge))

			assert.Equal(t, tt.want, picture(t, f, testHome))
			assert.Equal(t, map[string]string{testUnitDir: "dir 0755 0:0"}, picture(t, f, testUnitDir))
			assert.Equal(t, noInstances(), picture(t, f, testStateDir))
			assert.Equal(t, host.FakeUnit{Active: host.UnitInactive}, withoutStarts(f.Unit(demoUnit)))

			_, err = repo.FindByKey(demoKey)
			require.ErrorIs(t, err, state.ErrNotFound)

			// The artifact stays in the store, where another instance may use it.
			_, err = f.Stat(storeDir("2.0.0") + "/bin/demo")
			require.NoError(t, err)

			assert.Equal(t, tt.wantEvents, *events)
		})
	}
}

func TestRemove_NotInstalled(t *testing.T) {
	e, _, _ := newEngine(t)

	err := e.Remove(t.Context(), demoKey, false)
	require.ErrorIs(t, err, state.ErrNotFound)

	_, untouched := errors.AsType[*UntouchedError](err)
	assert.True(t, untouched)
}

// A remove canceled before its first step leaves the instance as it was, and
// says so.
func TestRemove_Canceled(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	before := recorded(t, repo)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err = e.Remove(ctx, demoKey, true)
	require.ErrorIs(t, err, context.Canceled)

	_, untouched := errors.AsType[*UntouchedError](err)
	assert.True(t, untouched)

	assert.Equal(t, before, recorded(t, repo))
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
}

// State follows each step of a remove, so one that fails halfway lists what
// is left, and the next remove takes that.
func TestRemove_FailsHalfway(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	stuck := &stuckHost{Fake: f, path: demoConfig}
	e.host = stuck

	err = e.Remove(t.Context(), demoKey, true)
	require.ErrorIs(t, err, syscall.EBUSY)

	_, untouched := errors.AsType[*UntouchedError](err)
	assert.False(t, untouched, "the unit went before the remove failed")

	assert.Equal(t, []string{"package ca-certificates", "artifact " + demoLink, "dir " + demoConfig}, recorded(t, repo))

	stuck.path = ""

	require.NoError(t, e.Remove(t.Context(), demoKey, true))
	assert.Equal(t, noInstances(), picture(t, f, testStateDir))
}

func TestRemove_Reinstall(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"host": "0.0.0.0"}})
	require.NoError(t, err)

	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	plan, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	// The config that stayed is the user's, and a new install leaves it.
	step := plan.Steps[4]
	assert.Equal(t, "file", step.Kind)
	assert.Equal(t, ActionNone, step.Action)

	data, err := f.ReadFile(demoConfig + "/config.toml")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(data), "host = \"0.0.0.0\"\n"))

	// What was there already is the instance's all the same, and goes
	// with it on a purge.
	assert.Len(t, recorded(t, repo), 7)

	require.NoError(t, e.Remove(t.Context(), demoKey, true))

	assert.Equal(t, map[string]string{
		testHome:              "dir 0755 1000:1000",
		testHome + "/.config": "dir 0755 1000:1000",
	}, picture(t, f, testHome))
}
