package cli

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An app from a package is installed once for the machine. Nobody owns it,
// the user who ran sudo included.
func TestInstall_Machine(t *testing.T) {
	a, f := newTestApp(t)
	a.sudoUser = "ze0s"

	assert.Equal(t, "create package nginx\ncreate unit nginx.service\n", mustRun(t, a, "install", "web", "--dry-run"))

	assert.Equal(t, `create package nginx
create unit nginx.service
wait up to 1m for http://127.0.0.1:80/
web is installed
`, mustRun(t, a, "install", "web"))

	assert.Equal(t, host.UnitActive, f.Unit(testWebUnit).Active)

	// Its entry names no owner.
	assert.Equal(t, []desired.Instance{{Recipe: "web"}}, readDesired(t, f))
	assert.Contains(t, readFile(t, f, desiredPath), "[[instance]]\nrecipe = 'web'\n")
	assert.NotContains(t, readFile(t, f, desiredPath), "owner")

	assert.Equal(t, "wait up to 1m for http://127.0.0.1:80/\nweb is up to date\n", mustRun(t, a, "install", "web"))
	assert.Equal(t, "web is up to date\n", mustRun(t, a, "install", "web", "--dry-run"))

	assert.JSONEq(t, `{
		"owner": "",
		"name": "web",
		"recipe": "web",
		"source": "package",
		"health": "http://127.0.0.1:80/",
		"changes": false,
		"steps": [
			{"action": "none", "kind": "package", "id": "nginx"},
			{"action": "none", "kind": "unit", "id": "nginx.service"}
		]
	}`, mustRun(t, a, "install", "web", "--dry-run", "--output=json"))
}

func TestInstall_Machine_Refuses(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "owner", args: []string{"--owner=ze0s"}, wantErr: "recipe web is installed once for the machine, and takes no owner"},
		{name: "name", args: []string{"--name=web2"}, wantErr: "recipe web is installed once for the machine, as web, and takes no other name"},
		{name: "version", args: []string{"--version=1.26.3"}, wantErr: "takes no version, url or sha256"},
		{name: "url", args: []string{"--url=/root/nginx", "--sha256=" + strings.Repeat("0", 64)}, wantErr: "takes no version, url or sha256"},
		{name: "set", args: []string{"--set=port=8080"}, wantErr: "recipe web has no input or variant 'port'"},
	}

	// The file an admin wrote, with its comment.
	const file = "# kept by hand\nschema = 1\n\n[[instance]]\nrecipe = \"web\"\n"

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, f := newTestApp(t)
			a.sudoUser = "ze0s"

			_, err := run(t, a, append([]string{"install", "web"}, tt.args...)...)
			require.ErrorContains(t, err, tt.wantErr)
			assert.True(t, errors.IsInvalid(err))

			// A machine brrito never ran on gets no file from a refusal the
			// recipe alone decides, which is every one but the --set.
			if tt.name == "set" {
				assert.Empty(t, readDesired(t, f))
			} else {
				_, err = f.Stat(desiredPath)
				require.ErrorIs(t, err, fs.ErrNotExist)
			}

			assert.Equal(t, host.FakeUnit{Active: host.UnitInactive}, f.Unit(testWebUnit))

			// And a file that is there is not written again.
			if tt.name == "set" {
				return
			}

			writeDesired(t, f, desiredPath, file)

			_, err = run(t, a, append([]string{"install", "web"}, tt.args...)...)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, file, readFile(t, f, desiredPath))
		})
	}
}

func TestStatus_Machine(t *testing.T) {
	a, _ := newTestApp(t)

	mustRun(t, a, "install", "web")
	mustRun(t, a, "install", "demo", "--owner=ze0s")

	// brrito records no version of a package, which apt upgrades on its own.
	assert.Equal(t, `Instance: web
Recipe:   web
Source:   package
Unit:     nginx.service, active, enabled
Health:   healthy at http://127.0.0.1:80/
`, mustRun(t, a, "status", "web"))

	assert.JSONEq(t, `{
		"owner": "",
		"name": "web",
		"recipe": "web",
		"source": "package",
		"version": "",
		"inputs": {},
		"unit": "nginx.service",
		"enabled": true,
		"active": "active",
		"health": {"url": "http://127.0.0.1:80/", "ok": true}
	}`, mustRun(t, a, "status", "web", "--output=json"))

	assert.Equal(t, `NAME  OWNER  RECIPE  VERSION  STATE
web   -      web     -        active
demo  ze0s   demo    2.0.0    active
`, mustRun(t, a, "list"))

	assert.Equal(t, "web: ok\nze0s/demo: ok\n", mustRun(t, a, "doctor"))
}

