//go:build e2e

package e2e

import (
	"cmp"
	"encoding/base64"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	transmissionConfig   = ownerHome + "/.config/transmission"
	transmissionSettings = transmissionConfig + "/settings.json"
	transmissionUnit     = "brrito-transmission.service"
	transmissionPort     = "9091"
	transmissionLink     = "/var/lib/brrito/instances/" + owner + "/transmission/current"

	// transmissionSession is the header Transmission hands out with a 409
	// and wants back on every call of its RPC.
	transmissionSession = "X-Transmission-Session-Id"
)

// transmissionAsk sends one request to port on loopback and returns the
// status code, the headers by their names in lower case, and the body. The
// request names host as its Host, has a Basic login when user is not empty,
// and a body when body is not empty. bash speaks the HTTP, so the image
// needs no curl. A password from brrito is letters and digits, and the
// header carries it as base64 either way. body may hold no single quote.
func transmissionAsk(t *testing.T, instance *incus.Instance, port, host, path, user, password, session, body string) (int, map[string]string, string) {
	t.Helper()

	method := "GET"
	if body != "" {
		method = "POST"
	}

	header := ""
	if user != "" {
		header += `Authorization: Basic ` + base64.StdEncoding.EncodeToString([]byte(user+":"+password)) + `\r\n`
	}

	if session != "" {
		header += transmissionSession + `: ` + session + `\r\n`
	}

	out := sh(t, instance, `
for try in $(seq 50); do
  if exec 3<>/dev/tcp/127.0.0.1/`+port+`; then break; fi 2>/dev/null
  sleep 0.1
done
printf '%s %s HTTP/1.0\r\nHost: %s\r\n%bContent-Length: %s\r\n\r\n%s' '`+method+`' '`+path+`' '`+host+`' '`+header+`' '`+strconv.Itoa(len(body))+`' '`+body+`' >&3
tr -d '\r' <&3
`)

	head, respBody, _ := strings.Cut(out, "\n\n")
	statusLine, lines, _ := strings.Cut(head, "\n")

	fields := strings.Fields(statusLine)
	require.GreaterOrEqual(t, len(fields), 2, "no status line from port %s: %s", port, out)

	code, err := strconv.Atoi(fields[1])
	require.NoError(t, err, statusLine)

	headers := make(map[string]string)

	for line := range strings.Lines(lines) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
		headers[strings.ToLower(name)] = value
	}

	return code, headers, respBody
}

// transmissionRPC calls a method of Transmission's RPC under base on port,
// the way a client does: the first call gets a 409 with the session, and
// the second carries it. It returns the status code and the body of the
// last answer it got.
func transmissionRPC(t *testing.T, instance *incus.Instance, port, host, base, user, password, method string) (int, string) {
	t.Helper()

	call := `{"method":"` + method + `"}`

	code, headers, body := transmissionAsk(t, instance, port, host, base+"rpc", user, password, "", call)
	if code != 409 {
		return code, body
	}

	session := headers[strings.ToLower(transmissionSession)]
	require.NotEmpty(t, session, "a 409 with no session: %s", body)

	code, _, body = transmissionAsk(t, instance, port, host, base+"rpc", user, password, session, call)

	return code, body
}

// rpcPassword returns the password brrito keeps for an instance's login.
func rpcPassword(t *testing.T, instance *incus.Instance, name string) string {
	t.Helper()

	out := brrito(t, instance, "secret", name, "rpc_password")
	require.Regexp(t, `^[A-Z2-7]{26}\n$`, out)

	return strings.TrimSpace(out)
}

// transmissionSaved waits until Transmission has written its settings back,
// which it does as it starts: the file then has every setting, and the hash
// of the password in place of the password.
func transmissionSaved(t *testing.T, instance *incus.Instance) {
	t.Helper()

	sh(t, instance, `
for _ in $(seq 300); do
	grep -qsF '"rpc-password": "{' `+transmissionSettings+` && exit 0
	sleep 0.1
done

echo "Transmission never saved its settings to `+transmissionSettings+`" >&2
exit 1
`)
}

