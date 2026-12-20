package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const wantSteps = `create artifact /var/lib/brrito/instances/ze0s/demo/current
create dir /home/ze0s/.config/demo
create file /home/ze0s/.config/demo/config.toml
create file /home/ze0s/.config/demo/managed.conf
create unit brrito-demo.service
`

func TestInstall(t *testing.T) {
	a, f := newTestApp(t)

	// A dry run says what an install would do, and does none of it.
	assert.Equal(t, wantSteps, mustRun(t, a, "install", "demo", "--owner=ze0s", "--dry-run"))

	_, err := f.Stat(stateDir)
	require.Error(t, err)

	assert.Equal(t, wantSteps+`wait up to 1m for http://127.0.0.1:7474/healthz
ze0s/demo 2.0.0 is installed
`, mustRun(t, a, "install", "demo", "--owner=ze0s"))

	// The release came through the store, and the unit runs the program
	// through the link.
	_, err = f.Stat(testLink + "/bin/demo")
	require.NoError(t, err)
	assert.Equal(t, host.UnitActive, f.Unit(testUnit).Active)

	assert.Equal(t, `wait up to 1m for http://127.0.0.1:7474/healthz
ze0s/demo 2.0.0 is up to date
`, mustRun(t, a, "install", "demo", "--owner=ze0s"))

	assert.Equal(t, "ze0s/demo 2.0.0 is up to date\n", mustRun(t, a, "install", "demo", "--owner=ze0s", "--dry-run"))

	// A change to an input shows what it leads to.
	assert.Equal(t, `update file /home/ze0s/.config/demo/managed.conf
  sha256: 6db9b92caeb7616185d384fede9115cb18fae5140fbbdd46ae6d658d84f861c3 -> 732322f37243042be9e5af21441ccfeed748f1cc2dacce6a9cc8cf31b4207083
`, mustRun(t, a, "install", "demo", "--owner=ze0s", "--set=port=8080", "--dry-run"))
}

func TestInstall_JSON(t *testing.T) {
	a, _ := newTestApp(t)

	assert.JSONEq(t, `{
		"owner": "ze0s",
		"name": "second",
		"recipe": "demo",
		"source": "prebuilt",
		"version": "2.0.0",
		"inputs": {"port": "7474"},
		"health": "http://127.0.0.1:7474/healthz",
		"changes": true,
		"steps": [
			{"action": "none", "kind": "package", "id": "ca-certificates"},
			{"action": "create", "kind": "artifact", "id": "/var/lib/brrito/instances/ze0s/second/current"},
			{"action": "create", "kind": "dir", "id": "/home/ze0s/.config/second"},
			{"action": "create", "kind": "file", "id": "/home/ze0s/.config/second/config.toml"},
			{"action": "create", "kind": "file", "id": "/home/ze0s/.config/second/managed.conf"},
			{"action": "create", "kind": "unit", "id": "brrito-second.service"}
		]
	}`, mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second", "--dry-run", "--output=json"))

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	// An apply writes its events as they come, one JSON value per line.
	assert.Equal(t, []string{
		`{"type":"step","owner":"ze0s","name":"demo","action":"update","kind":"file","id":"/home/ze0s/.config/demo/managed.conf"}`,
		`{"type":"step_done","owner":"ze0s","name":"demo","action":"update","kind":"file","id":"/home/ze0s/.config/demo/managed.conf"}`,
		`{"type":"restart","owner":"ze0s","name":"demo","kind":"unit","id":"brrito-demo.service"}`,
		`{"type":"health_wait","owner":"ze0s","name":"demo","url":"http://127.0.0.1:8080/healthz"}`,
		`{"type":"healthy","owner":"ze0s","name":"demo","url":"http://127.0.0.1:8080/healthz"}`,
	}, lines(mustRun(t, a, "install", "demo", "--owner=ze0s", "--set", "port=8080", "-o", "json")))
}

func TestInstall_Owner(t *testing.T) {
	tests := []struct {
		name     string
		sudoUser string
		args     []string
		want     string
		wantErr  string
	}{
		{
			// brrito never guesses who an app belongs to.
			name:    "none",
			args:    []string{"install", "demo", "--dry-run"},
			wantErr: "no owner: name the user the app runs as with --owner",
		},
		{
			name:     "sudo_user",
			sudoUser: "ze0s",
			args:     []string{"install", "demo", "--dry-run"},
			want:     wantSteps,
		},
		{
			name:     "flag_over_sudo_user",
			sudoUser: "admin",
			args:     []string{"install", "demo", "--owner=ze0s", "--dry-run"},
			want:     wantSteps,
		},
		{
			name:    "unknown_user",
			args:    []string{"install", "demo", "--owner=nobody-here", "--dry-run"},
			wantErr: "could not find owner of instance: nobody-here/demo",
		},
		{
			name:    "unknown_recipe",
			args:    []string{"install", "nope", "--owner=ze0s"},
			wantErr: "could not find recipe: nope",
		},
		{
			name:    "no_recipe",
			args:    []string{"install", "--owner=ze0s"},
			wantErr: "accepts 1 arg(s), received 0",
		},
		{
			name:    "unknown_input",
			args:    []string{"install", "demo", "--owner=ze0s", "--set=colour=blue"},
			wantErr: "recipe demo has no input or variant 'colour'",
		},
		{
			name:    "invalid_set",
			args:    []string{"install", "demo", "--owner=ze0s", "--set=port"},
			wantErr: "invalid --set 'port': must be name=value",
		},
		{
			name:    "unsupported_output",
			args:    []string{"install", "demo", "--owner=ze0s", "--output=yaml"},
			wantErr: "unsupported output 'yaml': must be text or json",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, f := newTestApp(t)
			a.sudoUser = tt.sudoUser

			out, err := run(t, a, tt.args...)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Empty(t, out)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, out)
			}

			// None of these got as far as changing the machine.
			_, err = f.Stat(testConfig)
			require.Error(t, err)
		})
	}
}

