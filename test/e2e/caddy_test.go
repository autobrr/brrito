//go:build e2e

package e2e

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	caddyUnit     = "brrito-caddy.service"
	caddyUnitFile = "/etc/systemd/system/" + caddyUnit
	caddyfile     = "/etc/caddy/Caddyfile"
	caddyLogin    = "/etc/caddy/brrito/login"
	caddyRoutes   = "/etc/caddy/brrito/routes"
	caddyHome     = "/var/lib/caddy"
	caddySocket   = "/run/brrito-caddy/admin.sock"
)

// caddyPID returns the main process of Caddy, which a reload keeps and a
// restart changes.
func caddyPID(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	return sh(t, instance, "systemctl show --property MainPID --value "+caddyUnit)
}

// TestCaddy installs Caddy from its release, once for the machine and with
// no owner, as a user brrito makes for it. It serves autobrr behind its login,
// refuses a second proxy beside it and a config it cannot read, and goes
// again: a remove keeps its user and its data, and a purge takes both.
func TestCaddy(t *testing.T) {
	uses(t, "caddy", "autobrr", "nginx")
	t.Parallel()

	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	const liveness = "/autobrr/api/healthz/liveness"

	autobrrRoute := behindCaddy.route("autobrr")

	step(t, "dry_run", func(t *testing.T) {
		dry := brrito(t, instance, "install", "caddy", "--dry-run")

		assert.IsIncreasing(t, order(t, dry,
			"create user caddy\n",
			"create dir "+caddyHome+"\n",
			"create artifact ",
			"create dir "+caddyRoutes+"\n",
			"create proxy_file "+caddyLogin+"\n",
			"create proxy_file "+caddyfile+"\n",
			"create unit "+caddyUnit+"\n",
		))

		// Caddy gets its certificates itself, so brrito plans none, and
		// nothing that renews one. The ca-certificates package may be in
		// the plan, so it is the resource kind that is looked for.
		assert.NotRegexp(t, `(?m)^\S+ certificate `, dry)
		assert.NotContains(t, dry, "timer")
		assert.NotContains(t, dry, "acme")

		sh(t, instance, "! getent passwd caddy && ! test -e "+caddyHome+" && ! test -e /etc/caddy")
	})

	step(t, "refused", func(t *testing.T) {
		for _, tt := range []struct {
			args    []string
			wantErr string
		}{
			{args: []string{"--owner", owner}, wantErr: "installed once for the machine, and takes no owner"},
			{args: []string{"--name", "caddy2"}, wantErr: "takes no other name"},
			{args: []string{"--set", "port=8080"}, wantErr: "has no input or variant 'port'"},
		} {
			res, err := runBrrito(t, instance, append([]string{"install", "caddy"}, tt.args...)...)
			require.Error(t, err, "%v: %s", tt.args, res.Stdout)
			assert.Equal(t, 2, res.ExitCode, tt.args)
			assert.Contains(t, res.Stderr, tt.wantErr)
		}

		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
	})

	step(t, "install", func(t *testing.T) {
		// sudo names a user, and Caddy still gets no owner.
		out := brritoAs(t, instance, owner, "install", "caddy")
		assert.Regexp(t, `(?m)^caddy \S+ is installed$`, out)
		assert.Contains(t, out, "brrito secret caddy prints its password")

		behindCaddy.assertRuns(t, instance)

		got := status(t, instance, "caddy")
		assert.Empty(t, got.Owner)
		assert.NotEmpty(t, got.Version)

		// It runs as the user brrito made for it, who has no shell and no
		// password, and may still take ports 80 and 443.
		assert.Equal(t, "caddy:"+caddyHome+":/usr/sbin/nologin", sh(t, instance, "getent passwd caddy | cut --delimiter : --fields 1,6,7"))
		assert.Equal(t, "caddy", sh(t, instance, "ps --no-headers --format user --pid "+caddyPID(t, instance)))
		assert.Equal(t, "system", sh(t, instance, "test $(id --user caddy) -lt 1000 && echo system"))
		assert.Equal(t, "750 caddy caddy", sh(t, instance, "stat --format '%a %U %G' "+caddyHome))

		unit := sh(t, instance, "cat "+caddyUnitFile)
		assert.Contains(t, unit, "User=caddy\n")
		assert.Contains(t, unit, "AmbientCapabilities=CAP_NET_BIND_SERVICE\n")
		assert.Contains(t, unit, "CapabilityBoundingSet=CAP_NET_BIND_SERVICE\n")
		assert.Contains(t, unit, "NoNewPrivileges=yes\n")
		assert.Contains(t, unit, "Type=notify\n")

		// The capability to take a low port is the one it holds, and all it
		// can ever get.
		assert.Equal(t, "0000000000000400 0000000000000400 0000000000000400", sh(t, instance,
			"awk '/^(CapEff|CapBnd|CapAmb):/ { printf \"%s%s\", sep, $2; sep = \" \" }' /proc/"+caddyPID(t, instance)+"/status"))

		// An Incus container's systemd gives every service a drop-in that
		// turns NoNewPrivileges off, since its sandboxing does not work in
		// an unprivileged container. Where none does, the kernel holds Caddy
		// to it. Where one does, the bounding set above still keeps Caddy to
		// the one capability.
		noNewPrivs := sh(t, instance, "awk '/^NoNewPrivs:/ { print $2 }' /proc/"+caddyPID(t, instance)+"/status")
		if overrides := sh(t, instance, "grep --files-with-matches '^NoNewPrivileges=no' $(systemctl show --property DropInPaths --value "+caddyUnit+") /dev/null || true"); overrides != "" {
			t.Logf("NoNewPrivs of caddy is %s, since %s turns it off", noNewPrivs, overrides)
		} else {
			assert.Equal(t, "yes", sh(t, instance, "systemctl show --property NoNewPrivileges --value "+caddyUnit))
			assert.Equal(t, "1", noNewPrivs)
		}

		// brrito's server answers on port 80, and has no route to serve yet.
		code, server := nginxGet(t, instance, "/")
		assert.Equal(t, 404, code)
		assert.Equal(t, "Caddy", server)

		// Its admin API is a socket only Caddy and root reach. Nothing
		// listens for it on a port, and nothing on 443 with no domain.
		assert.Equal(t, "caddy caddy", sh(t, instance, "stat --format '%U %G' "+caddySocket))
		assert.Equal(t, "750", sh(t, instance, "stat --format '%a' /run/brrito-caddy"))

		for _, addr := range listening(t, instance) {
			assert.False(t, strings.HasSuffix(addr, ":2019") || strings.HasSuffix(addr, ":443"), addr)
		}

		// The hash is root's, and Caddy reads it.
		assert.Equal(t, "640 root caddy", sh(t, instance, "stat --format '%a %U %G' "+caddyLogin))
		assert.Regexp(t, `^basic_auth bcrypt brrito \{\n\tbrrito \$2a\$10\$[./A-Za-z0-9]{53}\n\}$`, sh(t, instance, "grep --invert-match '^#' "+caddyLogin+" | sed '/^$/d'"))
		assert.NotContains(t, sh(t, instance, "cat "+caddyLogin), behindCaddy.password(t, instance))

		// Its entry in brrito.toml names no owner.
		desired := sh(t, instance, "cat "+desiredPath)
		assert.Contains(t, desired, "recipe = 'caddy'")
		assert.NotContains(t, desired, "owner =")

		assert.Regexp(t, `(?m)^caddy \S+ is up to date$`, brritoAs(t, instance, owner, "install", "caddy"))
		assert.Regexp(t, `(?m)^caddy \S+ is up to date$`, brrito(t, instance, "apply"))
		assert.Equal(t, "caddy: ok\n", brrito(t, instance, "doctor"))
		assert.Regexp(t, `(?m)^caddy\s+-\s+caddy\s+\S+\s+active$`, brrito(t, instance, "list"))

		// What Caddy logs, the authority's answers among it, is in the
		// journal of its unit.
		assert.Contains(t, brrito(t, instance, "logs", "caddy"), "serving initial configuration")

		// Caddy renews what it got, so brrito has nothing to renew.
		assert.Equal(t, "no certificate is due\n", brrito(t, instance, "renew"))
	})

	step(t, "second_proxy", func(t *testing.T) {
		// A machine has one proxy: the two would take the same ports.
		res, err := runBrrito(t, instance, "install", "nginx")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 2, res.ExitCode)
		assert.Contains(t, res.Stderr, "caddy is the proxy of this machine, and a machine has one: remove caddy before nginx is installed")

		assert.Equal(t, "missing", aptMarks(t, instance, []string{"nginx"})["nginx"])
		assert.Equal(t, []string{"caddy"}, initListed(t, instance))
	})

	step(t, "route", func(t *testing.T) {
		out := brrito(t, instance, "install", "autobrr", "--owner", owner)
		assert.Contains(t, out, "create proxy_file "+autobrrRoute+"\n")
		assert.Contains(t, out, "autobrr is served at /autobrr/\n")
		assert.Contains(t, sh(t, instance, "cat "+autobrrUnitFile), `Environment="AUTOBRR__BASE_URL=/autobrr/"`)

		password := behindCaddy.password(t, instance)

		assertBehindLogin(t, instance, routeGet, password, "autobrr")

		code, page := routeGet(t, instance, "/autobrr/", "brrito", password)
		assert.Equal(t, 200, code)
		assert.Contains(t, page, `/autobrr\/`)

		// The path without its slash is sent on to the one with it, behind
		// the login as the rest.
		code, _ = routeGet(t, instance, "/autobrr", "", "")
		assert.Equal(t, 401, code)

		code, _ = routeGet(t, instance, "/autobrr", "brrito", password)
		assert.Equal(t, 301, code)

		// A path that starts as the route and leads out of it is no part
		// of the route, and autobrr is not asked for it.
		code, _ = routeGet(t, instance, "/autobrr/../other/", "brrito", password)
		assert.Equal(t, 404, code)

		assert.Equal(t, "caddy: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))
	})

	step(t, "login", func(t *testing.T) {
		password := behindCaddy.password(t, instance)
		pid := caddyPID(t, instance)

		// Another user keeps the password, and Caddy reads the login
		// without starting over.
		brrito(t, instance, "install", "caddy", "--set", "user="+owner)
		assert.Equal(t, password, behindCaddy.password(t, instance))
		assert.Equal(t, pid, caddyPID(t, instance))

		routeSettled(t, instance, func(t *testing.T, instance *incus.Instance, path, _, _ string) (int, string) {
			return routeGet(t, instance, path, owner, password)
		}, liveness, 200)

		code, _ := routeGet(t, instance, liveness, "brrito", password)
		assert.Equal(t, 401, code)

		// One instance turns the login off.
		brrito(t, instance, "install", "autobrr", "--owner", owner, "--set", "basic_auth=false")
		routeSettled(t, instance, routeGet, liveness, 200)

		brrito(t, instance, "install", "autobrr", "--owner", owner, "--set", "basic_auth=true")
		routeSettled(t, instance, routeGet, liveness, 401)
	})

	step(t, "refused_config", func(t *testing.T) {
		// Caddy reads all of its config or none, so a file beside the
		// routes that it refuses stops a change to a route. brrito takes its
		// own change back, and Caddy goes on serving what it had.
		sh(t, instance, "echo 'not_a_directive' >"+caddyRoutes+"/broken.caddy")

		before := sh(t, instance, "cat "+autobrrRoute)

		res, err := runBrrito(t, instance, "install", "autobrr", "--owner", owner, "--set", "basic_auth=false")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stderr, "caddy refuses its config with "+autobrrRoute)
		assert.Contains(t, res.Stderr, "not_a_directive")

		assert.Equal(t, before, sh(t, instance, "cat "+autobrrRoute))
		assert.NotContains(t, sh(t, instance, "cat "+desiredPath), "basic_auth = false")

		code, _ := routeGet(t, instance, liveness, owner, behindCaddy.password(t, instance))
		assert.Equal(t, 200, code)

		sh(t, instance, "rm "+caddyRoutes+"/broken.caddy")
		assert.Equal(t, "caddy: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))
	})

	step(t, "stopped", func(t *testing.T) {
		sh(t, instance, "systemctl stop "+caddyUnit+" && systemctl disable "+caddyUnit)

		res, err := runBrrito(t, instance, "doctor", "caddy")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stdout, "unit "+caddyUnit+" is changed")

		brrito(t, instance, "repair", "caddy")
		behindCaddy.assertRuns(t, instance)
		routeSettled(t, instance, routeGet, liveness, 401)
	})

	step(t, "remove", func(t *testing.T) {
		// Something Caddy wrote, as it writes its certificates.
		sh(t, instance, "runuser --user caddy -- touch "+caddyHome+"/kept")

		out := brrito(t, instance, "remove", "caddy")
		assert.Contains(t, out, "delete proxy_file "+autobrrRoute+"\n")
		assert.Contains(t, out, "caddy is removed\n")

		// The app is back on its own port.
		assertUp(t, instance, "autobrr")
		assert.NotContains(t, sh(t, instance, "cat "+autobrrUnitFile), "AUTOBRR__BASE_URL")

		assert.False(t, slices.ContainsFunc(listening(t, instance), func(addr string) bool {
			return strings.HasSuffix(addr, ":80")
		}), "nothing listens on port 80")
		sh(t, instance, "! test -e "+caddyUnitFile+" && ! test -e "+caddyfile+" && ! test -e "+caddyLogin)

		// Its data stays for the next install, and with it the user the
		// files belong to.
		assert.Equal(t, "caddy caddy", sh(t, instance, "stat --format '%U %G' "+caddyHome+"/kept"))
		sh(t, instance, "getent passwd caddy")

		assert.Equal(t, []string{"autobrr"}, initListed(t, instance))
		assert.NotContains(t, sh(t, instance, "cat "+desiredPath), "caddy")
	})

	step(t, "install_again", func(t *testing.T) {
		out := brrito(t, instance, "install", "caddy")
		assert.NotContains(t, out, "create user caddy\n", "the user is still there")
		assert.Contains(t, out, "brrito apply routes autobrr through caddy\n")

		assert.Contains(t, brrito(t, instance, "apply"), "autobrr is served at /autobrr/\n")
		assertBehindLogin(t, instance, routeGet, behindCaddy.password(t, instance), "autobrr")

		sh(t, instance, "test -e "+caddyHome+"/kept")
	})

	step(t, "purge", func(t *testing.T) {
		out := brrito(t, instance, "remove", "caddy", "--purge")
		assert.Contains(t, out, "caddy is removed\n")

		// A purge takes the data, the config and the user brrito made.
		sh(t, instance, "! test -e "+caddyHome+" && ! test -e /etc/caddy && ! test -e /run/brrito-caddy")
		sh(t, instance, "! getent passwd caddy && ! getent group caddy")
		assert.Empty(t, sh(t, instance, "ls /var/lib/brrito/secrets/@machine 2>/dev/null; true"))

		assertUp(t, instance, "autobrr")
		assert.Equal(t, owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))
	})

	step(t, "a_user_from_before", func(t *testing.T) {
		// A caddy user the admin made is theirs: brrito runs Caddy as it,
		// and a purge leaves it.
		sh(t, instance, "useradd --system --user-group --home-dir "+caddyHome+" --no-create-home --shell /usr/sbin/nologin caddy")

		out := brrito(t, instance, "install", "caddy")
		assert.NotContains(t, out, "create user caddy\n")
		behindCaddy.assertRuns(t, instance)

		brrito(t, instance, "remove", "caddy", "--purge")
		sh(t, instance, "getent passwd caddy && ! test -e "+caddyHome)
	})
}

