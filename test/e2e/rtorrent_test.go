//go:build e2e

package e2e

import (
	"cmp"
	"encoding/json/v2"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// rtorrentOther is a second user of the machine, whom rTorrent's socket
	// has to keep out.
	rtorrentOther = "neighbour"

	// rtorrentProgram is what rTorrent names its main thread, and so what
	// ps knows its process as.
	rtorrentProgram = "rtorrent-main"

	// rtorrentStatic is the instance TestRtorrentBuild compiles in a
	// container, beside the one it compiled on the host.
	rtorrentStatic = "rtorrent-static"
)

// rtorrentSocket is where an rTorrent instance takes XML-RPC.
func rtorrentSocket(name string) string {
	return ownerHome + "/.config/" + name + "/rpc.socket"
}

// xmlrpcCall is one XML-RPC call over SCGI on a Unix socket, which is how
// ruTorrent talks to rTorrent. Its arguments are strings, and none of the
// ones a test passes has a character XML keeps for itself. It prints the
// value of the answer. perl is on every Debian and Ubuntu, in a package dpkg itself
// needs, where bash opens no Unix socket and the image has no curl.
const xmlrpcCall = `perl - "$@" <<'EOF'
use IO::Socket::UNIX;

my ($path, $method, @args) = @ARGV;
my $params = join "", map { "<param><value><string>$_</string></value></param>" } @args;
my $body = "<?xml version=\"1.0\"?><methodCall><methodName>$method</methodName><params>$params</params></methodCall>";
my $head = "CONTENT_LENGTH\0" . length($body) . "\0" . "SCGI\0" . "1\0";

my $socket = IO::Socket::UNIX->new(Peer => $path) or die "could not connect to $path: $!\n";
print $socket length($head) . ":$head,$body";

local $/;
my $answer = <$socket>;
$answer =~ m{<(?:string|i8|i4)>([^<]*)<} or die "no value in the answer: $answer\n";
print "$1\n";
EOF
`

// call is the shell command of one XML-RPC call to a socket, as a user of
// the machine, or as root when no user is named.
func call(socket, method, user string, args ...string) string {
	as := ""
	if user != "" {
		as = "runuser -u " + user + " -- "
	}

	words := make([]string, 0, 2+len(args))
	words = append(words, socket, method)

	for _, arg := range args {
		words = append(words, "'"+strings.ReplaceAll(arg, "'", `'\''`)+"'")
	}

	return "set -- " + strings.Join(words, " ") + "; " + as + xmlrpcCall
}

// xmlrpc asks the rTorrent of an instance for a value, as its owner.
func xmlrpc(t *testing.T, instance *incus.Instance, name, method string, args ...string) string {
	t.Helper()

	return sh(t, instance, call(rtorrentSocket(name), method, owner, args...))
}

// answers waits until the rTorrent of an instance answers on its socket
// again, which it does a few seconds after systemd starts it once more.
func answers(t *testing.T, instance *incus.Instance, name string) {
	t.Helper()

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, err := instance.Exec(t.Context(), "bash", "-c", call(rtorrentSocket(name), "system.pid", ""))
		assert.NoError(c, err)
	}, time.Minute, time.Second, "rTorrent of %s never answered again", name)
}

