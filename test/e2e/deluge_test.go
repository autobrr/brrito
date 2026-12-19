//go:build e2e

package e2e

import (
	"encoding/json/v2"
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
	// delugeOther is a second user of the machine, whom Deluge has to keep
	// out of its config and off its daemon.
	delugeOther = "neighbour"

	// delugeProgram is what the web UI names its process. The daemon keeps
	// the name of the Python that runs it.
	delugeProgram = "deluge-web"

	// delugeMagnet is a torrent no one has: its hash is the SHA-1 of
	// "brrito e2e". It is added paused, so Deluge asks no one for it and
	// keeps it for as long as the test runs. delugeHash is what Deluge
	// knows it by.
	delugeHash   = "8b160a4c7168135d30313777cf9095a0cdff52c0"
	delugeMagnet = "magnet:?xt=urn:btih:" + delugeHash + "&dn=brrito-e2e"
)

// delugeEveryLine lists the releases whose build run compiles the second
// libtorrent line as well. Their run has the time: it compiles no
// qBittorrent. The first is the oldest release, which a downloaded bundle
// would be built on.
var delugeEveryLine = []string{"ubuntu-22.04", "debian-12", "ubuntu-24.04"}

// delugeCall logs in to Deluge's web UI and calls one method of its JSON
// API with the session the login got. It prints the answer, or "refused"
// and the first line of the login's answer when that got no session. bash
// speaks the HTTP, so the image needs no curl. The password goes into the
// request as it is, which the letters and digits of a password from brrito
// need no escape for.
const delugeCall = `bash -s -- "$@" <<'EOF'
port=$1 base=$2 basic=$3 password=$4 method=$5 params=$6

header=""
if [ -n "$basic" ]; then
	header="Authorization: Basic $(printf '%s' "$basic" | base64 --wrap=0)\r\n"
fi

post() {
	exec 3<>"/dev/tcp/127.0.0.1/$port"
	printf 'POST %sjson HTTP/1.0\r\nHost: localhost\r\nContent-Type: application/json\r\n%b%bContent-Length: %d\r\n\r\n%s' "$base" "$header" "$2" "${#1}" "$1" >&3
	tr -d '\r' <&3
	exec 3<&-
}

login=$(post '{"method":"auth.login","params":["'"$password"'"],"id":1}' "")
cookie=$(printf '%s\n' "$login" | sed -n 's/^[Ss]et-[Cc]ookie: *\([^;]*\).*/\1/p' | head -n 1)
if [ -z "$cookie" ]; then
	printf 'refused: %s\n' "$(printf '%s\n' "$login" | head -n 1)"
	exit 0
fi

post '{"method":"'"$method"'","params":'"$params"',"id":2}' "Cookie: $cookie\r\n" | sed -n '$p'
EOF
`

// delugeUI is where a test reaches a Deluge web UI, and as whom.
type delugeUI struct {
	// port is the web UI's own, or the proxy's, and base the path the web
	// UI is under there, with a slash at each end.
	port, base string
	// basic is the proxy's login as user:password, and empty for none.
	basic string
	// as is a user of the machine, and empty for root.
	as string
}

// delugeAt is the web UI of an instance on its own port, with no proxy.
func delugeAt(t *testing.T, instance *incus.Instance, name string) delugeUI {
	t.Helper()

	return delugeUI{port: status(t, instance, name).Inputs["web_port"], base: "/"}
}

// ask logs in with a password and calls one method. It returns the method's
// result, and false when the web UI took the login for none of its own.
func (d delugeUI) ask(t *testing.T, instance *incus.Instance, password, method, params string) (any, bool) {
	t.Helper()

	as := ""
	if d.as != "" {
		as = "runuser -u " + d.as + " -- "
	}

	args := []string{d.port, d.base, d.basic, password, method, params}
	for i, arg := range args {
		args[i] = "'" + arg + "'"
	}

	out := sh(t, instance, "set -- "+strings.Join(args, " ")+"; "+as+delugeCall)
	if strings.HasPrefix(out, "refused: ") {
		return out, false
	}

	var answer struct {
		Result any `json:"result"`
		Error  any `json:"error"`
	}

	require.NoError(t, json.Unmarshal([]byte(out), &answer), out)
	require.Nil(t, answer.Error, "%s: %s", method, out)

	return answer.Result, true
}