// besideApt leaves out of a list of the machine's paths what the packages
// of a build put there and a remove leaves to apt: the alternatives and
// configuration of a toolchain in /etc, the directory Python makes for the
// machine's own modules, and the one fontconfig, which nginx brings on
// Ubuntu 22.04, makes for the machine's own fonts. What brrito writes into
// /etc is checked on its own.
func besideApt(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		if strings.HasPrefix(name, "/usr/local/lib/python") || strings.HasPrefix(name, "/usr/local/share/fonts") {
			return true
		}

		return strings.HasPrefix(name, "/etc/") && !strings.HasPrefix(name, "/etc/brrito") && !strings.HasPrefix(name, "/etc/systemd/system")
	})
}

// transmissionInstalled checks an instance of Transmission that was just
// installed at version and returns its status: its login, the program that
// runs, what it listens on, and its settings. Whatever the source, these
// are the same.
func transmissionInstalled(t *testing.T, instance *incus.Instance, version string) instanceStatus {
	t.Helper()

	password := rpcPassword(t, instance, "transmission")

	transmissionSaved(t, instance)
	assertUp(t, instance, "transmission")
	runsAs(t, instance, "transmission-daemon", owner)

	got := status(t, instance, "transmission")
	assert.Equal(t, version, got.Version)
	assert.Equal(t, transmissionPort, got.Inputs["rpc_port"])
	// The app's own login is the one in front of its route, so the
	// instance has no setting for the proxy's.
	assert.NotContains(t, got.Inputs, recipe.SetBasicAuth)

	// The program that runs is the one of the version asked for.
	assert.Contains(t, sh(t, instance, `"$(readlink /proc/$(systemctl show `+transmissionUnit+` --value --property=MainPID)/exe)" --version 2>&1`), "transmission-daemon "+version+" ")

	// The RPC and the web UI listen on loopback alone. The peer port is
	// on every address, where peers reach it.
	peer := got.Inputs["peer_port"]
	require.NotEmpty(t, peer)

	var rpc, peers []string

	for _, addr := range listening(t, instance) {
		switch _, port, err := net.SplitHostPort(addr); {
		case err != nil:
		case port == transmissionPort:
			rpc = append(rpc, addr)
		case port == peer:
			peers = append(peers, addr)
		}
	}

	assert.Equal(t, []string{"127.0.0.1:" + transmissionPort}, rpc)
	assert.Contains(t, peers, "0.0.0.0:"+peer)

	// The settings hold the login, and are the owner's alone to reach.
	// Transmission wrote the file back with the hash of the password.
	assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+transmissionConfig))
	assert.Equal(t, owner, sh(t, instance, "stat --format='%U' "+transmissionSettings))
	assert.Equal(t, "0", sh(t, instance, "grep --count --fixed-strings '"+password+"' "+transmissionSettings+" || true"))
	assert.Equal(t, "1", sh(t, instance, `grep --count --fixed-strings '"rpc-url": "/transmission/"' `+transmissionSettings))
	assert.Equal(t, "1", sh(t, instance, `grep --count --fixed-strings '"download-dir": "`+transmissionConfig+`/downloads"' `+transmissionSettings))
	assert.Equal(t, "1", sh(t, instance, `grep --count --fixed-strings '"port-forwarding-enabled": false' `+transmissionSettings))
	assert.Equal(t, "root 600", sh(t, instance, "stat --format='%U %a' /var/lib/brrito/secrets/"+owner+"/transmission.json"))

	// The web UI is served from the store, beside the program.
	code, _, body := transmissionAsk(t, instance, transmissionPort, "127.0.0.1:"+transmissionPort, "/transmission/web/", owner, password, "", "")
	assert.Equal(t, 200, code)
	assert.Contains(t, body, "transmission-app.js")

	return got
}

