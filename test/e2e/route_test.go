//go:build e2e

package e2e

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/bale/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	nginxSite    = "/etc/nginx/sites-enabled/default"
	nginxServer  = "/etc/nginx/conf.d/bale.conf"
	nginxLogins  = "/etc/nginx/bale/htpasswd"
	nginxParked  = "/etc/nginx/bale/default-site"
	autobrrRoute = "/etc/nginx/bale/routes/autobrr.conf"

	autobrrUnitFile = "/etc/systemd/system/bale-autobrr.service"
)

// routeGet asks nginx on port 80 for path, with a basic auth login when user
// is not empty, and returns the status code and the body. bash speaks the
// HTTP, so the image needs no curl. A password from bale is letters and
// digits, and the header carries it as base64 either way.

func routeGet(t *testing.T, instance *incus.Instance, path, user, password string) (int, string) {
	t.Helper()

	return routeGetAs(t, instance, "localhost", path, user, password)
}

// routeGetAs is routeGet with the Host a browser names: a port in it is the
// one the browser reached nginx on, as through a tunnel.
func routeGetAs(t *testing.T, instance *incus.Instance, host, path, user, password string) (int, string) {
	t.Helper()

	header := ""
	if user != "" {
		header = `Authorization: Basic ` + base64.StdEncoding.EncodeToString([]byte(user+":"+password)) + `\r\n`
	}

	out := sh(t, instance, nginxConnect+`
printf 'GET %s HTTP/1.0\r\nHost: %s\r\n%b\r\n' '`+path+`' '`+host+`' '`+header+`' >&3
tr -d '\r' <&3
`)

	head, body, _ := strings.Cut(out, "\n\n")
	statusLine, _, _ := strings.Cut(head, "\n")

	fields := strings.Fields(statusLine)
	require.GreaterOrEqual(t, len(fields), 2, "no status line from nginx: %s", out)

	code, err := strconv.Atoi(fields[1])
	require.NoError(t, err, statusLine)

	return code, body
}

// proxyPassword returns the password of the login nginx puts in front of
// the apps.
func proxyPassword(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	out := bale(t, instance, "secret", "nginx", "password")
	require.Regexp(t, `^[A-Z2-7]{26}\n$`, out)

	return strings.TrimSpace(out)
}