// connected waits until the web UI has a session with its daemon, which it
// opens a moment after its own start.
func (d delugeUI) connected(t *testing.T, instance *incus.Instance, password string) {
	t.Helper()

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		// A web UI that is not up yet refuses the connection.
		res, err := instance.Exec(t.Context(), "bash", "-c", "set -- '"+d.port+"' '"+d.base+"' '"+d.basic+"' '"+password+"' web.connected '[]'; "+delugeCall)
		if assert.NoError(c, err) {
			assert.Contains(c, res.Stdout, `"result": true`)
		}
	}, time.Minute, time.Second, "the web UI on port %s never connected to its daemon", d.port)
}

// delugePassword returns the web UI password brrito keeps for an instance.
func delugePassword(t *testing.T, instance *incus.Instance, name string) string {
	t.Helper()

	out := brrito(t, instance, "secret", name, "web_password")
	require.Regexp(t, `^[A-Z2-7]{26}\n$`, out)

	return strings.TrimSpace(out)
}

// delugeTorrents returns the hashes of the torrents an instance's daemon
// holds, as the web UI lists them.
func delugeTorrents(t *testing.T, instance *incus.Instance, name string) any {
	t.Helper()

	ui := delugeAt(t, instance, name)
	password := delugePassword(t, instance, name)
	ui.connected(t, instance, password)

	state, ok := ui.ask(t, instance, password, "core.get_session_state", "[]")
	require.True(t, ok, state)

	return state
}

// assertDeluge checks a Deluge instance that was just installed: the web UI
// takes brrito's password and no other, it has its daemon, the daemon is on
// the libtorrent line and the ports the instance asked for, and no other
// user of the machine gets at the config or past the login.
//
// A torrent client runs any program its owner could, through its Execute
// plugin, so who gets a session is the whole of its access control.
func assertDeluge(t *testing.T, instance *incus.Instance, name, version, libtorrent string) {
	t.Helper()

	assertUp(t, instance, name)

	config := ownerHome + "/.config/" + name
	inputs := status(t, instance, name).Inputs
	ui := delugeAt(t, instance, name)
	password := delugePassword(t, instance, name)

	ui.connected(t, instance, password)

	// The password Deluge has when no one set one is not in.
	refused, ok := ui.ask(t, instance, "deluge", "web.connected", "[]")
	assert.False(t, ok, "the default password got a session")
	assert.Contains(t, refused, "200")

	got, ok := ui.ask(t, instance, password, "daemon.get_version", "[]")
	require.True(t, ok, got)
	assert.Equal(t, version, got)

	got, _ = ui.ask(t, instance, password, "core.get_libtorrent_version", "[]")
	if line, isText := got.(string); assert.True(t, isText, got) {
		assert.True(t, strings.HasPrefix(line, libtorrent+"."), "libtorrent %s is not of the %s line", line, libtorrent)
	}

	peer, err := strconv.Atoi(inputs["peer_port"])
	require.NoError(t, err)

	daemon, err := strconv.Atoi(inputs["daemon_port"])
	require.NoError(t, err)

	got, _ = ui.ask(t, instance, password, "core.get_config_values", `[["listen_ports","random_port","download_location","upnp","natpmp","allow_remote","daemon_port"]]`)
	assert.Equal(t, map[string]any{
		"listen_ports":      []any{float64(peer), float64(peer)},
		"random_port":       false,
		"download_location": config + "/downloads",
		"upnp":              false,
		"natpmp":            false,
		"allow_remote":      false,
		"daemon_port":       float64(daemon),
	}, got)

	// The web UI and the daemon are for this machine alone, and the peer
	// port for every other one.
	var web, clients, peers []string

	for _, addr := range listening(t, instance) {
		host, port, err := net.SplitHostPort(addr)
		require.NoError(t, err)

		switch port {
		case inputs["web_port"]:
			web = append(web, host)
		case inputs["daemon_port"]:
			clients = append(clients, host)
		case inputs["peer_port"]:
			peers = append(peers, host)
		}
	}

	assert.Equal(t, []string{"127.0.0.1"}, web, "where the web UI listens")
	assert.Equal(t, []string{"127.0.0.1"}, clients, "where the daemon listens for its clients")
	assert.True(t, slices.ContainsFunc(peers, func(host string) bool {
		return !net.ParseIP(host).IsLoopback()
	}), "the peer port listens on loopback alone: %v", peers)

	// The daemon's login is in the auth file, and the directory is the
	// owner's alone.
	assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+config))
	assert.Equal(t, owner+" 600", sh(t, instance, "stat --format='%U %a' "+config+"/auth"))
	assert.Equal(t, owner+" 600", sh(t, instance, "stat --format='%U %a' "+config+"/web.conf"))

	sh(t, instance, "id "+delugeOther+" >/dev/null 2>&1 || useradd --create-home "+delugeOther)

	// A release makes a home that keeps other users out by itself. Opened
	// up, it leaves the config directory as what has to.
	above := []string{ownerHome, ownerHome + "/.config"}
	for _, dir := range above {
		mode := sh(t, instance, "stat --format=%a "+dir)
		sh(t, instance, "chmod 755 "+dir)

		defer sh(t, instance, "chmod "+mode+" "+dir)
	}

	res, err := instance.Exec(t.Context(), "runuser", "-u", delugeOther, "--", "cat", config+"/auth")
	require.Error(t, err, "another user read the daemon's login: %s", res.Stdout)
	assert.Contains(t, res.Stderr, "Permission denied")

	// Another user reaches the web UI's port, and gets as far as the login.
	other := ui
	other.as = delugeOther

	refused, ok = other.ask(t, instance, "deluge", "web.connected", "[]")
	assert.False(t, ok, "another user got a session: %v", refused)
}