// caddySerial returns the serial number of the certificate Caddy serves, or
// nothing while it serves none.
func caddySerial(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	return sh(t, instance, "echo | openssl s_client -connect "+tlsDomain+":443 -servername "+tlsDomain+" 2>/dev/null | openssl x509 -noout -serial 2>/dev/null; true")
}

// TestCaddyTLS serves autobrr over https: Caddy is given a domain, gets a
// certificate for it itself from an authority that asks the machine for the
// proof, serves with it on port 443 and sends port 80 there. brrito keeps no
// certificate and renews none. The domain goes and comes back, the
// certificate stays through a remove, and a purge leaves nothing.
func TestCaddyTLS(t *testing.T) {
	uses(t, "caddy", "autobrr")
	t.Parallel()

	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)
	sh(t, instance, tlsSetup)

	const (
		liveness = "/autobrr/api/healthz/liveness"
		// Caddy keeps what it gets under its home.
		certificates = caddyHome + "/.local/share/caddy/certificates"
	)

	brrito(t, instance, "install", "autobrr", "--owner", owner)

	var login, serial string

	step(t, "http_alone", func(t *testing.T) {
		brrito(t, instance, "install", "caddy")
		brrito(t, instance, "apply")

		login = "--user brrito:" + behindCaddy.password(t, instance) + " "

		tlsSettled(t, instance, login+"http://"+tlsDomain+liveness, "200")
		assert.Equal(t, "000", tlsCode(t, instance, "--insecure https://"+tlsDomain+"/"), "nothing listens on port 443")
	})

	step(t, "refused", func(t *testing.T) {
		for _, tt := range []struct {
			set     string
			wantErr string
		}{
			{set: "domain=1.2.3.4", wantErr: "invalid domain '1.2.3.4'"},
			{set: "domain=*." + tlsDomain, wantErr: "invalid domain '*." + tlsDomain + "'"},
			{set: "email=not an address", wantErr: "invalid email"},
		} {
			res, err := runBrrito(t, instance, "install", "caddy", "--set", tt.set, "--set", tlsAuthority)
			require.Error(t, err, "%s: %s", tt.set, res.Stdout)
			assert.Equal(t, 2, res.ExitCode, tt.set)
			assert.Contains(t, res.Stderr, tt.wantErr)
		}
	})

	step(t, "domain", func(t *testing.T) {
		out := brrito(t, instance, "install", "caddy", "--set", "domain="+tlsDomain, "--set", tlsAuthority, "--set", "email=admin@"+tlsDomain)
		assert.Contains(t, out, "update proxy_file "+caddyfile+"\n")
		assert.NotContains(t, out, "certificate")

		config := sh(t, instance, "cat "+caddyfile)
		assert.Contains(t, config, "\temail admin@"+tlsDomain+"\n")
		assert.Contains(t, config, "\tacme_ca https://localhost:14000/dir\n")

		// Caddy asks for the certificate once it has read the config, so
		// https comes a moment after brrito is done. The certificate is for
		// the name and leads up to the authority's root, which is none the
		// machine trusts on its own.
		tlsSettled(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness, "200")
		assert.Equal(t, "000", tlsCode(t, instance, login+"https://"+tlsDomain+liveness))
		assert.Equal(t, "401", tlsCode(t, instance, "--cacert "+tlsRoot+" https://"+tlsDomain+liveness), "the login is in front of https too")

		// Port 80 sends every request on under the name, whatever name it
		// was asked by.
		assert.Equal(t, "301 https://"+tlsDomain+"/autobrr/x?y=1",
			sh(t, instance, "curl --silent --output /dev/null --write-out '%{http_code} %{redirect_url}' 'http://"+tlsDomain+"/autobrr/x?y=1'"))
		assert.Equal(t, "https://"+tlsDomain+"/autobrr/",
			sh(t, instance, "curl --silent --output /dev/null --write-out '%{redirect_url}' http://127.0.0.1/autobrr/"))

		// The certificate and its key are Caddy's, under its home, and
		// brrito keeps none of its own and no timer to renew one.
		assert.Equal(t, "600 caddy", sh(t, instance, "stat --format '%a %U' $(find "+certificates+" -name '"+tlsDomain+".key')"))
		sh(t, instance, "test ! -e /var/lib/brrito/certificates && test ! -e /var/lib/brrito/acme && test ! -e /etc/systemd/system/brrito-renew.timer")
		assert.Equal(t, "no certificate is due\n", brrito(t, instance, "renew"))

		// TLS 1.1 is off. The client is told to allow it, or it would
		// refuse on its own.
		assert.Equal(t, "refused", sh(t, instance, "echo | openssl s_client -connect "+tlsDomain+":443 -tls1_1 -cipher DEFAULT@SECLEVEL=0 2>&1 | grep --quiet 'Cipher is (NONE)\\|alert\\|no protocols' && echo refused"))
		assert.Equal(t, "taken", sh(t, instance, "echo | openssl s_client -connect "+tlsDomain+":443 -tls1_2 2>&1 | grep --quiet 'Protocol.*TLSv1.2' && echo taken"))

		assert.Equal(t, tlsDomain, status(t, instance, "caddy").Inputs["domain"])
		assert.Contains(t, sh(t, instance, "cat "+desiredPath), "domain = '"+tlsDomain+"'")

		assert.Regexp(t, `(?m)^caddy \S+ is up to date$`, brrito(t, instance, "apply"))
		assert.Equal(t, "caddy: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))

		serial = caddySerial(t, instance)
		require.NotEmpty(t, serial)
	})

	step(t, "redirect_off", func(t *testing.T) {
		brrito(t, instance, "install", "caddy", "--set", "https_redirect=false")

		tlsSettled(t, instance, login+"http://"+tlsDomain+liveness, "200")
		assert.Equal(t, "200", tlsCode(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness))
	})

	step(t, "domain_off_and_on", func(t *testing.T) {
		// Without the domain https goes, and the certificate stays.
		brrito(t, instance, "install", "caddy", "--set", "domain=", "--set", "https_redirect=true")

		tlsSettled(t, instance, "--insecure https://"+tlsDomain+"/", "000")
		assert.Equal(t, "200", tlsCode(t, instance, login+"http://"+tlsDomain+liveness))
		assert.Equal(t, "caddy: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))

		// It has its time ahead of it, so the domain comes back with an
		// authority that is down, and Caddy serves the one it had.
		sh(t, instance, "systemctl stop pebble")

		brrito(t, instance, "install", "caddy", "--set", "domain="+tlsDomain)
		tlsSettled(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness, "200")
		assert.Equal(t, "301", tlsCode(t, instance, "http://"+tlsDomain+liveness))
		assert.Equal(t, serial, caddySerial(t, instance))
	})

	step(t, "removed", func(t *testing.T) {
		// A remove keeps what Caddy got for the next install, and puts the
		// app back on its own port.
		assert.Contains(t, brrito(t, instance, "remove", "caddy"), "caddy is removed\n")
		assertUp(t, instance, "autobrr")
		sh(t, instance, "test -n \"$(find "+certificates+" -name '"+tlsDomain+".crt')\"")

		// The authority is still down, and the next install serves the
		// certificate from before.
		brrito(t, instance, "install", "caddy", "--set", "domain="+tlsDomain, "--set", tlsAuthority)
		brrito(t, instance, "apply")

		login = "--user brrito:" + behindCaddy.password(t, instance) + " "

		tlsSettled(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness, "200")
		assert.Equal(t, serial, caddySerial(t, instance))

		// A purge takes it.
		assert.Contains(t, brrito(t, instance, "remove", "caddy", "--purge"), "caddy is removed\n")
		sh(t, instance, "! test -e "+caddyHome+" && ! test -e /etc/caddy && ! getent passwd caddy")
		assertUp(t, instance, "autobrr")
	})
}

// switchConfig is a brrito.toml with every app that has a route, behind the
// proxy named.
func switchConfig(proxy string) string {
	// The file is the fresh machine's but for the domain: the apps are
	// served on port 80, so no certificate authority is needed.
	config, _, _ := strings.Cut(freshConfig(proxy), "set    = { domain")

	return config
}

// TestSwitchProxy takes a machine with every app behind nginx to Caddy, with
// nothing but the name of the proxy changed in brrito.toml: one apply removes
// nginx, installs Caddy and gives each app its route there. The routes, the
// base URLs and the API keys then work as they did, behind the login of
// Caddy. The same change back takes the machine to nginx again.
func TestSwitchProxy(t *testing.T) {
	uses(t, "nginx", "caddy", "qbittorrent", "sonarr", "radarr", "prowlarr", "qui", "autobrr")
	t.Parallel()

	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	apps := []string{"qbittorrent", "sonarr", "radarr", "prowlarr", "qui", "autobrr"}

	write := func(t *testing.T, proxy string) {
		t.Helper()

		sh(t, instance, "cat >/root/brrito.toml <<'EOF'\n"+switchConfig(proxy)+"EOF")
	}

	var nginxPassword string

	step(t, "nginx", func(t *testing.T) {
		write(t, "nginx")
		unattended(t, instance, "apply", "--config", "/root/brrito.toml")

		nginxPassword = behindNginx.password(t, instance)
		assertBehindLogin(t, instance, routeGet, nginxPassword, apps...)
	})

	step(t, "dry_run", func(t *testing.T) {
		write(t, "caddy")

		dry := brrito(t, instance, "apply", "--config", "/root/brrito.toml", "--dry-run")

		assert.Contains(t, dry, "create user caddy\n")
		assert.Contains(t, dry, "remove nginx\n")

		for _, name := range apps {
			assert.Contains(t, dry, "create proxy_file "+behindCaddy.route(name)+"\n")
			assert.Contains(t, dry, "delete proxy_file "+behindNginx.route(name)+"\n")
		}

		// Nothing was changed.
		behindNginx.assertRuns(t, instance)
		assertBehindLogin(t, instance, routeGet, nginxPassword, apps...)
	})

	step(t, "caddy", func(t *testing.T) {
		out := unattended(t, instance, "apply", "--config", "/root/brrito.toml")

		// nginx goes first: the two take the same port.
		removed := strings.Index(out, "nginx is removed\n")
		installed := regexp.MustCompile(`(?m)^caddy \S+ is installed$`).FindStringIndex(out)

		require.GreaterOrEqual(t, removed, 0, out)
		require.NotNil(t, installed, out)
		assert.Less(t, removed, installed[0])

		for _, name := range apps {
			assert.Contains(t, out, name+" is served at /"+name+"/\n")
		}

		behindCaddy.assertRuns(t, instance)
		assert.Equal(t, "inactive disabled", sh(t, instance, "echo $(systemctl is-active "+nginxUnit+") $(systemctl is-enabled "+nginxUnit+")"))

		_, server := nginxGet(t, instance, "/")
		assert.Equal(t, "Caddy", server)

		// The login is Caddy's own, with a password of its own.
		password := behindCaddy.password(t, instance)
		assert.NotEqual(t, nginxPassword, password)

		assertBehindLogin(t, instance, routeGet, password, apps...)
		assertBaseURLs(t, instance, routeGet, password)
		assertAPIKeys(t, instance, routeGet, password)

		code, _ := routeGet(t, instance, "/autobrr"+routePages["autobrr"], "brrito", nginxPassword)
		assert.Equal(t, 401, code, "the password of nginx")

		// The routes of nginx are gone with it.
		assert.Empty(t, sh(t, instance, "ls "+behindNginx.routes+" 2>/dev/null; true"))
		assert.Equal(t, desiredOf(switchConfig("caddy")), desiredOf(sh(t, instance, "cat "+desiredPath)))

		sound := append(make([]string, 0, len(apps)+1), "caddy: ok")
		for _, name := range apps {
			sound = append(sound, owner+"/"+name+": ok")
		}

		assert.ElementsMatch(t, sound, strings.Split(strings.TrimSpace(brrito(t, instance, "doctor")), "\n"))

		// The same apply again changes nothing.
		again := unattended(t, instance, "apply", "--config", "/root/brrito.toml")
		assert.NotContains(t, again, "is installed")
		assert.NotContains(t, again, "is removed")
	})

	step(t, "nginx_again", func(t *testing.T) {
		write(t, "nginx")

		out := unattended(t, instance, "apply", "--config", "/root/brrito.toml")
		// Caddy goes first, as nginx did.
		removed := strings.Index(out, "caddy is removed\n")
		require.GreaterOrEqual(t, removed, 0, out)
		assert.Less(t, removed, strings.Index(out, "nginx is installed\n"), out)

		behindNginx.assertRuns(t, instance)

		// The remove kept the password of nginx, as it keeps any secret.
		assert.Equal(t, nginxPassword, behindNginx.password(t, instance))
		assertBehindLogin(t, instance, routeGet, nginxPassword, apps...)

		// What Caddy had stays for a purge, as after any remove.
		sh(t, instance, "test -d "+caddyHome+" && getent passwd caddy")
	})
}

// desiredOf returns the recipes a brrito.toml names, in its order.
func desiredOf(config string) []string {
	matches := regexp.MustCompile(`(?m)^recipe\s*=\s*['"]([a-z]+)['"]`).FindAllStringSubmatch(config, -1)
	recipes := make([]string, 0, len(matches))

	for _, match := range matches {
		recipes = append(recipes, match[1])
	}

	slices.Sort(recipes)

	return recipes
}

// order returns where each part first is in out, and fails the test for one
// that is missing.
func order(t *testing.T, out string, parts ...string) []int {
	t.Helper()

	at := make([]int, 0, len(parts))

	for _, part := range parts {
		n := strings.Index(out, part)
		require.GreaterOrEqual(t, n, 0, "%q is not in:\n%s", part, out)

		at = append(at, n)
	}

	return at
}
