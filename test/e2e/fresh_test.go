//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"regexp"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// freshConfig is all a new machine is given of what it is to become: the
// six apps and the proxy in front of them, with a name to serve them under.
//
// The proxy comes last, as in the example of brrito apply's own help. brrito has
// to put it ahead of the apps it serves, or none of them gets its route.
func freshConfig(proxy string) string {
	return `schema = 1

[[instance]]
recipe = "qbittorrent"
owner  = "` + owner + `"
set    = { peer_port = 51413 }

[[instance]]
recipe = "sonarr"
owner  = "` + owner + `"

[[instance]]
recipe = "radarr"
owner  = "` + owner + `"

[[instance]]
recipe = "prowlarr"
owner  = "` + owner + `"

[[instance]]
recipe = "qui"
owner  = "` + owner + `"

[[instance]]
recipe = "autobrr"
owner  = "` + owner + `"

[[instance]]
recipe = "` + proxy + `"
set    = { domain = "` + tlsDomain + `", acme_server = "https://localhost:14000/dir" }
`
}

// unattended runs brrito as a provisioning tool does, and returns what it
// printed. brrito gets a session of its own, which has no terminal to ask
// anything on, nothing to read, and the bare environment of a systemd
// service: a PATH, and no HOME or TERM. cloud-init runs its commands so. The
// script fails before brrito runs if a terminal can be reached all the same.
func unattended(t *testing.T, instance *incus.Instance, args ...string) string {
	t.Helper()

	usesIn(t, instance, args)

	// The output is kept whole, with the line break at its end.
	res, err := instance.Exec(t.Context(), "bash", "-c", `
setsid --wait env --ignore-environment PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin bash -c '
if [ -t 0 ] || [ -t 1 ] || [ -t 2 ] || (: </dev/tty) 2>/dev/null; then
	echo "a terminal is attached" >&2
	exit 97
fi

exec brrito "$@"
' brrito `+strings.Join(args, " ")+` </dev/null
`)
	require.NoError(t, err, "stdout: %s", res.Stdout)

	return res.Stdout
}

// mainPIDs returns the main process of each unit, which a restart changes.
func mainPIDs(t *testing.T, instance *incus.Instance, units ...string) string {
	t.Helper()

	return sh(t, instance, "for unit in "+strings.Join(units, " ")+"; do systemctl show --property MainPID --value $unit; done | xargs")
}

// TestFreshMachine sets a new machine up from a brrito.toml alone, in one
// apply with no terminal: nginx, a certificate for its domain, and all six
// apps, each behind the login of nginx on its route. The same apply again
// changes nothing.
//
// Before the apply the machine gets its owner, and what stands in for the
// world around it: the certificate authority, and a name that leads to it.
func TestFreshMachine(t *testing.T) {
	uses(t, "nginx", "qbittorrent", "sonarr", "radarr", "prowlarr", "qui", "autobrr")
	t.Parallel()

	freshMachine(t, behindNginx)
}

// TestFreshMachineCaddy is TestFreshMachine with Caddy as the proxy, which
// gets the certificate for the domain itself, once it runs.
func TestFreshMachineCaddy(t *testing.T) {
	uses(t, "caddy", "qbittorrent", "sonarr", "radarr", "prowlarr", "qui", "autobrr")
	t.Parallel()

	freshMachine(t, behindCaddy)
}

