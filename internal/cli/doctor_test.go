package cli

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// drift changes a file brrito manages, deletes the unit and stops the app.
func drift(t *testing.T, f *host.Fake) {
	t.Helper()

	require.NoError(t, f.WriteFile(testConfig+"/managed.conf", []byte("port=1\n"), 0o644))
	require.NoError(t, f.Chown(testConfig+"/managed.conf", 1000, 1000))
	require.NoError(t, f.StopUnit(t.Context(), testUnit))
	require.NoError(t, f.Remove(testUnitDir+"/"+testUnit))
	require.NoError(t, f.ReloadUnits(t.Context()))
}

func TestDoctor(t *testing.T) {
	a, f := newTestApp(t)

	// A machine with nothing installed has nothing wrong with it.
	assert.Empty(t, mustRun(t, a, "doctor"))
	assert.Equal(t, "[]\n", mustRun(t, a, "doctor", "--output=json"))

	mustRun(t, a, "install", "demo", "--owner=ze0s")
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second")

	assert.Equal(t, "ze0s/demo: ok\nze0s/second: ok\n", mustRun(t, a, "doctor"))
	assert.Equal(t, "ze0s/second: ok\n", mustRun(t, a, "doctor", "second"))

	drift(t, f)

	out, err := run(t, a, "doctor")
	require.EqualError(t, err, "found problems with 1 of 2 instances")
	assert.Equal(t, `ze0s/demo: needs repair
  file /home/ze0s/.config/demo/managed.conf is changed
    sha256: 1d59d7dc5bca04823bcaff04ea3b53f55be3c135343f903782d5d1eebdd64d0b, and should be 6db9b92caeb7616185d384fede9115cb18fae5140fbbdd46ae6d658d84f861c3
  unit brrito-demo.service is missing
  unhealthy, could not reach: http://127.0.0.1:7474/healthz: connection refused
ze0s/second: ok
`, out)

	// Doctor looked and left it all as it was.
	out, err = run(t, a, "doctor", "demo", "--output=json")
	require.EqualError(t, err, "found problems with 1 of 1 instances")
	assert.JSONEq(t, `[{
		"owner": "ze0s",
		"name": "demo",
		"recipe": "demo",
		"source": "prebuilt",
		"version": "2.0.0",
		"inputs": {"port": "7474"},
		"health": "http://127.0.0.1:7474/healthz",
		"changes": true,
		"steps": [
			{"action": "none", "kind": "package", "id": "ca-certificates"},
			{"action": "none", "kind": "artifact", "id": "/var/lib/brrito/instances/ze0s/demo/current"},
			{"action": "none", "kind": "dir", "id": "/home/ze0s/.config/demo"},
			{"action": "none", "kind": "file", "id": "/home/ze0s/.config/demo/config.toml"},
			{
				"action": "update",
				"kind": "file",
				"id": "/home/ze0s/.config/demo/managed.conf",
				"differences": [{
					"field": "sha256",
					"have": "1d59d7dc5bca04823bcaff04ea3b53f55be3c135343f903782d5d1eebdd64d0b",
					"want": "6db9b92caeb7616185d384fede9115cb18fae5140fbbdd46ae6d658d84f861c3"
				}]
			},
			{"action": "create", "kind": "unit", "id": "brrito-demo.service"}
		],
		"health_check": {
			"url": "http://127.0.0.1:7474/healthz",
			"ok": false,
			"detail": "could not reach: http://127.0.0.1:7474/healthz: connection refused"
		},
		"ok": false
	}]`, out)
}

func TestDoctor_Unhealthy(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	// All brrito installed is in place, and the app hangs.
	f.OnHTTP(func(string) (int, error) { return 503, nil })

	out, err := run(t, a, "doctor")
	require.EqualError(t, err, "found problems with 1 of 1 instances")
	assert.Equal(t, "ze0s/demo: needs repair\n  unhealthy, answered 503\n", out)
}

// The app answers and a file brrito manages was changed. The plan alone finds
// that.
func TestDoctor_Changed(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	require.NoError(t, f.WriteFile(testConfig+"/managed.conf", []byte("port=1\n"), 0o644))
	require.NoError(t, f.Chown(testConfig+"/managed.conf", 1000, 1000))

	out, err := run(t, a, "doctor")
	require.EqualError(t, err, "found problems with 1 of 1 instances")
	assert.Equal(t, `ze0s/demo: needs repair
  file /home/ze0s/.config/demo/managed.conf is changed
    sha256: 1d59d7dc5bca04823bcaff04ea3b53f55be3c135343f903782d5d1eebdd64d0b, and should be 6db9b92caeb7616185d384fede9115cb18fae5140fbbdd46ae6d658d84f861c3
`, out)
}

// A file an older recipe seeded and this one no longer has stays with the
// user, and doctor says so until a repair lets brrito forget it.
func TestDoctor_NoLongerNeeded(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	repo := state.NewRepo(f, stateDir)

	instance, err := repo.FindByKey(state.Key{Owner: "ze0s", Name: "demo"})
	require.NoError(t, err)

	instance.Resources = append(instance.Resources, state.Resource{
		Kind:  "file",
		ID:    testConfig + "/old.toml",
		Attrs: jsontext.Value(`{"mode":"seed","perm":"0600","owner":{"uid":1000,"gid":1000},"sha256":"abc"}`),
	})
	require.NoError(t, repo.Store(instance))

	out, err := run(t, a, "doctor")
	require.EqualError(t, err, "found problems with 1 of 1 instances")
	assert.Equal(t, "ze0s/demo: needs repair\n  file /home/ze0s/.config/demo/old.toml is no longer needed\n", out)

	mustRun(t, a, "repair", "demo")
	assert.Equal(t, "ze0s/demo: ok\n", mustRun(t, a, "doctor"))
}