// assertRtorrent checks an rTorrent instance that was just installed: it
// answers on its socket with its version, takes peers on its port from
// outside, and keeps every user but its owner and root off the socket.
//
// Whoever can open the socket can have rTorrent run a program as its owner,
// so who can is the whole of its access control.
func assertRtorrent(t *testing.T, instance *incus.Instance, name, version string) {
	t.Helper()

	assertUp(t, instance, name)

	config := ownerHome + "/.config/" + name
	socket := rtorrentSocket(name)

	assert.Equal(t, version, xmlrpc(t, instance, name, "system.client_version"))

	// brrito is root, and asks the socket as root.
	sh(t, instance, call(socket, "system.pid", ""))

	// The directory is the owner's alone, and the socket the owner's to
	// write, so no other user gets as far as a connection.
	assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+config))
	assert.Equal(t, owner+" 755", sh(t, instance, "stat --format='%U %a' "+socket))

	sh(t, instance, "id "+rtorrentOther+" >/dev/null 2>&1 || useradd --create-home "+rtorrentOther)

	// A release makes a home that keeps other users out by itself. Opened
	// up, it leaves the config directory as what has to.
	above := []string{ownerHome, ownerHome + "/.config"}
	for _, dir := range above {
		mode := sh(t, instance, "stat --format=%a "+dir)
		sh(t, instance, "chmod 755 "+dir)

		defer sh(t, instance, "chmod "+mode+" "+dir)
	}

	res, err := instance.Exec(t.Context(), "bash", "-c", call(socket, "system.client_version", rtorrentOther))
	require.Error(t, err, "another user got an answer: %s", res.Stdout)
	assert.Contains(t, res.Stderr, "Permission denied")

	// The session and the downloads are where the command line put them,
	// and the port is the instance's, open to other machines. rTorrent has
	// no other port.
	assert.Equal(t, config+"/session/", xmlrpc(t, instance, name, "session.path"))
	assert.Equal(t, config+"/downloads", xmlrpc(t, instance, name, "directory.default"))

	port := status(t, instance, name).Inputs["peer_port"]
	assert.Equal(t, port, xmlrpc(t, instance, name, "network.listen.port"))

	assert.True(t, slices.ContainsFunc(listening(t, instance), func(addr string) bool {
		host, have, err := net.SplitHostPort(addr)

		return err == nil && have == port && !net.ParseIP(host).IsLoopback()
	}), "the peer port listens on loopback alone")
}

// TestRtorrent takes rTorrent from the builds repo's download and from
// swizzin's image through an install, a restart, a changed port, a config
// the owner edited, a kill and removal. The download is one static program,
// which installs in a system container of every release, where the host
// builder refuses and Debian 12 and Ubuntu 22.04 have no container builder.
// The build has a test of its own, TestRtorrentBuild, since it compiles.
func TestRtorrent(t *testing.T) {
	uses(t, "rtorrent", machinePodman)
	t.Parallel()

	eachSource(t, testRtorrent)
}

