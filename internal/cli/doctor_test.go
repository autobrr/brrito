package cli

import (
	"testing"

	"github.com/autobrr/bale/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// drift changes a file bale manages, deletes the unit and stops the app.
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
  unit bale-demo.service is missing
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
		"version": "2.0.0",
		"inputs": {"port": "7474"},
		"health": "http://127.0.0.1:7474/healthz",
		"changes": true,
		"steps": [
			{"action": "none", "kind": "artifact", "id": "/var/lib/bale/instances/ze0s/demo/current"},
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
			{"action": "create", "kind": "unit", "id": "bale-demo.service"}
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

	// All bale installed is in place, and the app hangs.
	f.OnHTTP(func(string) (int, error) { return 503, nil })

	out, err := run(t, a, "doctor")
	require.EqualError(t, err, "found problems with 1 of 1 instances")
	assert.Equal(t, "ze0s/demo: needs repair\n  unhealthy, answered 503\n", out)
}

func TestRepair(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	assert.Equal(t, `wait for http://127.0.0.1:7474/healthz
ze0s/demo needs no repair
`, mustRun(t, a, "repair", "demo"))

	drift(t, f)

	assert.Equal(t, `update file /home/ze0s/.config/demo/managed.conf
create unit bale-demo.service
wait for http://127.0.0.1:7474/healthz
ze0s/demo is repaired
`, mustRun(t, a, "repair", "demo"))

	assert.Equal(t, host.UnitActive, f.Unit(testUnit).Active)
	assert.Equal(t, "ze0s/demo: ok\n", mustRun(t, a, "doctor"))

	drift(t, f)

	assert.Equal(t, []string{
		`{"type":"step","owner":"ze0s","name":"demo","action":"update","kind":"file","id":"/home/ze0s/.config/demo/managed.conf"}`,
		`{"type":"step_done","owner":"ze0s","name":"demo","action":"update","kind":"file","id":"/home/ze0s/.config/demo/managed.conf"}`,
		`{"type":"step","owner":"ze0s","name":"demo","action":"create","kind":"unit","id":"bale-demo.service"}`,
		`{"type":"step_done","owner":"ze0s","name":"demo","action":"create","kind":"unit","id":"bale-demo.service"}`,
		`{"type":"health_wait","owner":"ze0s","name":"demo","url":"http://127.0.0.1:7474/healthz"}`,
		`{"type":"healthy","owner":"ze0s","name":"demo","url":"http://127.0.0.1:7474/healthz"}`,
	}, lines(mustRun(t, a, "repair", "demo", "--output=json")))
}
