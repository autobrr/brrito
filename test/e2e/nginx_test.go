//go:build e2e

package e2e

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/bale/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	nginxUnit  = "nginx.service"
	nginxState = "/var/lib/bale/instances/@machine/nginx/state.json"
)

// nginxConnect opens descriptor 3 to nginx on port 80, in bash.
//
// A reload returns before nginx has read its config. The install of nginx
// reloads it once with the package's site off and bale's server not yet
// read, so port 80 can be closed for a moment after bale is done, and the
// connect waits for it.
const nginxConnect = `
for try in $(seq 50); do
  if exec 3<>/dev/tcp/127.0.0.1/80; then break; fi 2>/dev/null
  sleep 0.1
done
`

// nginxGet asks nginx on port 80 for path and returns the status code and
// the Server header. bash speaks the HTTP, so the image needs no curl.
func nginxGet(t *testing.T, instance *incus.Instance, path string) (int, string) {
	t.Helper()

	out := sh(t, instance, nginxConnect+`
printf 'GET %s HTTP/1.0\r\nHost: localhost\r\n\r\n' '`+path+`' >&3
tr -d '\r' <&3
`)

	head, _, _ := strings.Cut(out, "\n\n")
	statusLine, headers, _ := strings.Cut(head, "\n")

	fields := strings.Fields(statusLine)
	require.GreaterOrEqual(t, len(fields), 2, "no status line from nginx: %s", out)

	code, err := strconv.Atoi(fields[1])
	require.NoError(t, err, statusLine)

	var server string

	for line := range strings.Lines(headers) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
		if strings.EqualFold(name, "Server") {
			server = value
		}
	}

	return code, server
}

// assertRuns checks that nginx runs under the unit its package ships, and
// starts at boot. Its recipe has no health check, so status reports none.
func assertRuns(t *testing.T, instance *incus.Instance) {
	t.Helper()

	got := status(t, instance, "nginx")

	assert.Equal(t, nginxUnit, got.Unit)
	assert.Equal(t, "active", got.Active)
	assert.True(t, got.Enabled, "nginx starts at boot")
	assert.Nil(t, got.Health)
}