// TestDeluge takes Deluge from swizzin's image through an install, a
// torrent, a restart, changed ports, a proxy in front, the other libtorrent
// line, a kill and removal. The build has a test of its own,
// TestDelugeBuild, since it compiles.
func TestDeluge(t *testing.T) {
	uses(t, "deluge", "nginx", machinePodman)
	t.Parallel()

	instance := image.machine(t)

	r := shipped(t, "deluge")
	newest := r.Lock.Versions[0].Version
	line := r.Variants["libtorrent"].Default
	arch := sh(t, instance, "dpkg --print-architecture")

	digest := func(t *testing.T, libtorrent string) string {
		t.Helper()

		locked, ok := r.Lock.Versions[0].Image(arch, map[string]string{"libtorrent": libtorrent})
		require.True(t, ok, "the lock has no %s image on libtorrent %s", arch, libtorrent)

		return locked.Digest
	}

	before := files(t, instance)
	config := ownerHome + "/.config/deluge"

	step(t, "install", func(t *testing.T) {
		out := image.install(t, instance, "deluge", "--owner", owner)
		assert.Contains(t, out, owner+"/deluge "+newest+" libtorrent="+line+" is installed\n")

		assertDeluge(t, instance, "deluge", newest, line)
		runsAs(t, instance, delugeProgram, owner)
		assert.Equal(t, digest(t, line), image.build(t, instance, "deluge"))

		assert.Contains(t, image.install(t, instance, "deluge", "--owner", owner), "is up to date")
		brrito(t, instance, "doctor")
	})

	step(t, "torrent", func(t *testing.T) {
		ui := delugeAt(t, instance, "deluge")

		got, ok := ui.ask(t, instance, delugePassword(t, instance, "deluge"), "core.add_torrent_magnet", `["`+delugeMagnet+`",{"add_paused":true}]`)
		require.True(t, ok, got)
		assert.Equal(t, delugeHash, got)
	})

	step(t, "restart", func(t *testing.T) {
		run := "systemctl show brrito-deluge.service --value --property=InvocationID"
		before := sh(t, instance, run)

		assert.Contains(t, brrito(t, instance, "restart", "deluge"), owner+"/deluge is restarted")

		assertUp(t, instance, "deluge")
		assert.NotEqual(t, before, sh(t, instance, run))
		// The daemon wrote the torrent down before it ended.
		assert.Equal(t, []any{delugeHash}, delugeTorrents(t, instance, "deluge"))
	})

	step(t, "ports", func(t *testing.T) {
		// The three ports are on the command lines, so a change reaches a
		// Deluge that is installed, whatever its config says, and the web
		// UI finds its daemon on the new one.
		image.install(t, instance, "deluge", "--owner", owner,
			"--set", "web_port=8200", "--set", "daemon_port=58900", "--set", "peer_port=51500")

		assertDeluge(t, instance, "deluge", newest, line)
		assert.Equal(t, "8200", delugeAt(t, instance, "deluge").port)
		brrito(t, instance, "doctor")
	})

	step(t, "config_is_the_owners", func(t *testing.T) {
		// What the owner sets in the web UI is Deluge's to keep, in the
		// files brrito wrote first, and an apply leaves them.
		ui := delugeAt(t, instance, "deluge")
		password := delugePassword(t, instance, "deluge")

		_, ok := ui.ask(t, instance, password, "core.set_config", `[{"max_upload_slots_global":7}]`)
		require.True(t, ok)

		brrito(t, instance, "restart", "deluge")
		ui.connected(t, instance, password)

		got, _ := ui.ask(t, instance, password, "core.get_config_value", `["max_upload_slots_global"]`)
		assert.EqualValues(t, 7, got)

		assert.Contains(t, image.install(t, instance, "deluge", "--owner", owner), "is up to date")
		brrito(t, instance, "doctor")
	})

	step(t, "route", func(t *testing.T) {
		// A proxy that comes after Deluge moves the web UI under the
		// instance's path, and puts its own login in front of Deluge's.
		outside := func() []string {
			return slices.DeleteFunc(files(t, instance), func(name string) bool {
				return strings.HasPrefix(name, ownerHome+"/")
			})
		}
		without := outside()

		brrito(t, instance, "install", "nginx")
		assert.Contains(t, brrito(t, instance, "apply"), "deluge is served at /deluge/\n")

		proxy := proxyPassword(t, instance)
		password := delugePassword(t, instance, "deluge")

		routeSettled(t, instance, routeGet, "/deluge/", 401)

		code, body := routeGet(t, instance, "/deluge/", "brrito", proxy)
		assert.Equal(t, 200, code)
		assert.Contains(t, body, `href="/deluge/`)

		routed := delugeUI{port: "80", base: "/deluge/", basic: "brrito:" + proxy}
		routed.connected(t, instance, password)

		_, ok := routed.ask(t, instance, "deluge", "web.connected", "[]")
		assert.False(t, ok, "the default password got a session behind the proxy")

		got, ok := routed.ask(t, instance, password, "core.get_session_state", "[]")
		require.True(t, ok, got)
		assert.Equal(t, []any{delugeHash}, got)

		// Without the proxy's login no request gets to Deluge.
		routed.basic = ""
		refused, ok := routed.ask(t, instance, password, "web.connected", "[]")
		assert.False(t, ok)
		assert.Contains(t, refused, "401")

		require.Contains(t, brrito(t, instance, "remove", "nginx", "--purge"), "nginx is removed\n")

		// apt keeps the config of a package it removes, which is nginx's
		// to leave and none of what Deluge left.
		for _, name := range outside() {
			if !slices.Contains(without, name) {
				before = append(before, name)
			}
		}

		// Deluge is at the root of its own port again.
		assertUp(t, instance, "deluge")
		assert.Contains(t, brrito(t, instance, "status", "deluge"), "healthy at http://127.0.0.1:8200/\n")
	})

	step(t, "line", func(t *testing.T) {
		// The other line is another image, and the torrents go with the
		// instance.
		other := "1.2"
		require.NotEqual(t, other, line)

		image.install(t, instance, "deluge", "--owner", owner, "--set", "libtorrent="+other)

		assertDeluge(t, instance, "deluge", newest, other)
		assert.Equal(t, digest(t, other), image.build(t, instance, "deluge"))
		assert.Equal(t, []any{delugeHash}, delugeTorrents(t, instance, "deluge"))
	})

	step(t, "killed", func(t *testing.T) {
		// A killed Deluge leaves the daemon's PID file behind, and the next
		// start has to get past it, in a container whose PIDs are the same
		// ones as before.
		sh(t, instance, "podman kill --signal KILL brrito-deluge")
		sh(t, instance, "test -f "+config+"/deluged.pid")

		assert.Equal(t, []any{delugeHash}, delugeTorrents(t, instance, "deluge"))
		assertUp(t, instance, "deluge")
	})

	step(t, "remove_keeps_config", func(t *testing.T) {
		password := delugePassword(t, instance, "deluge")

		brrito(t, instance, "remove", "deluge")

		// The script is brrito's and goes, and Deluge's own files stay.
		sh(t, instance, "! test -e "+config+"/brrito-start.sh")
		sh(t, instance, "test -f "+config+"/web.conf && test -f "+config+"/auth && test -d "+config+"/state")
		assert.Empty(t, sh(t, instance, "ps -o pid= -C "+delugeProgram+"; true"))

		image.install(t, instance, "deluge", "--owner", owner)

		// The password is the one web.conf has from the first install.
		assert.Equal(t, password, delugePassword(t, instance, "deluge"))
		assertDeluge(t, instance, "deluge", newest, line)
		assert.Equal(t, []any{delugeHash}, delugeTorrents(t, instance, "deluge"))
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "deluge", "--purge")

		image.leave(t, instance)

		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*'"))

		// The second user is the test's own.
		sh(t, instance, "userdel --remove "+delugeOther)

		assertNoStrays(t, before, files(t, instance))
	})
}

