package engine

import (
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/secret"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const hookScript = "#!/bin/bash\nset -euo pipefail\ncurl --fail \"http://127.0.0.1:$PORT/login\"\n"

// unhookedRecipe is the keeper recipe with a port and a health check.
const unhookedRecipe = keeperRecipe + `
[inputs.port]
type    = "port"
default = 8080

[health]
http = "/ping"
port = "{{inputs.port}}"
`

// hookedRecipe adds a hook that sets the web UI's password through the app's
// API.
const hookedRecipe = unhookedRecipe + `
[hooks.post_install]
script = "hooks/set-login.sh"

[hooks.post_install.env]
PORT     = "{{inputs.port}}"
USERNAME = "{{owner}}"
PASSWORD = "{{secrets.password}}"
`

func hookedCatalog(t *testing.T, recipeTOML string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"keeper/recipe.toml":             {Data: []byte(recipeTOML)},
		"keeper/versions.lock":           {Data: []byte(demoLock)},
		"keeper/templates/keeper.conf":   {Data: []byte(keeperConf)},
		"keeper/templates/htpasswd.toml": {Data: []byte(keeperHtpasswd)},
		"keeper/hooks/set-login.sh":      {Data: []byte(hookScript)},
	})
	require.NoError(t, err)

	return c
}

// newHookedEngine returns an engine whose keeper app answers for as long as
// its unit runs.
func newHookedEngine(t *testing.T, recipeTOML string) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	e.recipes = hookedCatalog(t, recipeTOML)

	f.OnHTTP(func(string) (int, error) {
		if f.Unit(keeperUnit).Active != host.UnitActive {
			return 0, syscall.ECONNREFUSED
		}

		return 200, nil
	})

	return e, f, repo
}

// hookRuns returns the commands that ran a hook.
func hookRuns(f *host.Fake) []host.Command {
	var runs []host.Command

	for _, cmd := range f.Commands() {
		if cmd.Name == "/bin/bash" {
			runs = append(runs, cmd)
		}
	}

	return runs
}

func TestInstall_Hook(t *testing.T) {
	e, f, repo := newHookedEngine(t, hookedRecipe)

	events := listen(e)

	plan, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	assert.Equal(t, "run hook post_install", summary(plan)[len(plan.Steps)-1])

	// The hook runs once the app answers, and nothing restarts it after.
	n := len(*events)
	require.GreaterOrEqual(t, n, 3)
	assert.Equal(t, []string{
		"healthy http://127.0.0.1:8080/ping",
		"step run hook post_install",
		"step_done run hook post_install",
	}, (*events)[n-3:])

	password := readSecrets(t, f)["password"].Value

	// It runs as the owner, with what its recipe declares and no more.
	assert.Equal(t, []host.Command{{
		Name: "/bin/bash",
		Args: []string{"-c", hookScript, "post_install"},
		Env:  []string{"HOME=" + testHome, "LC_ALL=C.UTF-8", "PATH=/usr/local/bin:/usr/bin:/bin", "PASSWORD=" + password, "PORT=8080", "USERNAME=ze0s"},
		Dir:  testHome,
		User: "ze0s",
	}}, hookRuns(f))

	// State records that it ran, last, so a remove forgets it first. It
	// holds no secret.
	assert.Equal(t, "hook post_install", recordedOf(t, repo, keeperKey)[len(plan.Steps)-1])
	assert.NotContains(t, readFile(t, f, testStateDir+"/instances/ze0s/keeper/state.json"), password)

	// It runs once per instance.
	plan, err = e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "%v", summary(plan))
	assert.Len(t, hookRuns(f), 1)

	plan, err = e.Repair(t.Context(), keeperKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "%v", summary(plan))
	assert.Len(t, hookRuns(f), 1)

	plan, err = e.Doctor(t.Context(), keeperKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "%v", summary(plan))
}

// A dry run shows the hook, and runs nothing.
func TestPlan_Hook(t *testing.T) {
	e, f, _ := newHookedEngine(t, hookedRecipe)

	plan, err := e.Plan(t.Context(), keeperRequest)
	require.NoError(t, err)

	assert.Contains(t, summary(plan), "run hook post_install")
	assert.Empty(t, hookRuns(f))
}

