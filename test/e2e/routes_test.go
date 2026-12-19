//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routeAsk asks the proxy for a path, with a basic auth login when user is
// not empty, and returns the status code and the body: routeGet on port 80,
// and httpsGet on port 443 where a domain has the apps served there.
type routeAsk func(t *testing.T, instance *incus.Instance, path, user, password string) (int, string)

// routeArrs are the apps that share Sonarr's code base, on the ports their
// recipes give them.
var routeArrs = []arr{
	{name: "sonarr", port: "8989", api: "v3"},
	{name: "radarr", port: "7878", api: "v3"},
	{name: "prowlarr", port: "9696", api: "v1"},
}

// routePages is what each app answers 200 on under its route, without a
// login of its own.
var routePages = map[string]string{
	"sonarr":      "/login",
	"radarr":      "/login",
	"prowlarr":    "/login",
	"qui":         "/",
	"qbittorrent": "/",
	"autobrr":     "/api/healthz/liveness",
}

// proxied is a proxy the apps go behind, and what the tests that run
// against each of them have to know of one.
type proxied struct {
	// name is the recipe, and the instance.
	name string
	unit string
	// routes is the directory with a file a route, which end in ext.
	routes, ext string
	// marks is what grep counts in the route of an app, and open how many
	// it finds once the login is off and no path is set apart from the
	// rest.
	marks, open string
}

var (
	behindNginx = proxied{name: "nginx", unit: nginxUnit, routes: "/etc/nginx/brrito/routes", ext: ".conf", marks: "^location", open: "1"}
	behindCaddy = proxied{name: "caddy", unit: caddyUnit, routes: caddyRoutes, ext: ".caddy", marks: "@skip", open: "0"}
)

// route returns the file with the route of an app.
func (p proxied) route(app string) string {
	return p.routes + "/" + app + p.ext
}

// password returns the password of the login the proxy puts in front of
// the apps.
func (p proxied) password(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	out := brrito(t, instance, "secret", p.name, "password")
	require.Regexp(t, `^[A-Z2-7]{26}\n$`, out)

	return strings.TrimSpace(out)
}

// assertRuns checks that the proxy runs under its unit and starts at boot.
// Neither recipe has a health check, so status reports none.
func (p proxied) assertRuns(t *testing.T, instance *incus.Instance) {
	t.Helper()

	got := status(t, instance, p.name)

	assert.Equal(t, p.unit, got.Unit)
	assert.Equal(t, "active", got.Active)
	assert.True(t, got.Enabled, "%s starts at boot", p.name)
	assert.Nil(t, got.Health)
}

// routeSettled asks the proxy for path with no login until it answers want.
// A reload returns before the proxy has read its config, so the first
// request after a change to a route can still get what the proxy had.
func routeSettled(t *testing.T, instance *incus.Instance, ask routeAsk, path string, want int) {
	t.Helper()

	var code int

	for range 40 {
		if code, _ = ask(t, instance, path, "", ""); code == want {
			return
		}

		time.Sleep(250 * time.Millisecond)
	}

	assert.Equal(t, want, code, "the proxy on %s", path)
}

// assertBehindLogin checks that each app is up and answers under its route,
// to the login of the proxy alone.
func assertBehindLogin(t *testing.T, instance *incus.Instance, ask routeAsk, password string, names ...string) {
	t.Helper()

	for _, name := range names {
		page := "/" + name + routePages[name]

		assertUp(t, instance, name)

		// The login is in front of the app.
		routeSettled(t, instance, ask, page, 401)

		code, _ := ask(t, instance, page, "brrito", "not-the-password")
		assert.Equal(t, 401, code, "%s with another password", name)

		code, _ = ask(t, instance, page, "brrito", password)
		assert.Equal(t, 200, code, "%s through its route", name)
	}
}