// builtDeluge checks a Deluge instance that was compiled on the machine.
func builtDeluge(t *testing.T, instance *incus.Instance, r *recipe.Recipe, version, libtorrent string) {
	t.Helper()

	assertDeluge(t, instance, "deluge", version, libtorrent)
	runsAs(t, instance, delugeProgram, owner)

	var got builtStatus
	require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "status", "deluge", "--output=json")), &got))
	assert.Equal(t, string(built), got.Source)
	assert.Equal(t, version, got.Version)

	if assert.NotNil(t, got.Build) {
		assert.Equal(t, recipe.BuilderHost, got.Build.Builder)
	}

	current := "/var/lib/brrito/instances/" + owner + "/deluge/current"

	// The bundle is its own Python, and the binding is all of it that uses
	// the release: its OpenSSL, whose package stays as one of the
	// instance's, and its C++ runtime. What compiled it is left for apt to
	// take.
	assert.Contains(t, sh(t, instance, "readlink /proc/$(pgrep --oldest --full 'deluge.core.daemon_entr[y]')/exe"), "/python/bin/python3")

	linked := sh(t, instance, "ldd "+current+"/files/python/lib/python3.*/site-packages/libtorrent*.so")
	assert.Contains(t, linked, "libssl.so.3")
	assert.Contains(t, linked, "libstdc++.so.6")
	assert.NotContains(t, linked, "libtorrent-rasterbar")
	assert.NotContains(t, linked, "libboost")
	assert.NotContains(t, linked, "libpython")

	runtime, err := r.Source.Build.Host.RuntimeFor(sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`))
	require.NoError(t, err)

	marks := aptMarks(t, instance, append(slices.Clone(runtime), "libssl-dev"))
	for _, name := range runtime {
		assert.Equal(t, "manual", marks[name], name)
	}

	assert.Equal(t, "auto", marks["libssl-dev"])

	// The daemon takes no client that has no login of its auth file, and
	// another user of the machine has none.
	console := sh(t, instance, "runuser -u "+delugeOther+" -- "+current+"/bin/deluge-console --daemon 127.0.0.1 --port "+
		status(t, instance, "deluge").Inputs["daemon_port"]+" info 2>&1; true")
	assert.Contains(t, console, "Could not connect to daemon")
}

// TestDelugeBuild installs Deluge the way a machine does today, with no
// source named, which compiles it on the host: Deluge has no other builder.
// On the releases of delugeEveryLine the instance then moves to the other
// libtorrent line, which compiles that one.
//
// A build of Deluge takes about seven minutes on four CPUs.
func TestDelugeBuild(t *testing.T) {
	uses(t, "deluge")

	// Not parallel: the compile takes the whole runner. The host builder's
	// machine is a VM of four CPUs and 12 GiB, and the container builder
	// compiles on every CPU its machine has.

	if os.Getenv(envBuilder) == recipe.BuilderContainer {
		t.Skip("Deluge builds on the host alone")
	}

	instance := buildMachine(t, recipe.BuilderHost)

	r := shipped(t, "deluge")
	release := sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`)
	newest := r.Lock.Versions[0].Version
	line := r.Variants["libtorrent"].Default
	refused := false

	step(t, "install", func(t *testing.T) {
		start := time.Now()
		res, err := runBrrito(t, instance, "install", "deluge", "--owner", owner)

		if strings.Contains(res.Stderr, "does not shut the host builder in") {
			// systemd in this system container leaves part of a unit's
			// sandbox out, so brrito has to refuse and leave no instance.
			require.NotEqual(t, "1", os.Getenv(envVM), "systemd did not isolate the build in a virtual machine: %s", res.Stderr)
			assert.Equal(t, 1, res.ExitCode)
			assert.NotContains(t, brrito(t, instance, "list"), "deluge")

			t.Logf("systemd leaves part of the sandbox out in this container, and the build refused: %s", res.Stderr)

			refused = true

			return
		}

		require.NoError(t, err, "stdout: %s", res.Stdout)
		t.Logf("%s built %s on libtorrent %s and installed it in %s", release, newest, line, time.Since(start).Round(time.Second))

		// Nothing named the source or the builder: the recipe did.
		assert.Contains(t, res.Stdout, "on the "+recipe.BuilderHost+" builder")
		assert.Contains(t, res.Stdout, owner+"/deluge "+newest+" libtorrent="+line+" is installed\n")

		builtDeluge(t, instance, r, newest, line)
		brrito(t, instance, "doctor")
	})

	if refused {
		return
	}

	step(t, "torrent", func(t *testing.T) {
		ui := delugeAt(t, instance, "deluge")

		got, ok := ui.ask(t, instance, delugePassword(t, instance, "deluge"), "core.add_torrent_magnet", `["`+delugeMagnet+`",{"add_paused":true}]`)
		require.True(t, ok, got)
		assert.Equal(t, delugeHash, got)
	})

	step(t, "line", func(t *testing.T) {
		if !slices.Contains(delugeEveryLine, release) {
			t.Skipf("the run on %s compiles one libtorrent line", release)
		}

		other := "1.2"
		require.NotEqual(t, other, line)

		before := runOfProgram(t, instance, "deluge", "bin/deluged")

		start := time.Now()
		out := brrito(t, instance, "install", "deluge", "--owner", owner, "--set", "libtorrent="+other)
		t.Logf("%s built %s on libtorrent %s and moved to it in %s", release, newest, other, time.Since(start).Round(time.Second))

		assert.Contains(t, out, "on the "+recipe.BuilderHost+" builder")

		builtDeluge(t, instance, r, newest, other)
		assert.Equal(t, []any{delugeHash}, delugeTorrents(t, instance, "deluge"))

		after := runOfProgram(t, instance, "deluge", "bin/deluged")
		assert.NotEqual(t, before.Dir, after.Dir)
		assert.NotEqual(t, before.Invocation, after.Invocation)
		// The build it left stays in the store for a move back.
		sh(t, instance, "test -d "+before.Dir)

		brrito(t, instance, "doctor")
	})

	step(t, "killed", func(t *testing.T) {
		// The unit's main process is the script that starts the two
		// programs. A daemon that is killed ends the script, and so the
		// web UI, and systemd starts all of it again. So does a kill of
		// the script, as the kernel out of memory would be.
		//
		// Each kill is of one process alone. systemctl kill also signals
		// the rest of the unit, and systemd 255 on Ubuntu 24.04 fails
		// there with "Invalid argument" when a thread of the process it
		// just killed is still listed.
		const run = "systemctl show brrito-deluge.service --value --property=InvocationID"

		for _, find := range []string{
			"pgrep --oldest --full 'deluge.core.daemon_entr[y]'",
			"systemctl show brrito-deluge.service --value --property=MainPID",
		} {
			before := sh(t, instance, run)
			pid := sh(t, instance, find)
			require.NotEmpty(t, pid)
			require.NotEqual(t, "0", pid)

			sh(t, instance, "kill -KILL "+pid)

			require.EventuallyWithT(t, func(c *assert.CollectT) {
				res, err := instance.Exec(t.Context(), "bash", "-c", run)
				if assert.NoError(c, err) {
					assert.NotEqual(c, before, strings.TrimSpace(res.Stdout))
				}
			}, time.Minute, time.Second, "systemd did not start Deluge again")

			assert.Equal(t, []any{delugeHash}, delugeTorrents(t, instance, "deluge"))
			assertUp(t, instance, "deluge")
			// One daemon and one web UI, and none left of the run before.
			assert.Equal(t, "1", sh(t, instance, "pgrep --count --full 'deluge.core.daemon_entr[y]'; true"))
			assert.Equal(t, "1", sh(t, instance, "pgrep --count --exact "+delugeProgram+"; true"))
		}
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "deluge", "--purge")

		assert.Empty(t, listed(t, instance))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*.service'"))
		sh(t, instance, "! test -e "+ownerHome+"/.config/deluge")
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/instances/"+owner+" 2>/dev/null; true"))
		assert.Empty(t, sh(t, instance, "pgrep --full 'deluge.core.daemon_entr[y]'; pgrep --exact "+delugeProgram+"; true"))
	})
}