func TestInstall_Fails(t *testing.T) {
	a, f := newTestApp(t)
	f.FailUnit(testUnit)

	out, err := run(t, a, "install", "demo", "--owner=ze0s")
	require.ErrorIs(t, err, host.ErrUnitFailed)

	assert.Equal(t, wantSteps+"failed, undoing the changes\n", out)

	_, err = f.Stat(testConfig)
	require.Error(t, err)

	assert.Equal(t, "NAME  OWNER  RECIPE  VERSION  STATE\n", mustRun(t, a, "list"))

	// As JSON the rollback carries the error, so a program that follows the
	// stream learns why without reading stderr.
	out, err = run(t, a, "install", "demo", "--owner=ze0s", "--output=json")
	require.ErrorIs(t, err, host.ErrUnitFailed)

	events := lines(out)
	assert.JSONEq(t, `{
		"type": "rollback",
		"owner": "ze0s",
		"name": "demo",
		"error": "could not apply instance: ze0s/demo: could not apply unit: brrito-demo.service: could not start unit: brrito-demo.service: unit failed to start"
	}`, events[len(events)-1])
}

func TestParseSet(t *testing.T) {
	tests := []struct {
		name    string
		sets    []string
		want    map[string]string
		wantErr string
	}{
		{
			name: "none",
			want: map[string]string{},
		},
		{
			name: "pairs",
			sets: []string{"port=8080", "host=0.0.0.0"},
			want: map[string]string{"port": "8080", "host": "0.0.0.0"},
		},
		{
			// Only the first equals sign splits, and a value can be empty.
			name: "equals_in_value",
			sets: []string{"args=--log=debug", "prefix="},
			want: map[string]string{"args": "--log=debug", "prefix": ""},
		},
		{
			name:    "no_equals",
			sets:    []string{"port"},
			wantErr: "invalid --set 'port': must be name=value",
		},
		{
			name:    "no_name",
			sets:    []string{"=8080"},
			wantErr: "invalid --set '=8080': must be name=value",
		},
		{
			name:    "twice",
			sets:    []string{"port=8080", "port=8081"},
			wantErr: "invalid --set 'port=8081': 'port' is set twice",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseSet(tt.sets)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCommands_NoEngine(t *testing.T) {
	// Without root there is no engine, and every command that needs one
	// says so.
	a := &app{
		engine: func() (engineService, error) {
			return nil, errors.New("brrito has to run as root")
		},
	}

	for _, args := range [][]string{
		{"install", "demo", "--owner=ze0s"},
		{"apply"},
		{"remove", "demo"},
		{"repair", "demo"},
		{"doctor"},
		{"status", "demo"},
		{"list"},
		{"logs", "demo"},
		{"restart", "demo"},
	} {
		t.Run(args[0], func(t *testing.T) {
			out, err := run(t, a, args...)
			require.EqualError(t, err, "brrito has to run as root")
			assert.Empty(t, out)
		})
	}

	// A command that needs none runs as anyone.
	assert.Contains(t, mustRun(t, a, "version"), "Version:")
}

// brrito refuses to build its engine for anyone but root, before it reads or
// writes anything.
func TestNewEngine_NotRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the tests run as root")
	}

	e, err := newEngine(recipes.FS)
	require.EqualError(t, err, "brrito manages system services and has to run as root, so run it with sudo")
	assert.Nil(t, e)
}

func TestCommands_NotInstalled(t *testing.T) {
	a, _ := newTestApp(t)

	for _, args := range [][]string{
		{"remove", "demo"},
		{"repair", "demo"},
		{"doctor", "demo"},
		{"status", "demo"},
		{"logs", "demo"},
		{"restart", "demo"},
	} {
		t.Run(args[0], func(t *testing.T) {
			out, err := run(t, a, args...)
			require.ErrorIs(t, err, state.ErrNotFound)
			require.ErrorContains(t, err, "could not find instance: demo")
			assert.Empty(t, out)
		})
	}
}

// The closing line names the build: the version and the variants.
func TestInstall_Variants(t *testing.T) {
	a, _ := newTestApp(t)

	out := lines(mustRun(t, a, "install", "torrent", "--owner=ze0s", "--set=libtorrent=1.2"))
	assert.Equal(t, "ze0s/torrent 5.3.0 libtorrent=1.2 is installed", out[len(out)-1])

	assert.Equal(t, "ze0s/torrent 5.3.0 libtorrent=1.2 is up to date\n", mustRun(t, a, "install", "torrent", "--owner=ze0s"))
}

// A custom build can come from a file on the machine, which the store copies
// and checks against its sha256. status says where it came from.
func TestInstall_Custom(t *testing.T) {
	a, f := newTestApp(t)

	archive := testArchive(t)
	hash := sha256.Sum256(archive)

	require.NoError(t, f.MkdirAll("/root", 0o700))
	require.NoError(t, f.WriteFile("/root/demo.tar.gz", archive, 0o600))

	out := mustRun(t, a, "install", "demo", "--owner=ze0s", "--version=2.0.0-own",
		"--url=/root/demo.tar.gz", "--sha256="+hex.EncodeToString(hash[:]))
	assert.Equal(t, "ze0s/demo 2.0.0-own is installed", lines(out)[len(lines(out))-1])

	assert.Equal(t, `Instance: ze0s/demo
Recipe:   demo
Source:   prebuilt
Version:  2.0.0-own
Build:    custom, from /root/demo.tar.gz
Unit:     brrito-demo.service, active, enabled
Health:   healthy at http://127.0.0.1:7474/healthz
Inputs:
  port = 7474
`, mustRun(t, a, "status", "demo"))

	assert.Contains(t, mustRun(t, a, "status", "demo", "-o", "json"), `"url":"/root/demo.tar.gz"`)

	// The next install keeps the build.
	assert.Equal(t, "ze0s/demo 2.0.0-own is up to date\n", mustRun(t, a, "install", "demo", "--owner=ze0s", "--dry-run"))
	assert.Contains(t, mustRun(t, a, "install", "demo", "--owner=ze0s", "--dry-run", "-o", "json"), `"url":"/root/demo.tar.gz"`)

	_, err := run(t, a, "install", "demo", "--owner=ze0s", "--url=/root/demo.tar.gz")
	require.EqualError(t, err, "the build at /root/demo.tar.gz needs its sha256, which brrito checks the download against")
}