func testRtorrent(t *testing.T, src source) {
	instance := src.machine(t)

	r := shipped(t, "rtorrent")
	newest := r.Lock.Versions[0].Version

	before := files(t, instance)
	config := ownerHome + "/.config/rtorrent"

	step(t, "install", func(t *testing.T) {
		out := src.install(t, instance, "rtorrent", "--owner", owner)
		assert.Contains(t, out, owner+"/rtorrent "+newest+" is installed\n")
		// The download compiles nothing.
		assert.NotContains(t, out, "builder")

		assertRtorrent(t, instance, "rtorrent", newest)
		runsAs(t, instance, rtorrentProgram, owner)
		assert.Equal(t, string(src), status(t, instance, "rtorrent").Source)

		if src == image {
			// A lock in a container would name the PID every start has.
			sh(t, instance, "! test -e "+config+"/session/rtorrent.lock")

			locked, ok := r.Lock.Versions[0].Image(sh(t, instance, "dpkg --print-architecture"), nil)
			require.True(t, ok)
			assert.Equal(t, locked.Digest, image.build(t, instance, "rtorrent"))
		} else {
			// Outside a container the session is locked against a second
			// rTorrent, and the program is the static one of the builds
			// repo, which needs nothing of the release.
			sh(t, instance, "test -f "+config+"/session/rtorrent.lock")
			assert.Contains(t, sh(t, instance, "ldd /var/lib/brrito/instances/"+owner+"/rtorrent/current/bin/rtorrent 2>&1 || true"), "statically linked")
		}

		assert.Contains(t, src.install(t, instance, "rtorrent", "--owner", owner), "is up to date")
		brrito(t, instance, "doctor")
	})

	step(t, "restart", func(t *testing.T) {
		run := "systemctl show brrito-rtorrent.service --value --property=InvocationID"
		before := sh(t, instance, run)

		assert.Contains(t, brrito(t, instance, "restart", "rtorrent"), owner+"/rtorrent is restarted")

		assertUp(t, instance, "rtorrent")
		assert.NotEqual(t, before, sh(t, instance, run))
		assert.Equal(t, newest, xmlrpc(t, instance, "rtorrent", "system.client_version"))
	})

	step(t, "port", func(t *testing.T) {
		// The port is on the command line, so a change reaches an rTorrent
		// that is installed, whatever its config says.
		sh(t, instance, "echo 'network.listen.port.range.set = 6890-6999' >>"+config+"/rtorrent.rc")

		src.install(t, instance, "rtorrent", "--owner", owner, "--set", "peer_port=10042")

		assertUp(t, instance, "rtorrent")
		assert.Equal(t, "10042", xmlrpc(t, instance, "rtorrent", "network.listen.port"))
	})

	step(t, "config_is_the_owners", func(t *testing.T) {
		// What the owner sets in the config holds, and an apply leaves the
		// file as the owner has it.
		sh(t, instance, "echo 'throttle.max_uploads.set = 7' >>"+config+"/rtorrent.rc")
		edited := sh(t, instance, "sha256sum "+config+"/rtorrent.rc")

		brrito(t, instance, "restart", "rtorrent")
		assert.Equal(t, "7", xmlrpc(t, instance, "rtorrent", "throttle.max_uploads"))

		assert.Contains(t, src.install(t, instance, "rtorrent", "--owner", owner), "is up to date")
		assert.Equal(t, edited, sh(t, instance, "sha256sum "+config+"/rtorrent.rc"))
		brrito(t, instance, "doctor")
	})

	step(t, "killed", func(t *testing.T) {
		// A killed rTorrent leaves its socket behind, and the next start
		// has to get past it: in a container whose PIDs are the same ones
		// as before, and outside one past the session's lock as well.
		if src == image {
			sh(t, instance, "podman kill --signal KILL brrito-rtorrent")
			sh(t, instance, "test -S "+rtorrentSocket("rtorrent"))
		} else {
			killMain(t, instance)
		}

		answers(t, instance, "rtorrent")
		assertUp(t, instance, "rtorrent")
	})

	step(t, "remove_keeps_config", func(t *testing.T) {
		brrito(t, instance, "remove", "rtorrent")

		// rTorrent takes its socket with it when it is stopped.
		sh(t, instance, "! test -e "+rtorrentSocket("rtorrent"))
		sh(t, instance, "test -d "+config+"/session && test -d "+config+"/downloads")

		src.install(t, instance, "rtorrent", "--owner", owner)

		assertRtorrent(t, instance, "rtorrent", newest)
		assert.Equal(t, "7", xmlrpc(t, instance, "rtorrent", "throttle.max_uploads"))
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "rtorrent", "--purge")

		src.leave(t, instance)

		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*'"))

		// The second user is the test's own.
		sh(t, instance, "userdel --remove "+rtorrentOther)

		assertNoStrays(t, before, files(t, instance))
	})
}

// killMain kills the main process of the instance rtorrent, which runs
// natively, and checks that systemd starts it again. A killed rTorrent
// leaves its socket and its session's lock behind, and the next start has
// to get past both.
//
// The kill is of the main process alone, as a crash or the kernel out of
// memory is. systemctl kill also signals the rest of the unit, and systemd
// 255 on Ubuntu 24.04 fails there with "Invalid argument" when a thread of
// the process it just killed is still listed.
func killMain(t *testing.T, instance *incus.Instance) {
	t.Helper()

	const run = "systemctl show brrito-rtorrent.service --value --property=InvocationID"

	before := sh(t, instance, run)
	pid := sh(t, instance, "systemctl show brrito-rtorrent.service --value --property=MainPID")
	require.NotEqual(t, "0", pid)

	sh(t, instance, "kill -KILL "+pid)
	sh(t, instance, "test -S "+rtorrentSocket("rtorrent")+" && test -f "+ownerHome+"/.config/rtorrent/session/rtorrent.lock")

	answers(t, instance, "rtorrent")
	assert.NotEqual(t, before, sh(t, instance, run), "systemd did not start rTorrent again")
}