// An instance doctor cannot check, here one whose recipe this brrito no longer
// has, is a problem of its own, and the others are still checked.
func TestDoctor_CannotCheck(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")
	require.NoError(t, state.NewRepo(f, stateDir).Store(&state.Instance{
		Owner:   "ze0s",
		Name:    "gone",
		Recipe:  "gone",
		Version: "1.0.0",
	}))

	out, err := run(t, a, "doctor")
	require.EqualError(t, err, "found problems with 1 of 2 instances")
	assert.Equal(t, `ze0s/demo: ok
ze0s/gone: could not check, could not find recipe: gone: recipe not found
`, out)

	out, err = run(t, a, "doctor", "--output=json")
	require.EqualError(t, err, "found problems with 1 of 2 instances")

	var reports []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &reports))
	require.Len(t, reports, 2)
	assert.Equal(t, true, reports[0]["ok"])
	assert.Equal(t, map[string]any{
		"owner":   "ze0s",
		"name":    "gone",
		"changes": false,
		"steps":   []any{},
		"ok":      false,
		"error":   "could not find recipe: gone: recipe not found",
	}, reports[1])
}

// While an apply runs, doctor checks nothing and says why. Its journal would
// read as one a kill left behind.
func TestDoctor_DuringApply(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second")

	unlock, err := state.NewRepo(f, stateDir).Lock()
	require.NoError(t, err)
	require.NoError(t, f.WriteFile(stateDir+"/instances/ze0s/demo/journal.json", []byte("{}"), 0o600))

	out, err := run(t, a, "doctor")
	require.ErrorIs(t, err, host.ErrLocked)
	require.ErrorContains(t, err, "could not check instance: ze0s/demo")
	assert.Empty(t, out)

	require.NoError(t, unlock())
}

func TestRepair(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	assert.Equal(t, `wait up to 1m for http://127.0.0.1:7474/healthz
ze0s/demo needs no repair
`, mustRun(t, a, "repair", "demo"))

	drift(t, f)

	assert.Equal(t, `update file /home/ze0s/.config/demo/managed.conf
create unit brrito-demo.service
wait up to 1m for http://127.0.0.1:7474/healthz
ze0s/demo is repaired
`, mustRun(t, a, "repair", "demo"))

	assert.Equal(t, host.UnitActive, f.Unit(testUnit).Active)
	assert.Equal(t, "ze0s/demo: ok\n", mustRun(t, a, "doctor"))

	// What doctor prints names the instance in a form repair takes.
	assert.Equal(t, `wait up to 1m for http://127.0.0.1:7474/healthz
ze0s/demo needs no repair
`, mustRun(t, a, "repair", "ze0s/demo"))

	drift(t, f)

	assert.Equal(t, []string{
		`{"type":"step","owner":"ze0s","name":"demo","action":"update","kind":"file","id":"/home/ze0s/.config/demo/managed.conf"}`,
		`{"type":"step_done","owner":"ze0s","name":"demo","action":"update","kind":"file","id":"/home/ze0s/.config/demo/managed.conf"}`,
		`{"type":"step","owner":"ze0s","name":"demo","action":"create","kind":"unit","id":"brrito-demo.service"}`,
		`{"type":"step_done","owner":"ze0s","name":"demo","action":"create","kind":"unit","id":"brrito-demo.service"}`,
		`{"type":"health_wait","owner":"ze0s","name":"demo","url":"http://127.0.0.1:7474/healthz"}`,
		`{"type":"healthy","owner":"ze0s","name":"demo","url":"http://127.0.0.1:7474/healthz"}`,
	}, lines(mustRun(t, a, "repair", "demo", "--output=json")))
}

// A hook shows in a dry run and an install as what it does, and doctor names
// one that has not run, such as one a newer recipe added.
func TestDoctor_HookToRun(t *testing.T) {
	a, f := newTestApp(t)

	assert.Contains(t, mustRun(t, a, "install", "hooked", "--owner=ze0s", "--name=demo", "--dry-run"), "\nrun hook post_install\n")
	assert.Contains(t, mustRun(t, a, "install", "hooked", "--owner=ze0s", "--name=demo"), "\nrun hook post_install\n")
	assert.Equal(t, "ze0s/demo: ok\n", mustRun(t, a, "doctor"))

	repo := state.NewRepo(f, stateDir)

	instance, err := repo.FindByKey(state.Key{Owner: "ze0s", Name: "demo"})
	require.NoError(t, err)

	instance.Resources = slices.DeleteFunc(instance.Resources, func(r state.Resource) bool { return r.Kind == "hook" })
	require.NoError(t, repo.Store(instance))

	out, err := run(t, a, "doctor")
	require.EqualError(t, err, "found problems with 1 of 1 instances")
	assert.Equal(t, "ze0s/demo: needs repair\n  hook post_install is still to run\n", out)

	mustRun(t, a, "repair", "demo")
	assert.Equal(t, "ze0s/demo: ok\n", mustRun(t, a, "doctor"))
}