// TestTransmission takes Transmission from the builds repo's download
// through what every app's test has: the install, its login and what it
// listens on, a route, a restart, an upgrade from the version before, and a
// remove that leaves nothing. The download is static programs and the web
// UI, which install in a system container of every release, where the host
// builder refuses and Debian 12 and Ubuntu 22.04 have no container builder.
// There is no image, and TestTransmissionBuild compiles it.
func TestTransmission(t *testing.T) {
	uses(t, "transmission", "nginx")
	t.Parallel()

	instance := prebuilt.machine(t)

	r := shipped(t, "transmission")
	release := sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`)

	// The download is what an install takes, with no --source.
	require.Equal(t, recipe.SourcePrebuilt, r.Source.Default)

	newest, previous, ok := pins(r, prebuilt)
	require.True(t, ok, "the lock has two versions with a download")

	// The older version first, so there is one to upgrade to.
	first := previous

	before := files(t, instance)

	step(t, "install", func(t *testing.T) {
		out := brrito(t, instance, "install", "transmission", "--owner", owner, "--version", first)

		assert.Contains(t, out, owner+"/transmission "+first+" is installed\n")
		assert.Contains(t, out, "brrito secret transmission prints its rpc_password\n")
		// The download compiles nothing.
		assert.NotContains(t, out, "builder")
		assert.NotContains(t, out, rpcPassword(t, instance, "transmission"))

		got := transmissionInstalled(t, instance, first)
		assert.Equal(t, string(prebuilt), got.Source)
		assert.NotContains(t, got.Inputs, recipe.SetBuilder)

		// Static programs, which need nothing of the release.
		for _, bin := range r.Source.Prebuilt.Bins {
			assert.Contains(t, sh(t, instance, "ldd "+transmissionLink+"/"+bin+" 2>&1 || true"), "statically linked", bin)
		}

		assert.Contains(t, brrito(t, instance, "install", "transmission", "--owner", owner, "--version", first), "is up to date")
		brrito(t, instance, "doctor")
	})

	password := rpcPassword(t, instance, "transmission")

	step(t, "login", func(t *testing.T) {
		const host = "127.0.0.1:" + transmissionPort

		// Nothing answers without the login: the web UI, the RPC, or the
		// redirect that would say where they are.
		for _, path := range []string{"/", "/transmission/web/", "/transmission/rpc"} {
			code, headers, _ := transmissionAsk(t, instance, transmissionPort, host, path, "", "", "", "")
			assert.Equal(t, 401, code, path)
			assert.Equal(t, `Basic realm="Transmission"`, headers["www-authenticate"], path)
		}

		code, _, _ := transmissionAsk(t, instance, transmissionPort, host, "/transmission/web/", owner, password[1:], "", "")
		assert.Equal(t, 401, code)

		code, _ = transmissionRPC(t, instance, transmissionPort, host, "/transmission/", "", "", "session-get")
		assert.Equal(t, 401, code)

		// With it, the root leads to the web UI under the instance's name,
		// which is served from the store, and the RPC answers beside it.
		code, headers, _ := transmissionAsk(t, instance, transmissionPort, host, "/", owner, password, "", "")
		assert.Equal(t, 301, code)
		assert.Equal(t, "/transmission/web/", headers["location"])

		code, _, body := transmissionAsk(t, instance, transmissionPort, host, "/transmission/web/", owner, password, "", "")
		assert.Equal(t, 200, code)
		assert.Contains(t, body, "transmission-app.js")

		code, body = transmissionRPC(t, instance, transmissionPort, host, "/transmission/", owner, password, "session-get")
		assert.Equal(t, 200, code, body)
		assert.Contains(t, body, `"version":"`+first+" ")
		assert.Contains(t, body, `"download-dir":"`+transmissionConfig+`/downloads"`)

		// The program that talks to it is beside it, for the owner. It
		// takes the instance's path as a URL with no slash at its end, and
		// asks the default one for anything else.
		assert.Contains(t, sh(t, instance, "runuser -u "+owner+" -- "+transmissionLink+"/bin/transmission-remote http://"+host+"/transmission --auth "+owner+":"+password+" --session-info"), "Daemon version: "+first+" ")
	})

	step(t, "route", func(t *testing.T) {
		brrito(t, instance, "install", "nginx")
		assert.Contains(t, brrito(t, instance, "apply"), "transmission")

		route := behindNginx.route("transmission")

		// The route has no login of nginx: Transmission asks for its own,
		// and gets the header a browser sends.
		assert.Equal(t, "0", sh(t, instance, "grep --count 'auth_basic\\|Authorization' "+route+" || true"))

		// The app was told nothing new, and was not restarted for it.
		assert.Equal(t, "1", sh(t, instance, `grep --count --fixed-strings '"rpc-url": "/transmission/"' `+transmissionSettings))

		code, body := routeGet(t, instance, "/transmission/web/", "", "")
		assert.Equal(t, 401, code, body)

		// The login of nginx is no login of Transmission's.
		code, body = routeGet(t, instance, "/transmission/web/", "brrito", proxyPassword(t, instance))
		assert.Equal(t, 401, code, body)

		code, body = routeGet(t, instance, "/transmission/web/", owner, password)
		assert.Equal(t, 200, code, body)
		assert.Contains(t, body, "transmission-app.js")

		// A browser that came by a name and another port, as through a
		// tunnel, is answered too: with a login Transmission takes any Host.
		code, body = routeGetAs(t, instance, "box.example.com:8443", "/transmission/web/", owner, password)
		assert.Equal(t, 200, code, body)

		code, body = transmissionRPC(t, instance, "80", "box.example.com:8443", "/transmission/", owner, password, "session-get")
		assert.Equal(t, 200, code, body)
		assert.Contains(t, body, `"version":"`+first+" ")

		res, err := runBrrito(t, instance, "install", "transmission", "--owner", owner, "--set", recipe.SetBasicAuth+"=true")
		require.Error(t, err, "stdout: %s", res.Stdout)
		assert.Contains(t, res.Stderr, "transmission asks for a login of its own")

		brrito(t, instance, "doctor")
	})

	step(t, "restart", func(t *testing.T) {
		// A setting made in the app is in the file Transmission writes when
		// it stops, which brrito leaves alone. The login is not the file's
		// to turn off, and neither is where the RPC listens.
		sh(t, instance, "systemctl stop "+transmissionUnit+` && sed --in-place \
	-e 's/"speed-limit-up": [0-9]*/"speed-limit-up": 4242/' \
	-e 's/"rpc-authentication-required": true/"rpc-authentication-required": false/' \
	-e 's/"rpc-bind-address": "127.0.0.1"/"rpc-bind-address": "0.0.0.0"/' `+transmissionSettings)
		assert.Equal(t, "2", sh(t, instance, `grep --count --fixed-strings -e '"rpc-authentication-required": false' -e '"rpc-bind-address": "0.0.0.0"' `+transmissionSettings))

		run := sh(t, instance, "systemctl show "+transmissionUnit+" --value --property=InvocationID")

		assert.Contains(t, brrito(t, instance, "restart", "transmission"), "transmission")
		assertUp(t, instance, "transmission")
		assert.NotEqual(t, run, sh(t, instance, "systemctl show "+transmissionUnit+" --value --property=InvocationID"))

		code, body := transmissionRPC(t, instance, transmissionPort, "127.0.0.1:"+transmissionPort, "/transmission/", owner, password, "session-get")
		assert.Equal(t, 200, code, body)
		assert.Contains(t, body, `"speed-limit-up":4242`)

		code, _, _ = transmissionAsk(t, instance, transmissionPort, "127.0.0.1:"+transmissionPort, "/transmission/web/", "", "", "", "")
		assert.Equal(t, 401, code)
		assert.NotContains(t, listening(t, instance), "0.0.0.0:"+transmissionPort)
		assert.Equal(t, "2", sh(t, instance, `grep --count --fixed-strings -e '"rpc-authentication-required": true' -e '"rpc-bind-address": "127.0.0.1"' `+transmissionSettings))

		// An apply writes the settings no second time.
		assert.Contains(t, brrito(t, instance, "install", "transmission", "--owner", owner, "--version", first), "is up to date")
		assert.Equal(t, "1", sh(t, instance, "grep --count '\"speed-limit-up\": 4242' "+transmissionSettings))
	})

	step(t, "upgrade", func(t *testing.T) {
		// The version of the install holds the instance until its
		// entry allows a newer one, which changes nothing by itself.
		assert.Contains(t, brrito(t, instance, "install", "transmission", "--owner", owner, "--version", "latest"), "is up to date\n")

		dir := sh(t, instance, "readlink "+transmissionLink)

		start := time.Now()
		out := brrito(t, instance, "upgrade", "transmission")
		t.Logf("%s downloaded %s and upgraded to it in %s", release, newest, time.Since(start).Round(time.Second))

		assert.Contains(t, out, owner+"/transmission is moved from "+previous+" to "+newest+"\n")

		assertUp(t, instance, "transmission")
		assert.Equal(t, newest, status(t, instance, "transmission").Version)
		assert.NotEqual(t, dir, sh(t, instance, "readlink "+transmissionLink))
		// The download it left stays in the store for a move back.
		sh(t, instance, "test -d "+dir)

		// The login and the settings are the ones it had, through the
		// route too.
		code, body := transmissionRPC(t, instance, "80", "localhost", "/transmission/", owner, password, "session-get")
		assert.Equal(t, 200, code, body)
		assert.Contains(t, body, `"version":"`+newest+" ")
		assert.Contains(t, body, `"speed-limit-up":4242`)

		brrito(t, instance, "doctor")
		assert.Contains(t, brrito(t, instance, "upgrade", "transmission"), owner+"/transmission is up to date on "+newest+"\n")
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "nginx")
		assertUp(t, instance, "transmission")

		// Without a purge the settings stay for a later install.
		brrito(t, instance, "remove", "transmission")
		sh(t, instance, "test -e "+transmissionSettings)
		// The kernel keeps 15 characters of a program's name.
		assert.Empty(t, sh(t, instance, "pgrep --exact transmission-da || true"))

		// That install takes them as they are, with the login they hold.
		brrito(t, instance, "install", "transmission", "--owner", owner)
		assertUp(t, instance, "transmission")

		code, body := transmissionRPC(t, instance, transmissionPort, "127.0.0.1:"+transmissionPort, "/transmission/", owner, password, "session-get")
		assert.Equal(t, 200, code, body)
		assert.Contains(t, body, `"speed-limit-up":4242`)

		brrito(t, instance, "remove", "transmission", "--purge")
		sh(t, instance, "! test -e "+transmissionConfig)

		// The password goes with the settings that held its hash.
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/secrets/"+owner+" 2>/dev/null || true"))

		assert.Empty(t, listed(t, instance))
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/instances/"+owner+" 2>/dev/null || true"))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*'"))
		assert.Empty(t, sh(t, instance, "systemctl list-unit-files --no-legend 'brrito-*' 2>&1 || true"))

		// Nothing listens where it did.
		assert.NotContains(t, listening(t, instance), "127.0.0.1:"+transmissionPort)

		assertNoStrays(t, besideApt(before), besideApt(files(t, instance)))
	})
}