// TestNginx installs nginx from the distro's package, once for the machine
// and with no owner, stops it and breaks its config behind bale's back, and
// removes it, which leaves the package to apt.
func TestNginx(t *testing.T) {
	instance := launch(t)
	online(t, instance)

	// The user who ran sudo owns an app by default, and never this one.
	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	packages := []string{"nginx"}
	require.Equal(t, map[string]string{"nginx": "missing"}, aptMarks(t, instance, packages))

	// Nothing here is left over once nginx is removed. Its package stays,
	// and with it what the package and the ones it depends on put under /etc
	// and, for fontconfig on Ubuntu 22.04, under /usr/local/share.
	const places = "find /home /opt /root /srv /etc/systemd/system -xdev 2>/dev/null | sort; true"

	before := sh(t, instance, places)

	step(t, "dry_run", func(t *testing.T) {
		dry := bale(t, instance, "install", "nginx", "--dry-run")
		assert.Contains(t, dry, "create package nginx\n")
		assert.Contains(t, dry, "create unit nginx.service\n")
		assert.Equal(t, map[string]string{"nginx": "missing"}, aptMarks(t, instance, packages))
	})

	step(t, "refused", func(t *testing.T) {
		for _, tt := range []struct {
			args    []string
			wantErr string
		}{
			{args: []string{"--owner", owner}, wantErr: "installed once for the machine, and takes no owner"},
			{args: []string{"--name", "nginx2"}, wantErr: "takes no other name"},
			{args: []string{"--version", "1.26.3"}, wantErr: "takes no version, url or sha256"},
			{args: []string{"--set", "port=8080"}, wantErr: "has no input or variant 'port'"},
		} {
			res, err := instance.Exec(t.Context(), append([]string{"bale", "install", "nginx"}, tt.args...)...)
			require.Error(t, err, "%v: %s", tt.args, res.Stdout)
			assert.Equal(t, 2, res.ExitCode, tt.args)
			assert.Contains(t, res.Stderr, tt.wantErr)
		}

		assert.Equal(t, map[string]string{"nginx": "missing"}, aptMarks(t, instance, packages))
		assert.Equal(t, "[]", strings.TrimSpace(bale(t, instance, "list", "--output=json")))
	})

	step(t, "install", func(t *testing.T) {
		// sudo names a user, and nginx still gets no owner.
		out := sh(t, instance, "SUDO_USER="+owner+" bale install nginx")
		assert.Contains(t, out, "nginx is installed")
		assertRuns(t, instance)

		got := status(t, instance, "nginx")
		assert.Empty(t, got.Owner)
		assert.Empty(t, got.Version)

		// The package's own unit runs it, and bale wrote none.
		assert.Equal(t, "active enabled", sh(t, instance, "echo $(systemctl is-active "+nginxUnit+") $(systemctl is-enabled "+nginxUnit+")"))
		assert.Empty(t, sh(t, instance, "ls /etc/systemd/system | grep '^bale-' || true"))
		assert.Equal(t, "manual", aptMarks(t, instance, packages)["nginx"])

		// bale's server answers in place of the package's default site,
		// and has no route to serve yet.
		code, server := nginxGet(t, instance, "/")
		assert.Equal(t, 404, code)
		assert.Contains(t, server, "nginx")

		// Its state sits beside the owners', under a name no user can have.
		sh(t, instance, "test -s "+nginxState)

		// Its entry in bale.toml names no owner.
		desired := sh(t, instance, "cat "+desiredPath)
		assert.Contains(t, desired, "recipe = 'nginx'")
		assert.NotContains(t, desired, "owner =")

		assert.Contains(t, sh(t, instance, "SUDO_USER="+owner+" bale install nginx"), "nginx is up to date")
		assert.Regexp(t, `(?m)^nginx is up to date$`, bale(t, instance, "apply"))
		assert.Equal(t, "nginx: ok\n", bale(t, instance, "doctor"))

		list := bale(t, instance, "list")
		assert.Regexp(t, `(?m)^nginx\s+-\s+nginx\s+-\s+active$`, list)
	})

	step(t, "stopped", func(t *testing.T) {
		sh(t, instance, "systemctl stop "+nginxUnit+" && systemctl disable "+nginxUnit)

		res, err := instance.Exec(t.Context(), "bale", "doctor")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stdout, "unit "+nginxUnit+" is changed")

		bale(t, instance, "repair", "nginx")
		assertRuns(t, instance)
		assert.Equal(t, "nginx: ok\n", bale(t, instance, "doctor"))
	})

	step(t, "broken_config", func(t *testing.T) {
		// nginx refuses to start on a config it cannot read. bale says so,
		// and leaves the config, which is not its own, alone.
		sh(t, instance, "systemctl stop "+nginxUnit+" && echo 'not a directive' >/etc/nginx/conf.d/broken.conf")

		res, err := instance.Exec(t.Context(), "bale", "repair", "nginx")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		sh(t, instance, "test -e /etc/nginx/conf.d/broken.conf")

		// The package was there before the repair, so its failure does not
		// hand it to apt autoremove.
		assert.Equal(t, "manual", aptMarks(t, instance, packages)["nginx"])

		sh(t, instance, "rm /etc/nginx/conf.d/broken.conf")
		bale(t, instance, "repair", "nginx")
		assertRuns(t, instance)
	})

	step(t, "own_sites", func(t *testing.T) {
		// A site the admin adds is theirs. nginx serves it next to bale's
		// server, and bale has no quarrel with it.
		sh(t, instance, `printf 'server { listen 8088; location / { return 204; } }\n' >/etc/nginx/conf.d/own.conf && systemctl reload `+nginxUnit)

		assert.Contains(t, bale(t, instance, "install", "nginx"), "nginx is up to date")
		assert.Equal(t, "nginx: ok\n", bale(t, instance, "doctor"))
		assertRuns(t, instance)

		sh(t, instance, "rm /etc/nginx/conf.d/own.conf && systemctl reload "+nginxUnit)
	})

	step(t, "remove", func(t *testing.T) {
		out := bale(t, instance, "remove", "nginx")
		assert.Contains(t, out, "nginx is removed")

		// bale removes no package. nginx stops, stays off at boot, and is
		// apt's to take with autoremove.
		assert.Equal(t, "inactive disabled", sh(t, instance, "echo $(systemctl is-active "+nginxUnit+") $(systemctl is-enabled "+nginxUnit+")"))
		assert.Equal(t, map[string]string{"nginx": "auto"}, aptMarks(t, instance, packages))
		assert.False(t, slices.ContainsFunc(listening(t, instance), func(addr string) bool {
			return strings.HasSuffix(addr, ":80")
		}), "nothing listens on port 80")

		assert.Equal(t, "[]", strings.TrimSpace(bale(t, instance, "list", "--output=json")))
		assert.NotContains(t, sh(t, instance, "cat "+desiredPath), "nginx")
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/bale/instances"))

		// The package's default site is back on, and its config loads.
		assert.Equal(t, "/etc/nginx/sites-available/default", sh(t, instance, "readlink /etc/nginx/sites-enabled/default"))
		sh(t, instance, "test ! -e /etc/nginx/conf.d/bale.conf && nginx -t")

		assertNoStrays(t, strings.Split(before, "\n"), strings.Split(sh(t, instance, places), "\n"))
	})

	step(t, "install_again", func(t *testing.T) {
		// The package is still there, and the unit comes back up.
		bale(t, instance, "install", "nginx")
		assertRuns(t, instance)
		assert.Equal(t, "manual", aptMarks(t, instance, packages)["nginx"])
	})
}