func TestRemove_Machine(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "web")

	assert.Equal(t, "delete unit nginx.service\nkeep package nginx\nweb is removed\n", mustRun(t, a, "remove", "web"))

	assert.Empty(t, readDesired(t, f))
	assert.Equal(t, host.UnitInactive, f.Unit(testWebUnit).Active)
	assert.False(t, f.Unit(testWebUnit).Enabled)
}

func TestApply_Machine(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"web\"\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n")

	assert.Equal(t, `web
  create package nginx
  create unit nginx.service
`+"ze0s/demo 2.0.0\n"+indent(wantSteps), mustRun(t, a, "apply", "--dry-run"))

	mustRun(t, a, "apply")
	assert.Equal(t, []string{"web", "demo"}, listed(t, a))

	// The file brrito makes from state lists the app as it was written.
	require.NoError(t, f.Remove(desiredPath))
	mustRun(t, a, "apply")
	assert.Equal(t, []desired.Instance{{Recipe: "web"}, {Recipe: "demo", Owner: "ze0s"}}, readDesired(t, f))

	// An entry that goes takes the app along.
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n")

	assert.Contains(t, mustRun(t, a, "apply"), "web is removed\n")
	assert.Equal(t, []string{"demo"}, listed(t, a))
	assert.Equal(t, host.UnitInactive, f.Unit(testWebUnit).Active)
}

// A file with an owner on an app that has none, or none on an app that runs
// as one, is refused whole, before it becomes the machine's.
func TestApply_Machine_Owners(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		wantErr string
	}{
		{
			name:    "owner_on_the_machines_app",
			file:    "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"web\"\nowner = \"ze0s\"\n",
			wantErr: "invalid /root/brrito.toml: invalid instance 2: recipe web is installed once for the machine, and takes no owner",
		},
		{
			name:    "name_on_the_machines_app",
			file:    "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"web\"\nname = \"web2\"\n",
			wantErr: "invalid /root/brrito.toml: invalid instance 2: recipe web is installed once for the machine, as web, and takes no other name",
		},
		{
			name:    "version_on_the_machines_app",
			file:    "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"web\"\nversion = \"1.26.3\"\n",
			wantErr: "invalid /root/brrito.toml: invalid instance 2: recipe web installs the package nginx in the version this machine's release ships, and takes no version, url or sha256",
		},
		{
			name:    "no_owner_on_a_users_app",
			file:    "schema = 1\n\n[[instance]]\nrecipe = \"web\"\n\n[[instance]]\nrecipe = \"demo\"\n",
			wantErr: "invalid /root/brrito.toml: invalid instance 2: no owner",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, f := newTestApp(t)
			writeDesired(t, f, "/root/brrito.toml", tt.file)

			for _, args := range [][]string{{"apply", "--config=/root/brrito.toml"}, {"apply", "--config=/root/brrito.toml", "--dry-run"}} {
				_, err := run(t, a, args...)
				require.EqualError(t, err, tt.wantErr)
				assert.True(t, errors.IsInvalid(err))
			}

			assert.Empty(t, listed(t, a))

			_, err := f.Stat(desiredPath)
			require.Error(t, err)

			// The machine's own file is held to the same.
			writeDesired(t, f, desiredPath, tt.file)

			_, err = run(t, a, "apply")
			require.ErrorContains(t, err, "invalid /etc/brrito/brrito.toml: invalid instance 2")
			assert.Empty(t, listed(t, a))
		})
	}
}

// An entry whose recipe brrito does not have fails alone, as before.
func TestApply_Machine_UnknownRecipe(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"nope\"\n\n[[instance]]\nrecipe = \"web\"\n")

	_, err := run(t, a, "apply")
	require.ErrorContains(t, err, "could not find recipe: nope")
	assert.Equal(t, []string{"web"}, listed(t, a))
}

// A package with nothing to run is installed and listed with no unit, no
// state and no health, and doctor goes by the package alone.
func TestInstall_Machine_NoService(t *testing.T) {
	a, _ := newTestApp(t)

	assert.Equal(t, "create package kit\nkit is installed\n", mustRun(t, a, "install", "kit"))
	assert.Equal(t, "kit is up to date\n", mustRun(t, a, "install", "kit"))

	assert.Equal(t, `NAME  OWNER  RECIPE  VERSION  STATE
kit   -      kit     -        -
`, mustRun(t, a, "list"))

	assert.Equal(t, "Instance: kit\nRecipe:   kit\nSource:   package\n", mustRun(t, a, "status", "kit"))
	assert.Equal(t, "kit: ok\n", mustRun(t, a, "doctor"))

	assert.Equal(t, "keep package kit\nkit is removed\n", mustRun(t, a, "remove", "kit"))
}