// A hook that fails fails the install, which puts back all it did. The next
// install runs the hook again.
func TestInstall_Hook_Fails(t *testing.T) {
	e, f, repo := newHookedEngine(t, hookedRecipe)

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name == "/bin/bash" {
			return host.Result{Stderr: "curl: (22) The requested URL returned error: 400\n", ExitCode: 22}, nil
		}

		return host.Result{}, nil
	})

	_, err := e.Install(t.Context(), keeperRequest)
	require.EqualError(t, err, "could not apply instance: ze0s/keeper: hook post_install exited 22: curl: (22) The requested URL returned error: 400")

	_, err = repo.FindByKey(keeperKey)
	require.ErrorIs(t, err, state.ErrNotFound)
	_, err = f.Stat("/etc/systemd/system/" + keeperUnit)
	require.ErrorIs(t, err, fs.ErrNotExist)

	f.OnRun(nil)

	_, err = e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.Len(t, hookRuns(f), 2)
}

// A hook that fails on an instance that was there before leaves the rest of
// the apply in place, since the app may have moved its data on to the new
// version. The hook runs again at the next install.
func TestInstall_Hook_FailsOnUpgrade(t *testing.T) {
	e, f, repo := newHookedEngine(t, unhookedRecipe)

	_, err := e.Install(t.Context(), Request{Recipe: "keeper", Owner: "ze0s", Version: "1.0.0"})
	require.NoError(t, err)

	e.recipes = hookedCatalog(t, hookedRecipe)

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name == "/bin/bash" {
			return host.Result{Stderr: "curl: (7) Failed to connect\n", ExitCode: 7}, nil
		}

		return host.Result{}, nil
	})

	events := listen(e)
	upgrade := Request{Recipe: "keeper", Owner: "ze0s", Version: "2.0.0"}

	_, err = e.Install(t.Context(), upgrade)
	require.EqualError(t, err, "applied instance ze0s/keeper, whose hook runs again at the next install or repair: hook post_install exited 7: curl: (7) Failed to connect")

	var hookErr *HookError
	require.ErrorAs(t, err, &hookErr)
	assert.Equal(t, keeperKey, hookErr.Instance)

	for _, line := range *events {
		assert.NotContains(t, line, "rollback", "%v", *events)
	}

	instance, err := repo.FindByKey(keeperKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version)
	assert.NotContains(t, recordedOf(t, repo, keeperKey), "hook post_install")
	assert.Equal(t, host.UnitActive, f.Unit(keeperUnit).Active)

	_, err = f.Stat(e.journalPath(keeperKey))
	require.ErrorIs(t, err, fs.ErrNotExist)

	plan, err := e.Doctor(t.Context(), keeperKey)
	require.NoError(t, err)
	assert.Contains(t, summary(plan), "run hook post_install")

	f.OnRun(nil)

	_, err = e.Install(t.Context(), upgrade)
	require.NoError(t, err)
	assert.Len(t, hookRuns(f), 2)
	assert.Contains(t, recordedOf(t, repo, keeperKey), "hook post_install")
}

// A first install that a kill cut short leaves the instance in state, and a
// journal that says it is new. A hook that fails at the next install takes
// the instance away, as it would have at the first.
func TestInstall_Hook_FailsAfterKill(t *testing.T) {
	e, f, repo := newHookedEngine(t, hookedRecipe)

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name == "/bin/bash" {
			panic("killed")
		}

		return host.Result{}, nil
	})

	assert.PanicsWithValue(t, "killed", func() {
		_, _ = e.Install(t.Context(), keeperRequest)
	})

	_, err := repo.FindByKey(keeperKey)
	require.NoError(t, err)

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name == "/bin/bash" {
			return host.Result{Stderr: "refused\n", ExitCode: 1}, nil
		}

		return host.Result{}, nil
	})

	_, err = e.Install(t.Context(), keeperRequest)
	require.EqualError(t, err, "could not apply instance: ze0s/keeper: hook post_install exited 1: refused")

	_, err = repo.FindByKey(keeperKey)
	require.ErrorIs(t, err, state.ErrNotFound)
}