// builtRtorrent checks an rTorrent instance against the builder that
// compiled it.
func builtRtorrent(t *testing.T, instance *incus.Instance, r *recipe.Recipe, name, builder, version string) {
	t.Helper()

	assertRtorrent(t, instance, name, version)
	runsAs(t, instance, rtorrentProgram, owner)

	var got builtStatus
	require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "status", name, "--output=json")), &got))
	assert.Equal(t, string(built), got.Source)
	assert.Equal(t, version, got.Version)

	if assert.NotNil(t, got.Build) {
		assert.Equal(t, builder, got.Build.Builder)
	}

	// Outside a container the session is locked against a second rTorrent.
	sh(t, instance, "test -f "+ownerHome+"/.config/"+name+"/session/rtorrent.lock")

	program := "/var/lib/brrito/instances/" + owner + "/" + name + "/current/bin/rtorrent"

	if builder == recipe.BuilderContainer {
		// One static program, which needs nothing of the release.
		assert.Contains(t, sh(t, instance, "ldd "+program+" 2>&1 || true"), "statically linked")

		return
	}

	// It links the release's curl, whose package stays as one of the
	// instance's, and what compiled it is left for apt to take.
	assert.Contains(t, sh(t, instance, "ldd "+program), "libcurl.so.4")

	runtime, err := r.Source.Build.Host.RuntimeFor(sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`))
	require.NoError(t, err)

	marks := aptMarks(t, instance, append(slices.Clone(runtime), "libcurl4-openssl-dev"))
	for _, name := range runtime {
		assert.Equal(t, "manual", marks[name], name)
	}

	assert.Equal(t, "auto", marks["libcurl4-openssl-dev"])
}

// TestRtorrentBuild installs rTorrent from --source build with no builder
// named, which compiles it: on the host where the machine has no Podman,
// and in a container where it has. The instance from the host build then
// upgrades, which compiles the newer version.
//
// A build of rTorrent takes about five minutes on four CPUs. With
// BRRITO_E2E_BUILDER=container the upgrade runs on the container builder,
// and the host builder is left out.
func TestRtorrentBuild(t *testing.T) {
	uses(t, "rtorrent", "rutorrent", "nginx", machinePodman)

	// Not parallel: the compile takes the whole runner. The host builder's
	// machine is a VM of four CPUs and 12 GiB, and the container builder
	// compiles on every CPU its machine has.

	held := os.Getenv(envBuilder)
	require.Contains(t, []string{"", recipe.BuilderHost, recipe.BuilderContainer}, held, "%s names no builder", envBuilder)

	instance := buildMachine(t, cmp.Or(held, recipe.BuilderHost))

	r := shipped(t, "rtorrent")
	release, noPodman := quadlet(t, instance)

	newest, previous, ok := pins(r, built)
	require.True(t, ok, "the lock has two versions with a build")

	podman := func(t *testing.T) {
		t.Helper()

		brrito(t, instance, "install", machinePodman)
		sh(t, instance, "podman info >/dev/null")
	}

	// lifecycle installs the version before the newest from the build with
	// no builder named, and upgrades it.
	lifecycle := func(t *testing.T, name, builder string) (refused bool) {
		t.Helper()

		install := []string{"install", "rtorrent", "--owner", owner, "--name", name, "--source", string(built)}
		key := owner + "/" + name

		step(t, "install", func(t *testing.T) {
			start := time.Now()
			res, err := runBrrito(t, instance, slices.Concat(install, []string{"--version", previous})...)

			if strings.Contains(res.Stderr, "does not shut the host builder in") {
				// systemd in this system container leaves part of a unit's
				// sandbox out, so brrito has to refuse and leave no
				// instance.
				require.NotEqual(t, "1", os.Getenv(envVM), "systemd did not isolate the build in a virtual machine: %s", res.Stderr)
				assert.Equal(t, recipe.BuilderHost, builder)
				assert.Equal(t, 1, res.ExitCode)
				assert.NotContains(t, brrito(t, instance, "list"), name)

				t.Logf("systemd leaves part of the sandbox out in this container, and the build refused: %s", res.Stderr)

				refused = true

				return
			}

			require.NoError(t, err, "stdout: %s", res.Stdout)
			t.Logf("%s built %s on the %s builder and installed it in %s", release, previous, builder, time.Since(start).Round(time.Second))

			// Nothing named the builder: the machine did.
			assert.Contains(t, res.Stdout, "on the "+builder+" builder")
			assert.Contains(t, res.Stdout, key+" "+previous+" is installed\n")

			builtRtorrent(t, instance, r, name, builder, previous)
			brrito(t, instance, "doctor")
		})

		if refused {
			return true
		}

		step(t, "upgrade", func(t *testing.T) {
			// The version of the install holds the instance until its entry
			// allows a newer one, which changes nothing by itself.
			assert.Contains(t, brrito(t, instance, slices.Concat(install, []string{"--version", "latest"})...), "is up to date\n")

			before := runOfProgram(t, instance, name, "bin/rtorrent")

			start := time.Now()
			out := brrito(t, instance, "upgrade", name)
			t.Logf("%s built %s on the %s builder and upgraded to it in %s", release, newest, builder, time.Since(start).Round(time.Second))

			assert.Contains(t, out, key+" is moved from "+previous+" to "+newest+"\n")

			builtRtorrent(t, instance, r, name, builder, newest)

			after := runOfProgram(t, instance, name, "bin/rtorrent")
			assert.NotEqual(t, before.Dir, after.Dir)
			assert.NotEqual(t, before.Invocation, after.Invocation)
			// The build it left stays in the store for a move back.
			sh(t, instance, "test -d "+before.Dir)

			brrito(t, instance, "doctor")
			assert.Contains(t, brrito(t, instance, "upgrade", name), key+" is up to date on "+newest+"\n")
		})

		return false
	}

	if held != recipe.BuilderContainer {
		// No Podman is on the machine, so the host is where it compiles.
		if lifecycle(t, "rtorrent", recipe.BuilderHost) {
			return
		}
	}

	switch {
	case noPodman != "":
		require.NotEqual(t, recipe.BuilderContainer, held, "the container build does not run on %s: %s", release, noPodman)
		t.Logf("%s runs no containers, and so only the host builder: %s", release, noPodman)
	case held == recipe.BuilderContainer:
		podman(t)
		lifecycle(t, "rtorrent", recipe.BuilderContainer)
	default:
		// With Podman installed a new instance compiles in a container,
		// and the one from the host build stays as it is.
		step(t, "container", func(t *testing.T) {
			podman(t)

			host := runOfProgram(t, instance, "rtorrent", "bin/rtorrent")

			start := time.Now()
			out := brrito(t, instance, "install", "rtorrent", "--owner", owner, "--name", rtorrentStatic, "--source", string(built))
			t.Logf("%s built %s on the container builder and installed it in %s", release, newest, time.Since(start).Round(time.Second))

			assert.Contains(t, out, "on the "+recipe.BuilderContainer+" builder")

			builtRtorrent(t, instance, r, rtorrentStatic, recipe.BuilderContainer, newest)
			assert.Equal(t, host, runOfProgram(t, instance, "rtorrent", "bin/rtorrent"), "the instance from the host build was touched")
			// An install that names no source leaves an instance on the
			// build, though the recipe's default is the download.
			assert.Contains(t, brrito(t, instance, "install", "rtorrent", "--owner", owner), "is up to date")
			assert.Equal(t, string(built), status(t, instance, "rtorrent").Source)

			brrito(t, instance, "doctor")
			brrito(t, instance, "remove", rtorrentStatic, "--purge")
		})
	}

	step(t, "killed", func(t *testing.T) {
		killMain(t, instance)
		assertUp(t, instance, "rtorrent")
	})

	// ruTorrent drives the rTorrent that was compiled here, which runs
	// ruTorrent's scripts with the release's PHP.
	step(t, "rutorrent", func(t *testing.T) {
		rutorrentBehind(t, instance, behindNginx, "rtorrent", true)
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "rtorrent", "--purge")

		assert.Empty(t, listed(t, instance))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*.service'"))
		sh(t, instance, "! test -e "+ownerHome+"/.config/rtorrent")
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/instances/"+owner+" 2>/dev/null; true"))
	})
}
