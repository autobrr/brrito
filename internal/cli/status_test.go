package cli

import (
	"bytes"
	"testing"

	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStatus(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	assert.Equal(t, `Instance: ze0s/demo
Recipe:   demo
Source:   prebuilt
Version:  2.0.0
Unit:     brrito-demo.service, active, enabled
Health:   healthy at http://127.0.0.1:7474/healthz
Inputs:
  port = 7474
`, mustRun(t, a, "status", "demo"))

	assert.JSONEq(t, `{
		"owner": "ze0s",
		"name": "demo",
		"recipe": "demo",
		"source": "prebuilt",
		"version": "2.0.0",
		"inputs": {"port": "7474"},
		"unit": "brrito-demo.service",
		"enabled": true,
		"active": "active",
		"health": {"url": "http://127.0.0.1:7474/healthz", "ok": true}
	}`, mustRun(t, a, "status", "demo", "--output=json"))

	// A status of an app that is down is still a status, and no failure.
	require.NoError(t, f.StopUnit(t.Context(), testUnit))

	assert.Equal(t, `Instance: ze0s/demo
Recipe:   demo
Source:   prebuilt
Version:  2.0.0
Unit:     brrito-demo.service, inactive, enabled
Health:   unhealthy, could not reach: http://127.0.0.1:7474/healthz: connection refused
Inputs:
  port = 7474
`, mustRun(t, a, "status", "demo"))

	assert.JSONEq(t, `{
		"owner": "ze0s",
		"name": "demo",
		"recipe": "demo",
		"source": "prebuilt",
		"version": "2.0.0",
		"inputs": {"port": "7474"},
		"unit": "brrito-demo.service",
		"enabled": true,
		"active": "inactive",
		"health": {
			"url": "http://127.0.0.1:7474/healthz",
			"ok": false,
			"detail": "could not reach: http://127.0.0.1:7474/healthz: connection refused"
		}
	}`, mustRun(t, a, "status", "demo", "-o", "json"))

	_, err := run(t, a, "status", "demo", "--output=yaml")
	require.EqualError(t, err, "unsupported output 'yaml': must be text or json")
}

// The status of an app that brrito stopped from starting at boot, with more
// than one input.
func TestPrinter_Status(t *testing.T) {
	var out bytes.Buffer

	p, err := newPrinter(&out, outputText)
	require.NoError(t, err)

	require.NoError(t, p.status(&engine.Status{
		Instance: state.Instance{
			Key:     state.Key{Owner: "ze0s", Name: "demo"},
			Recipe:  "demo",
			Source:  "image",
			Version: "2.0.0",
			// No rotation of this order is sorted, so the test fails when the
			// inputs are printed in the order the map gives them.
			Inputs:   map[string]string{"port": "7474", "host": "127.0.0.1", "user": "ze0s", "peer_port": "51413"},
			Variants: map[string]string{"libtorrent": "1.2", "crypto": "openssl"},
		},
		Unit:   "brrito-demo.service",
		Active: host.UnitInactive,
	}))

	assert.Equal(t, `Instance: ze0s/demo
Recipe:   demo
Source:   image
Version:  2.0.0
Unit:     brrito-demo.service, inactive, disabled
Variants:
  crypto = openssl
  libtorrent = 1.2
Inputs:
  host = 127.0.0.1
  peer_port = 51413
  port = 7474
  user = ze0s
`, out.String())
}

// Two instances of one version on other variants run other builds, and the
// text says which.
func TestPrinter_Build(t *testing.T) {
	qbittorrent := state.Instance{
		Owner:    "ze0s",
		Name:     "qbittorrent",
		Recipe:   "qbittorrent",
		Version:  "5.3.0",
		Variants: map[string]string{"libtorrent": "1.2"},
	}
	autobrr := state.Instance{
		Owner:   "ze0s",
		Name:    "autobrr",
		Recipe:  "autobrr",
		Version: "1.60.0",
	}

	var out bytes.Buffer

	p, err := newPrinter(&out, outputText)
	require.NoError(t, err)

	require.NoError(t, p.list([]engine.Status{
		{Instance: qbittorrent, Active: host.UnitActive},
		{Instance: autobrr, Active: host.UnitActive},
	}))
	assert.Equal(t, `NAME         OWNER  RECIPE       VERSION               STATE
qbittorrent  ze0s   qbittorrent  5.3.0 libtorrent=1.2  active
autobrr      ze0s   autobrr      1.60.0                active
`, out.String())

	out.Reset()

	require.NoError(t, p.plan(&engine.Plan{Instance: qbittorrent}))
	assert.Equal(t, "ze0s/qbittorrent 5.3.0 libtorrent=1.2 is up to date\n", out.String())

	out.Reset()

	require.NoError(t, p.plan(&engine.Plan{
		Instance: qbittorrent,
		Steps: []engine.Step{{
			Action: engine.ActionUpdate,
			Kind:   "artifact",
			ID:     "/var/lib/brrito/instances/ze0s/qbittorrent/current",
			Differences: []resource.Difference{
				{Field: "variants.libtorrent", Have: "2.1", Want: "1.2"},
				{Field: "artifact", Have: "5.3.0-9a2621b84b25", Want: "5.3.0-1cc428e6e557"},
			},
		}},
	}))
	assert.Equal(t, `update artifact /var/lib/brrito/instances/ze0s/qbittorrent/current
  variants.libtorrent: 2.1 -> 1.2
  artifact: 5.3.0-9a2621b84b25 -> 5.3.0-1cc428e6e557
`, out.String())
}

// JSON leaves variants out for an app that has none, and lists them for one
// that has, in a plan as in a status.
func TestPrinter_JSONVariants(t *testing.T) {
	tests := []struct {
		name  string
		write func(p *printer, instance state.Instance) error
	}{
		{
			name: "plan",
			write: func(p *printer, instance state.Instance) error {
				return p.plan(&engine.Plan{Instance: instance})
			},
		},
		{
			name: "status",
			write: func(p *printer, instance state.Instance) error {
				return p.status(&engine.Status{Instance: instance})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instance := state.Instance{
				Owner:   "ze0s",
				Name:    "demo",
				Recipe:  "demo",
				Version: "2.0.0",
				Inputs:  map[string]string{"port": "7474"},
			}

			var out bytes.Buffer

			p, err := newPrinter(&out, outputJSON)
			require.NoError(t, err)
			require.NoError(t, tt.write(p, instance))
			assert.NotContains(t, out.String(), "variants")

			out.Reset()

			instance.Variants = map[string]string{"libtorrent": "1.2"}
			require.NoError(t, tt.write(p, instance))
			assert.Contains(t, out.String(), `"variants":{"libtorrent":"1.2"}`)
		})
	}
}

func TestList(t *testing.T) {
	a, f := newTestApp(t)

	assert.Equal(t, "NAME  OWNER  RECIPE  VERSION  STATE\n", mustRun(t, a, "list"))
	assert.Equal(t, "[]\n", mustRun(t, a, "list", "--output=json"))

	mustRun(t, a, "install", "demo", "--owner=ze0s")
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second")

	require.NoError(t, f.StopUnit(t.Context(), "brrito-second.service"))

	assert.Equal(t, `NAME    OWNER  RECIPE  VERSION  STATE
demo    ze0s   demo    2.0.0    active
second  ze0s   demo    2.0.0    inactive
`, mustRun(t, a, "list"))

	// The second instance got the next port up without being told.
	assert.JSONEq(t, `[
		{
			"owner": "ze0s",
			"name": "demo",
			"recipe": "demo",
			"source": "prebuilt",
			"version": "2.0.0",
			"inputs": {"port": "7474"},
			"unit": "brrito-demo.service",
			"enabled": true,
			"active": "active"
		},
		{
			"owner": "ze0s",
			"name": "second",
			"recipe": "demo",
			"source": "prebuilt",
			"version": "2.0.0",
			"inputs": {"port": "7475"},
			"unit": "brrito-second.service",
			"enabled": true,
			"active": "inactive"
		}
	]`, mustRun(t, a, "list", "-o", "json"))

	_, err := run(t, a, "list", "demo")
	require.Error(t, err)
}

func TestLogs(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		return host.Result{Stdout: "asked: " + cmd.String() + "\n"}, nil
	})

	assert.Equal(t, "asked: journalctl --unit=brrito-demo.service --lines=100 --no-pager\n", mustRun(t, a, "logs", "demo"))
	assert.Equal(t, "asked: journalctl --unit=brrito-demo.service --lines=5 --no-pager\n", mustRun(t, a, "logs", "demo", "-n", "5"))

	_, err := run(t, a, "logs", "demo", "--lines=0")
	require.EqualError(t, err, "invalid --lines 0: must be at least 1")
}