// An instance whose recipe gains a hook runs it at its next apply, without a
// restart of the app.
func TestInstall_Hook_RecipeGainsOne(t *testing.T) {
	e, f, _ := newHookedEngine(t, unhookedRecipe)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.Empty(t, hookRuns(f))

	e.recipes = hookedCatalog(t, hookedRecipe)

	plan, err := e.Doctor(t.Context(), keeperKey)
	require.NoError(t, err)
	assert.Contains(t, summary(plan), "run hook post_install")

	events := listen(e)

	_, err = e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.Len(t, hookRuns(f), 1)

	for _, line := range *events {
		assert.NotContains(t, line, "restart", "%v", *events)
	}
}

// A recipe that drops its hook drops it from state, and leaves the app.
func TestInstall_Hook_RecipeDropsIt(t *testing.T) {
	e, f, repo := newHookedEngine(t, hookedRecipe)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	e.recipes = hookedCatalog(t, unhookedRecipe)
	events := listen(e)

	plan, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.Contains(t, summary(plan), "delete hook post_install")
	assert.NotContains(t, recordedOf(t, repo, keeperKey), "hook post_install")
	assert.Equal(t, host.UnitActive, f.Unit(keeperUnit).Active)
	assert.Len(t, hookRuns(f), 1)

	for _, line := range *events {
		assert.NotContains(t, line, "restart", "%v", *events)
	}
}

// State records a hook once it ran, so a kill while it runs leaves it to run
// again.
func TestInstall_Hook_RecordedAfter(t *testing.T) {
	e, f, repo := newHookedEngine(t, hookedRecipe)

	var recordedWhileRunning []string

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name == "/bin/bash" {
			recordedWhileRunning = recordedOf(t, repo, keeperKey)
		}

		return host.Result{}, nil
	})

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	require.NotEmpty(t, recordedWhileRunning)
	assert.NotContains(t, recordedWhileRunning, "hook post_install")
	assert.Contains(t, recordedOf(t, repo, keeperKey), "hook post_install")
}

// The error of a failed hook holds the end of what it wrote to stderr, and
// none of the instance's secrets, which a script that traces itself writes.
func TestInstall_Hook_FailsWithSecrets(t *testing.T) {
	e, f, _ := newHookedEngine(t, hookedRecipe)

	var password string

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name != "/bin/bash" {
			return host.Result{}, nil
		}

		for _, kv := range cmd.Env {
			if value, ok := strings.CutPrefix(kv, "PASSWORD="); ok {
				password = value
			}
		}

		stderr := strings.Repeat("x", 4096) + "\n+ curl --user ze0s:" + password + " http://127.0.0.1:8080/login\nfailed\n"

		return host.Result{Stderr: stderr, ExitCode: 3}, nil
	})

	_, err := e.Install(t.Context(), keeperRequest)
	require.Error(t, err)

	msg := err.Error()
	assert.Contains(t, msg, "hook post_install exited 3: ...xxx")
	assert.Contains(t, msg, "+ curl --user ze0s:[secret] http://127.0.0.1:8080/login\nfailed")
	assert.Less(t, len(msg), 2200)

	require.NotEmpty(t, password)
	assert.NotContains(t, msg, password)
}

// The form of a secret that templates get, here a hash, stays out of the
// error too.
func TestInstall_Hook_FailsWithHashedSecret(t *testing.T) {
	hashedRecipe := strings.Replace(hookedRecipe,
		"description = \"Password of the web UI\"\n",
		"description = \"Password of the web UI\"\nform        = \"qbittorrent-pbkdf2\"\n", 1)
	e, f, _ := newHookedEngine(t, hashedRecipe)

	var password secret.Secret

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name != "/bin/bash" {
			return host.Result{}, nil
		}

		password = readSecrets(t, f)["password"]

		return host.Result{Stderr: "+ printf %s " + password.Rendered() + "\n", ExitCode: 1}, nil
	})

	_, err := e.Install(t.Context(), keeperRequest)
	require.EqualError(t, err, "could not apply instance: ze0s/keeper: hook post_install exited 1: + printf %s [secret]")
	assert.NotEqual(t, password.Value, password.Rendered())
}

func TestRemove_Hook(t *testing.T) {
	e, f, repo := newHookedEngine(t, hookedRecipe)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	require.NoError(t, e.Remove(t.Context(), keeperKey, true))

	_, err = repo.FindByKey(keeperKey)
	require.ErrorIs(t, err, state.ErrNotFound)
	assert.Len(t, hookRuns(f), 1)
}