func freshMachine(t *testing.T, p proxied) {
	t.Helper()

	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)
	sh(t, instance, tlsSetup)
	sh(t, instance, "cat >/root/brrito.toml <<'EOF'\n"+freshConfig(p.name)+"EOF")

	// An app that comes as a release is named with its version.
	installed := regexp.MustCompile(`(?m)^` + p.name + `( \S+)? is installed$`)
	upToDate := `(?m)^` + p.name + `( \S+)? is up to date$`

	apps := []string{"qbittorrent", "sonarr", "radarr", "prowlarr", "qui", "autobrr"}

	// The unit of each instance, and what brrito doctor says of one that is
	// as its recipe has it.
	units := append(make([]string, 0, len(apps)+1), p.unit)
	sound := append(make([]string, 0, len(apps)+1), p.name+": ok")

	for _, name := range apps {
		units = append(units, "brrito-"+name+".service")
		sound = append(sound, owner+"/"+name+": ok")
	}

	var password string

	step(t, "apply", func(t *testing.T) {
		out := unattended(t, instance, "apply", "--config", "/root/brrito.toml")

		// The proxy goes first, so each app gets its route with its
		// install, and nothing is left for a second apply.
		first := installed.FindStringIndex(out)
		require.NotNil(t, first, out)
		assert.NotContains(t, out, "brrito apply routes")

		for _, name := range apps {
			assert.Regexp(t, `(?m)^`+owner+`/`+name+` \S.* is installed$`, out)
			assert.Contains(t, out, name+" is served at /"+name+"/\n")
			assert.Less(t, first[0], strings.Index(out, owner+"/"+name+" "), "%s is installed before %s", p.name, name)
		}

		var list []instanceStatus
		require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "list", "--output=json")), &list))
		assert.Len(t, list, len(apps)+1)

		p.assertRuns(t, instance)
		assert.Equal(t, tlsDomain, status(t, instance, p.name).Inputs["domain"])

		password = p.password(t, instance)
	})

	step(t, "behind_login", func(t *testing.T) {
		assertBehindLogin(t, instance, httpsGet, password, apps...)

		// Port 80 serves no app, with the login or without: it sends
		// every request on to the same path over https.
		for _, name := range apps {
			page := "/" + name + routePages[name]
			out := sh(t, instance, "curl --silent --output /dev/null --user 'brrito:"+password+"' --write-out '%{http_code} %{redirect_url}' 'http://127.0.0.1"+page+"'; true")
			assert.Equal(t, "301 https://"+tlsDomain+page, out, "%s on port 80", name)
		}

		// Nothing but the routes is served under the name.
		code, _ := httpsGet(t, instance, "/", "brrito", password)
		assert.Equal(t, 404, code)
	})

	step(t, "base_url", func(t *testing.T) {
		assertBaseURLs(t, instance, httpsGet, password)

		// autobrr is told where it is served, and writes its links there.
		assert.Contains(t, sh(t, instance, "cat "+autobrrUnitFile), `Environment="AUTOBRR__BASE_URL=/autobrr/"`)

		_, page := httpsGet(t, instance, "/autobrr/", "brrito", password)
		assert.Contains(t, page, `/autobrr\/`)
	})

	step(t, "api_key", func(t *testing.T) {
		assertAPIKeys(t, instance, httpsGet, password)
	})

	step(t, "apply_again", func(t *testing.T) {
		before := mainPIDs(t, instance, units...)
		require.NotContains(t, strings.Fields(before), "0", "a unit has no main process")

		// Nothing is planned.
		dry := strings.Split(strings.TrimSpace(brrito(t, instance, "apply", "--config", "/root/brrito.toml", "--dry-run")), "\n")
		assert.Len(t, dry, len(units))

		for _, line := range dry {
			assert.Regexp(t, ` is up to date$`, line)
		}

		out := unattended(t, instance, "apply", "--config", "/root/brrito.toml")

		assert.Regexp(t, upToDate, out)

		for _, name := range apps {
			assert.Regexp(t, `(?m)^`+owner+`/`+name+` \S.* is up to date$`, out)
			assert.Contains(t, out, name+" is served at /"+name+"/\n")
		}

		// No step is taken. What is left says where each instance stands:
		// that it answers, that nothing changed, which secrets it has, and
		// where it is served.
		for line := range strings.Lines(out) {
			assert.Regexp(t, `^(wait up to \S+ for http://127\.0\.0\.1:\d+/\S*|\S.* is up to date|brrito secret [a-z]+ prints its [a-z_ ]+|[a-z]+ is served at /[a-z]+/)\n$`, line)
		}

		// No app was started over, and neither was the proxy.
		assert.Equal(t, before, mainPIDs(t, instance, units...))

		code, _ := httpsGet(t, instance, "/autobrr"+routePages["autobrr"], "brrito", password)
		assert.Equal(t, 200, code)

		assert.ElementsMatch(t, sound, strings.Split(strings.TrimSpace(brrito(t, instance, "doctor")), "\n"))
	})
}