// TestTransmissionBuild compiles Transmission on the machine from --source
// build, once, and checks what the build gave: the program of the builder,
// what of the release it links and leaves installed, and that the instance
// runs as one from the download does. TestTransmission takes the download,
// which is the same script's container build, through the rest of the life
// cycle.
//
// BRRITO_E2E_BUILDER names the builder, host unless set. The container
// builder compiles the static programs the same script makes for every
// release.
func TestTransmissionBuild(t *testing.T) {
	uses(t, "transmission", machinePodman)

	// Not parallel: the compile takes the whole runner. The host builder's
	// machine is a VM of four CPUs and 12 GiB, and the container builder
	// compiles on every CPU its machine has.

	builder := cmp.Or(os.Getenv(envBuilder), recipe.BuilderHost)
	require.Contains(t, []string{recipe.BuilderHost, recipe.BuilderContainer}, builder, "%s names no builder", envBuilder)

	instance := buildMachine(t, builder)

	r := shipped(t, "transmission")
	release := sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`)

	if builder == recipe.BuilderContainer {
		if _, reason := quadlet(t, instance); reason != "" {
			t.Skipf("the container build does not run on %s: %s", release, reason)
		}

		brrito(t, instance, "install", machinePodman)
		// Podman 4.9 makes a lock under root's home at its first command,
		// which is none of an install's to leave or to take.
		sh(t, instance, "podman info >/dev/null")
	}

	newest, _, ok := pins(r, built)
	require.True(t, ok, "the lock has two versions with a build")

	before := files(t, instance)
	refused := false

	step(t, "install", func(t *testing.T) {
		start := time.Now()
		res, err := runBrrito(t, instance, "install", "transmission", "--owner", owner, "--source", string(built), "--set", recipe.SetBuilder+"="+builder)

		if strings.Contains(res.Stderr, "does not shut the host builder in") {
			// systemd in this system container leaves part of a unit's
			// sandbox out, so brrito has to refuse, say what builds, and
			// leave no instance. That is all there is to check here.
			require.NotEqual(t, "1", os.Getenv(envVM), "systemd did not isolate the build in a virtual machine: %s", res.Stderr)
			assert.Equal(t, recipe.BuilderHost, builder)
			assert.Equal(t, 1, res.ExitCode)
			assert.Contains(t, res.Stderr, "--set "+recipe.SetBuilder+"="+recipe.BuilderContainer)
			assert.Empty(t, listed(t, instance))

			t.Logf("systemd leaves part of the sandbox out in this container, and the build refused: %s", res.Stderr)

			refused = true

			return
		}

		require.NoError(t, err, "stdout: %s", res.Stdout)
		t.Logf("%s built %s on the %s builder and installed it in %s", release, newest, builder, time.Since(start).Round(time.Second))

		assert.Contains(t, res.Stdout, "on the "+builder+" builder")
		assert.Contains(t, res.Stdout, owner+"/transmission "+newest+" is installed\n")

		got := transmissionInstalled(t, instance, newest)
		assert.Equal(t, string(built), got.Source)
		assert.Equal(t, builder, got.Inputs[recipe.SetBuilder])

		program := transmissionLink + "/bin/transmission-daemon"

		if builder == recipe.BuilderHost {
			// It links the release's curl, which stays as a package of the
			// instance, and what compiled it is left for apt to take.
			assert.Contains(t, sh(t, instance, "ldd "+program), "libcurl.so.4")

			runtime, err := r.Source.Build.Host.RuntimeFor(release)
			require.NoError(t, err)
			require.NotEmpty(t, runtime)

			for name, mark := range aptMarks(t, instance, runtime) {
				assert.Equal(t, "manual", mark, name)
			}

			assert.Equal(t, "auto", aptMarks(t, instance, []string{"libcurl4-openssl-dev"})["libcurl4-openssl-dev"])
		} else {
			// Static programs, which need nothing of the release.
			assert.Contains(t, sh(t, instance, "ldd "+program+" 2>&1 || true"), "statically linked")
			assert.Contains(t, sh(t, instance, "ldd "+transmissionLink+"/bin/transmission-remote 2>&1 || true"), "statically linked")
		}

		// The program that talks to it is the build's too.
		password := rpcPassword(t, instance, "transmission")
		assert.Contains(t, sh(t, instance, "runuser -u "+owner+" -- "+transmissionLink+"/bin/transmission-remote http://127.0.0.1:"+transmissionPort+"/transmission --auth "+owner+":"+password+" --session-info"), "Daemon version: "+newest+" ")

		// An install that names no source leaves the instance on the build,
		// though the recipe's default is the download.
		assert.Contains(t, brrito(t, instance, "install", "transmission", "--owner", owner), "is up to date")
		assert.Equal(t, string(built), status(t, instance, "transmission").Source)
		brrito(t, instance, "doctor")
	})

	if refused {
		return
	}

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "transmission", "--purge")

		assert.Empty(t, listed(t, instance))
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/instances/"+owner+" 2>/dev/null || true"))
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/secrets/"+owner+" 2>/dev/null || true"))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*.service'"))
		assert.NotContains(t, listening(t, instance), "127.0.0.1:"+transmissionPort)

		assertNoStrays(t, besideApt(before), besideApt(files(t, instance)))
	})
}