// assertBaseURLs checks what each app is told of the path it is served
// under, and that its pages work there.
func assertBaseURLs(t *testing.T, instance *incus.Instance, ask routeAsk, password string) {
	t.Helper()

	// Sonarr, Radarr and Prowlarr answer under their URL base on their
	// own port too, where brrito asks after their health.
	for _, app := range routeArrs {
		assert.Contains(t, sh(t, instance, "cat /etc/systemd/system/"+app.unit()), `__SERVER__URLBASE=/`+app.name+`"`)
		assert.Contains(t, brrito(t, instance, "status", app.name), "healthy at http://127.0.0.1:"+app.port+"/"+app.name+"/ping\n")
	}

	// qui writes its links under its base URL.
	assert.Contains(t, sh(t, instance, "cat /etc/systemd/system/brrito-qui.service"), `Environment="QUI__BASE_URL=/qui/"`)
	// Its health stays at the root of its own port.
	assert.Contains(t, brrito(t, instance, "status", "qui"), "healthy at http://127.0.0.1:7476/health\n")

	_, page := ask(t, instance, "/qui/", "brrito", password)
	assert.Contains(t, page, `href="/qui/`)

	// qBittorrent is told nothing: it writes its links relative to the
	// page, and the proxy takes the base URL off what it asks for.
	assert.Contains(t, brrito(t, instance, "status", "qbittorrent"), "healthy at http://127.0.0.1:8080/\n")

	_, page = ask(t, instance, "/qbittorrent/", "brrito", password)
	assert.Contains(t, page, `src="scripts/`)

	code, _ := ask(t, instance, "/qbittorrent/images/qbittorrent-tray.svg", "brrito", password)
	assert.Equal(t, 200, code)
}

// assertAPIKeys checks that the API of Sonarr, Radarr and Prowlarr takes
// its key with no login of the proxy, and that nothing else of them does.
func assertAPIKeys(t *testing.T, instance *incus.Instance, ask routeAsk, password string) {
	t.Helper()

	for _, app := range routeArrs {
		key := apiKey(t, instance, app.name)
		statusPath := "/" + app.name + "/api/" + app.api + "/system/status"

		// The key alone opens the API, and the app still asks for it.
		code, body := ask(t, instance, statusPath+"?apikey="+key, "", "")
		assert.Equal(t, 200, code, "%s takes its key with no login of the proxy", app.name)
		assert.Regexp(t, `"urlBase":\s*"/`+app.name+`"`, body)

		code, _ = ask(t, instance, statusPath, "", "")
		assert.Equal(t, 401, code, "%s asks for its key", app.name)

		// A browser sends the login of the proxy along, which the app
		// is not thrown by.
		code, _ = ask(t, instance, statusPath+"?apikey="+key, "brrito", password)
		assert.Equal(t, 200, code)

		// The rest of the app stays behind the login of the proxy, key
		// or not.
		code, _ = ask(t, instance, "/"+app.name+"/login?apikey="+key, "", "")
		assert.Equal(t, 401, code)
	}

	// A calendar reads the feed with the key.
	for _, app := range routeArrs[:2] {
		feed := "/" + app.name + "/feed/" + app.api + "/calendar/" + app.name + ".ics"

		code, _ := ask(t, instance, feed+"?apikey="+apiKey(t, instance, app.name), "", "")
		assert.Equal(t, 200, code, "the calendar of %s", app.name)

		code, _ = ask(t, instance, feed, "", "")
		assert.Equal(t, 401, code)
	}

	// Prowlarr's hook set the owner as the first user, through an API
	// that had moved under the URL base.
	_, body := ask(t, instance, "/prowlarr/api/v1/config/host?apikey="+apiKey(t, instance, "prowlarr"), "", "")
	assert.Regexp(t, `"username":\s*"`+owner+`"`, body)

	// The feeds of its indexers are no part of /api.
	code, _ := ask(t, instance, "/prowlarr/1/api?t=caps&apikey="+apiKey(t, instance, "prowlarr"), "", "")
	assert.Equal(t, 401, code)
}