// TestRoute puts autobrr behind nginx: an app that was there before nginx
// gets its route from an apply, the login in front of it is changed and
// turned off, a config nginx refuses stops a change, and nginx goes again,
// which puts autobrr back on its own port and nginx as its package set it
// up.
func TestRoute(t *testing.T) {
	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	const liveness = "/api/healthz/liveness"

	step(t, "app_without_a_proxy", func(t *testing.T) {
		out := bale(t, instance, "install", "autobrr", "--owner", owner)
		assert.NotContains(t, out, "is served at")
		assertUp(t, instance, "autobrr")

		// With no nginx bale tells autobrr no base URL, and it is at the
		// root of its own port unless its config says otherwise.
		assert.NotContains(t, sh(t, instance, "cat "+autobrrUnitFile), "AUTOBRR__BASE_URL")

		// The login of a route is the instance's, on from the start.
		assert.Equal(t, "true", status(t, instance, "autobrr").Inputs["basic_auth"])
	})

	step(t, "proxy", func(t *testing.T) {
		assert.Equal(t, strings.Join([]string{
			"create file /var/lib/bale/secrets/@machine/nginx.json",
			"create package nginx",
			"create dir /etc/nginx/bale",
			"create dir /etc/nginx/bale/routes",
			"create disabled_site " + nginxSite,
			"create proxy_file " + nginxLogins,
			"create proxy_file " + nginxServer,
			"create unit nginx.service",
			"create dir /var/lib/bale/acme-challenge",
			"create dir /var/lib/bale/acme",
			"create dir /var/lib/bale/certificates",
			"",
		}, "\n"), bale(t, instance, "install", "nginx", "--dry-run"))

		out := bale(t, instance, "install", "nginx")
		assert.Contains(t, out, "nginx is installed\n")
		assert.Contains(t, out, "bale secret nginx prints its password\n")

		// An install changes nginx alone, and says what gives the app that
		// was there its route.
		assert.Contains(t, out, "bale apply routes autobrr through nginx\n")
		assertRuns(t, instance)

		// bale's server stands in for the package's default site, whose
		// link bale keeps for the remove, and serves nothing but routes.
		sh(t, instance, "test ! -e "+nginxSite+" && test -e /etc/nginx/sites-available/default")
		assert.Equal(t, "/etc/nginx/sites-available/default", sh(t, instance, "readlink "+nginxParked))

		code, _ := routeGet(t, instance, "/", "", "")
		assert.Equal(t, 404, code)

		code, _ = routeGet(t, instance, "/autobrr/", "", "")
		assert.Equal(t, 404, code, "no route before the apply")

		// The hash is root's, and the workers of nginx read it.
		assert.Equal(t, "640 root www-data", sh(t, instance, "stat -c '%a %U %G' "+nginxLogins))
		assert.Regexp(t, `^bale:\$2a\$10\$[./A-Za-z0-9]{53}$`, sh(t, instance, "cat "+nginxLogins))
		assert.NotContains(t, sh(t, instance, "cat "+nginxLogins), proxyPassword(t, instance))

		assert.Equal(t, "bale", status(t, instance, "nginx").Inputs["user"])
	})

	step(t, "route", func(t *testing.T) {
		dry := bale(t, instance, "apply", "--dry-run")
		assert.Contains(t, dry, "create proxy_file "+autobrrRoute+"\n")

		out := bale(t, instance, "apply")
		assert.Contains(t, out, "autobrr is served at /autobrr/\n")
		assertUp(t, instance, "autobrr")
		assert.Contains(t, sh(t, instance, "cat "+autobrrUnitFile), `Environment="AUTOBRR__BASE_URL=/autobrr/"`)

		password := proxyPassword(t, instance)

		code, _ := routeGet(t, instance, "/autobrr/", "", "")
		assert.Equal(t, 401, code, "the login is in front of the route")

		code, _ = routeGet(t, instance, "/autobrr/", "bale", "not-the-password")
		assert.Equal(t, 401, code)

		// autobrr is told where it is served, and nginx takes that off the
		// path, so the page, its links and its API all work under it.
		code, page := routeGet(t, instance, "/autobrr/", "bale", password)
		assert.Equal(t, 200, code)
		assert.Contains(t, page, `/autobrr\/`)

		code, _ = routeGet(t, instance, "/autobrr"+liveness, "bale", password)
		assert.Equal(t, 200, code)

		code, _ = routeGet(t, instance, "/autobrr", "bale", password)
		assert.Equal(t, 301, code)

		// bale asks the app on its own port, where it answers at the root.
		assert.Contains(t, bale(t, instance, "status", "autobrr"), "healthy at http://127.0.0.1:7474"+liveness+"\n")

		assert.Regexp(t, `(?m)^nginx is up to date$`, bale(t, instance, "apply"))
		assert.Equal(t, "nginx: ok\n"+owner+"/autobrr: ok\n", bale(t, instance, "doctor"))
	})

	step(t, "second_instance", func(t *testing.T) {
		// One installed while nginx is there gets its route at once.
		out := bale(t, instance, "install", "autobrr", "--owner", owner, "--name", "autobrr2")
		assert.Contains(t, out, "autobrr2 is served at /autobrr2/\n")

		password := proxyPassword(t, instance)

		code, _ := routeGet(t, instance, "/autobrr2"+liveness, "bale", password)
		assert.Equal(t, 200, code)

		// Its route goes with it, and the other's stays.
		bale(t, instance, "remove", "autobrr2", "--purge")

		code, _ = routeGet(t, instance, "/autobrr2/", "bale", password)
		assert.Equal(t, 404, code)

		code, _ = routeGet(t, instance, "/autobrr"+liveness, "bale", password)
		assert.Equal(t, 200, code)
	})

	step(t, "login", func(t *testing.T) {
		password := proxyPassword(t, instance)

		// Another user keeps the password.
		bale(t, instance, "install", "nginx", "--set", "user="+owner)
		assert.Equal(t, password, proxyPassword(t, instance))

		code, _ := routeGet(t, instance, "/autobrr"+liveness, owner, password)
		assert.Equal(t, 200, code)

		code, _ = routeGet(t, instance, "/autobrr"+liveness, "bale", password)
		assert.Equal(t, 401, code)

		res, err := instance.Exec(t.Context(), "bale", "install", "nginx", "--set", "user=a:b")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 2, res.ExitCode)
		assert.Contains(t, res.Stderr, "invalid user 'a:b' for the proxy's login")

		// One instance turns the login off, which its app is not started
		// over for, and bale.toml keeps.
		pid := sh(t, instance, "systemctl show -p MainPID --value bale-autobrr.service")

		bale(t, instance, "install", "autobrr", "--owner", owner, "--set", "basic_auth=false")
		assert.Equal(t, pid, sh(t, instance, "systemctl show -p MainPID --value bale-autobrr.service"))
		assert.Contains(t, sh(t, instance, "cat "+desiredPath), "basic_auth = false")

		code, _ = routeGet(t, instance, "/autobrr"+liveness, "", "")
		assert.Equal(t, 200, code)

		bale(t, instance, "apply")

		code, _ = routeGet(t, instance, "/autobrr"+liveness, "", "")
		assert.Equal(t, 200, code, "an apply leaves the login off")

		bale(t, instance, "install", "autobrr", "--owner", owner, "--set", "basic_auth=true")

		code, _ = routeGet(t, instance, "/autobrr"+liveness, "", "")
		assert.Equal(t, 401, code)
	})

	step(t, "refused_config", func(t *testing.T) {
		// nginx reads all of its config or none, so a file of the admin's
		// that it refuses stops a change to a route. bale takes its own
		// change back, and nginx goes on serving what it had.
		sh(t, instance, "echo 'not a directive' >/etc/nginx/conf.d/broken.conf")

		before := sh(t, instance, "cat "+autobrrRoute)

		res, err := instance.Exec(t.Context(), "bale", "install", "autobrr", "--owner", owner, "--set", "basic_auth=false")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stderr, "nginx refuses its config with "+autobrrRoute)
		assert.Contains(t, res.Stderr, "broken.conf")

		assert.Equal(t, before, sh(t, instance, "cat "+autobrrRoute))
		assert.NotContains(t, sh(t, instance, "cat "+desiredPath), "basic_auth = false")

		code, _ := routeGet(t, instance, "/autobrr"+liveness, owner, proxyPassword(t, instance))
		assert.Equal(t, 200, code)

		sh(t, instance, "rm /etc/nginx/conf.d/broken.conf")
		assert.Equal(t, "nginx: ok\n"+owner+"/autobrr: ok\n", bale(t, instance, "doctor"))
	})

	step(t, "default_site_back_on", func(t *testing.T) {
		// The package's site claims the same requests as bale's server,
		// and nginx takes one of the two. A repair turns it off again.
		sh(t, instance, "ln -s /etc/nginx/sites-available/default "+nginxSite)

		res, err := instance.Exec(t.Context(), "bale", "doctor")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stdout, "disabled_site "+nginxSite)

		bale(t, instance, "repair", "nginx")
		sh(t, instance, "test ! -e "+nginxSite)
		assertRuns(t, instance)
	})

	step(t, "proxy_dropped", func(t *testing.T) {
		// bale.toml without nginx: the remove of nginx takes the route
		// while nginx is there to be told, tells autobrr it is on its own
		// port again, and then takes nginx.
		sh(t, instance, "printf \"schema = 1\\n\\n[[instance]]\\nrecipe = 'autobrr'\\nowner = '"+owner+"'\\n\" >"+desiredPath)

		dry := bale(t, instance, "apply", "--dry-run")
		assert.Contains(t, dry, "delete proxy_file "+autobrrRoute+"\n")
		assert.Contains(t, dry, "remove nginx\n")

		out := bale(t, instance, "apply")
		assert.Less(t, strings.Index(out, "delete proxy_file "+autobrrRoute+"\n"), strings.Index(out, "delete unit "+nginxUnit+"\n"))
		assert.Contains(t, out, "delete proxy_file "+autobrrRoute+"\n")
		assert.Contains(t, out, "nginx is removed\n")
		assert.NotContains(t, out, "is served at", "the route is about to go")

		assertUp(t, instance, "autobrr")
		assert.NotContains(t, sh(t, instance, "cat "+autobrrUnitFile), "AUTOBRR__BASE_URL")

		// nginx is as its package set it up: its default site on, and
		// nothing of bale's read by it. Its config still loads.
		assert.Equal(t, "/etc/nginx/sites-available/default", sh(t, instance, "readlink "+nginxSite))
		sh(t, instance, "test ! -e "+nginxServer+" && test ! -e "+nginxLogins+" && test ! -e "+autobrrRoute+" && test ! -e "+nginxParked)
		sh(t, instance, "nginx -t")
		assert.Equal(t, "inactive disabled", sh(t, instance, "echo $(systemctl is-active "+nginxUnit+") $(systemctl is-enabled "+nginxUnit+")"))

		assert.Regexp(t, `(?m)^`+owner+`/autobrr \S+ is up to date$`, bale(t, instance, "apply"))
		assert.Equal(t, owner+"/autobrr: ok\n", bale(t, instance, "doctor"))
	})

	step(t, "proxy_removed_alone", func(t *testing.T) {
		bale(t, instance, "install", "nginx")
		assert.Contains(t, bale(t, instance, "apply"), "autobrr is served at /autobrr/\n")

		// The password is kept from the install before, as any secret is
		// through a remove without --purge.
		code, _ := routeGet(t, instance, "/autobrr"+liveness, "bale", proxyPassword(t, instance))
		assert.Equal(t, 200, code)

		// A remove of nginx takes the route of the app first, and leaves
		// nothing for an apply to do.
		out := bale(t, instance, "remove", "nginx", "--purge")
		assert.Contains(t, out, "delete proxy_file "+autobrrRoute+"\n")
		assert.NotContains(t, out, "bale apply")

		// With --purge bale's part of the config goes.
		sh(t, instance, "test ! -e /etc/nginx/bale")

		assertUp(t, instance, "autobrr")
		assert.NotContains(t, sh(t, instance, "cat "+autobrrUnitFile), "AUTOBRR__BASE_URL")
		assert.Regexp(t, `(?m)^`+owner+`/autobrr \S+ is up to date$`, bale(t, instance, "apply"))
		assert.Equal(t, owner+"/autobrr: ok\n", bale(t, instance, "doctor"))
	})
}