// TestRouteApps puts every app with a route behind an nginx that was there
// first, so each gets its route with its install: the apps that are told a
// base URL answer under it, qBittorrent answers through a route that strips
// it, and the API of Sonarr, Radarr and Prowlarr takes its key with no
// login of nginx. nginx then goes, and each app is back on its own port.
func TestRouteApps(t *testing.T) {
	uses(t, "nginx", "sonarr", "radarr", "prowlarr", "qui", "qbittorrent")
	t.Parallel()

	routeApps(t, behindNginx)
}

// TestRouteAppsCaddy is TestRouteApps with Caddy as the proxy.
func TestRouteAppsCaddy(t *testing.T) {
	uses(t, "caddy", "sonarr", "radarr", "prowlarr", "qui", "qbittorrent")
	t.Parallel()

	routeApps(t, behindCaddy)
}

func routeApps(t *testing.T, p proxied) {
	t.Helper()

	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	brrito(t, instance, "install", p.name)

	password := p.password(t, instance)

	step(t, "install", func(t *testing.T) {
		for _, name := range []string{"sonarr", "radarr", "prowlarr", "qui"} {
			out := brrito(t, instance, "install", name, "--owner", owner)
			assert.Contains(t, out, name+" is served at /"+name+"/\n")
		}

		out := brrito(t, instance, "install", "qbittorrent", "--owner", owner, "--set", "peer_port=51413")
		assert.Contains(t, out, "qbittorrent is served at /qbittorrent/\n")

		assertBehindLogin(t, instance, routeGet, password, "sonarr", "radarr", "prowlarr", "qui", "qbittorrent")
	})

	step(t, "base_url", func(t *testing.T) {
		assertBaseURLs(t, instance, routeGet, password)

		// A browser that came through a tunnel names another port than
		// qBittorrent's, which qBittorrent refuses unless its config says
		// otherwise.
		code, _ := routeGetAs(t, instance, "localhost:8000", "/qbittorrent/", "brrito", password)
		assert.Equal(t, 200, code)
	})

	step(t, "api_key", func(t *testing.T) {
		assertAPIKeys(t, instance, routeGet, password)
	})

	step(t, "login_off", func(t *testing.T) {
		// With the login off the whole route is open, and the paths that
		// skipped it are no longer set apart.
		brrito(t, instance, "install", "sonarr", "--owner", owner, "--set", "basic_auth=false")

		routeSettled(t, instance, routeGet, "/sonarr/login", 200)
		assert.Equal(t, p.open, sh(t, instance, "grep --count '"+p.marks+"' "+p.route("sonarr")+"; true"))

		brrito(t, instance, "install", "sonarr", "--owner", owner, "--set", "basic_auth=true")

		routeSettled(t, instance, routeGet, "/sonarr/login", 401)
		assert.NotEqual(t, p.open, sh(t, instance, "grep --count '"+p.marks+"' "+p.route("sonarr")+"; true"))
	})

	step(t, "proxy_removed", func(t *testing.T) {
		out := brrito(t, instance, "remove", p.name, "--purge")
		require.Contains(t, out, p.name+" is removed\n")

		// Each app is at the root of its own port again.
		for _, app := range routeArrs {
			assertUp(t, instance, app.name)
			assert.NotContains(t, sh(t, instance, "cat /etc/systemd/system/"+app.unit()), "URLBASE")
			assert.Contains(t, brrito(t, instance, "status", app.name), "healthy at http://127.0.0.1:"+app.port+"/ping\n")
		}

		assertUp(t, instance, "qui")
		assert.NotContains(t, sh(t, instance, "cat /etc/systemd/system/brrito-qui.service"), "QUI__BASE_URL")
		assert.Contains(t, brrito(t, instance, "status", "qui"), "healthy at http://127.0.0.1:7476/health\n")

		assertUp(t, instance, "qbittorrent")

		assert.NotContains(t, brrito(t, instance, "apply"), "is served at")
	})
}
