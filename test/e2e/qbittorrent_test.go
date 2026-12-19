//go:build e2e

package e2e

import (
	"encoding/hex"
	"encoding/json/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	qbittorrentConfig  = ownerHome + "/.config/qbittorrent"
	qbittorrentSecrets = "/var/lib/brrito/secrets/" + owner + "/qbittorrent.json"
)

// variantStatus is the part of `brrito status` that says which build runs.
type variantStatus struct {
	Version  string            `json:"version"`
	Variants map[string]string `json:"variants"`
	Inputs   map[string]string `json:"inputs"`
	URL      string            `json:"url"`
}

// locked returns what the shipped lock pins for a qBittorrent build on the
// instance's arch: the sha256 of the program, or the digest of the image.
func (s source) locked(t *testing.T, instance *incus.Instance, version, libtorrent string) string {
	t.Helper()

	locked, ok := shipped(t, "qbittorrent").Lock.Find(version)
	require.True(t, ok, "the lock has no %s", version)

	arch := sh(t, instance, "dpkg --print-architecture")
	variants := map[string]string{"libtorrent": libtorrent}

	if s == image {
		pinned, ok := locked.Image(arch, variants)
		require.True(t, ok, "the lock has no %s image of %s on libtorrent %s", arch, version, libtorrent)

		return pinned.Digest
	}

	artifact, ok := locked.Artifact(arch, variants)
	require.True(t, ok, "the lock has no %s build of %s on libtorrent %s", arch, version, libtorrent)

	return artifact.SHA256
}

// build names the build an instance runs: the directory of the store its
// program is in, or the digest of the image its container was made of.
func (s source) build(t *testing.T, instance *incus.Instance, name string) string {
	t.Helper()

	if s == image {
		return sh(t, instance, "podman inspect brrito-"+name+" --format '{{.ImageDigest}}'")
	}

	return sh(t, instance, "readlink /var/lib/brrito/instances/"+owner+"/"+name+"/current")
}

// assertBuild checks that an instance runs the build it asked for. The web
// API that reports the libtorrent version needs a login, so what the lock
// pins stands in for it, one per libtorrent line: the program's own hash,
// or the image's digest.
func assertBuild(t *testing.T, instance *incus.Instance, src source, name, version, libtorrent string) {
	t.Helper()

	var got variantStatus
	require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "status", name, "--output=json")), &got))

	assert.Equal(t, version, got.Version, "version of %s", name)
	assert.Equal(t, map[string]string{"libtorrent": libtorrent}, got.Variants, "variants of %s", name)

	if src == image {
		assert.Equal(t, src.locked(t, instance, version, libtorrent), src.build(t, instance, name), "image of %s", name)

		return
	}

	program := "/var/lib/brrito/instances/" + owner + "/" + name + "/current/files/qbittorrent-nox"

	assert.Equal(t, src.locked(t, instance, version, libtorrent), strings.Fields(sh(t, instance, "sha256sum "+program))[0], "build of %s", name)
	// Even --version makes qBittorrent write a config, a cache and a log
	// into the home of whoever runs it. A home of its own keeps root's clean.
	assert.Equal(t, "qBittorrent v"+version, sh(t, instance, `home=$(mktemp -d) && HOME="$home" `+program+` --version && rm -rf "$home"`), "version %s reports", name)
}

// saved waits for a new instance's first save of its settings, which
// qBittorrent makes five seconds after it first starts. The save deletes the
// config and then moves a new one in, and a brrito command that checks the
// config in between finds it missing. The first save records that the legal
// notice was accepted. A stop saves the same way, and brrito waits for a stop.
func saved(t *testing.T, instance *incus.Instance, name string) {
	t.Helper()

	config := ownerHome + "/.config/" + name + "/qBittorrent/config/qBittorrent.conf"

	sh(t, instance, `
for _ in $(seq 300); do
	grep -qsF '[LegalNotice]' `+config+` && exit 0
	sleep 0.1
done

echo "qBittorrent never saved its settings to `+config+`" >&2
exit 1
`)
}

// listening returns every address that listens for TCP, as host:port. It
// reads the kernel's tables, so the image needs no tools for it.
func listening(t *testing.T, instance *incus.Instance) []string {
	t.Helper()

	var addrs []string

	for line := range strings.Lines(sh(t, instance, "cat /proc/net/tcp /proc/net/tcp6")) {
		fields := strings.Fields(line)
		// The fourth field is the state, and 0A is LISTEN.
		if len(fields) < 4 || fields[3] != "0A" {
			continue
		}

		hexIP, hexPort, ok := strings.Cut(fields[1], ":")
		require.True(t, ok, line)

		raw, err := hex.DecodeString(hexIP)
		require.NoError(t, err, line)

		// The kernel prints each 32-bit word of the address in host order,
		// which is little endian on every arch brrito runs on.
		for word := 0; word+4 <= len(raw); word += 4 {
			slices.Reverse(raw[word : word+4])
		}

		port, err := strconv.ParseUint(hexPort, 16, 16)
		require.NoError(t, err, line)

		addrs = append(addrs, net.JoinHostPort(net.IP(raw).String(), strconv.FormatUint(port, 10)))
	}

	return addrs
}

// webUI logs in to the web UI of a qBittorrent on port and returns the
// version its API reports to the session the login got. A login that gets
// no session returns its status line. bash speaks the HTTP, so the image
// needs no curl. The values go into the request as they are, which the
// letters and digits of a password from brrito need no escape for.
func webUI(t *testing.T, instance *incus.Instance, port, user, password string) string {
	t.Helper()

	return sh(t, instance, `
port=`+port+`
body='username=`+user+`&password=`+password+`'

exec 3<>/dev/tcp/127.0.0.1/$port
printf 'POST /api/v2/auth/login HTTP/1.0\r\nHost: 127.0.0.1:%s\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %d\r\n\r\n%s' "$port" "${#body}" "$body" >&3
response=$(tr -d '\r' <&3)
exec 3<&-

# qBittorrent 5 names the cookie after the port, as QBT_SID_8080.
cookie=$(printf '%s\n' "$response" | sed -n 's/^[Ss]et-[Cc]ookie: *\([^;]*\).*/\1/p' | head -n 1)
if [ -z "$cookie" ]; then
	printf '%s\n' "$response" | head -n 1
	exit 0
fi

exec 3<>/dev/tcp/127.0.0.1/$port
printf 'GET /api/v2/app/version HTTP/1.0\r\nHost: 127.0.0.1:%s\r\nCookie: %s\r\n\r\n' "$port" "$cookie" >&3
tr -d '\r' <&3 | sed -n '$p'
`)
}

// qbittorrentVersions returns the two newest versions the shipped lock pins
// for the source on both libtorrent lines and both arches, so a bump of the
// lock needs no edit here. The second instance runs the older one.
func qbittorrentVersions(t *testing.T, src source) (newest, older string) {
	t.Helper()

	var found []string

	for _, v := range shipped(t, "qbittorrent").Lock.Versions {
		complete := true

		for _, arch := range []string{"amd64", "arm64"} {
			for _, libtorrent := range []string{"1.2", "2.1"} {
				variants := map[string]string{"libtorrent": libtorrent}

				var ok bool
				if src == image {
					_, ok = v.Image(arch, variants)
				} else {
					_, ok = v.Artifact(arch, variants)
				}

				complete = complete && ok
			}
		}

		if complete {
			found = append(found, v.Version)
		}
	}

	require.GreaterOrEqual(t, len(found), 2, "the lock pins %s for fewer than two versions on both lines", src)

	return found[0], found[1]
}

// password returns the web UI password brrito keeps for an instance.
func password(t *testing.T, instance *incus.Instance, name string) string {
	t.Helper()

	out := brrito(t, instance, "secret", name, "webui_password")
	require.Regexp(t, `^[A-Z2-7]{26}\n$`, out)

	return strings.TrimSpace(out)
}

// TestQbittorrent runs two qBittorrent instances side by side on different
// versions and libtorrent lines, moves one to another line, and removes both.
func TestQbittorrent(t *testing.T) {
	uses(t, "qbittorrent", machinePodman)
	t.Parallel()

	eachSource(t, testQbittorrent)
}

func testQbittorrent(t *testing.T, src source) {
	instance := src.machine(t)
	newest, older := qbittorrentVersions(t, src)

	before := files(t, instance)

	step(t, "install", func(t *testing.T) {
		// The output names where the password is, and not the password.
		assert.Contains(t, src.install(t, instance, "qbittorrent", "--owner", owner), "brrito secret qbittorrent prints its webui_password\n")
		saved(t, instance, "qbittorrent")

		assertUp(t, instance, "qbittorrent")
		assertBuild(t, instance, src, "qbittorrent", newest, "2.1")
		runsAs(t, instance, "qbittorrent-nox", owner)

		// The seeded config keeps the web UI off every address but loopback.
		// The peer port is meant to be reached from outside.
		got := status(t, instance, "qbittorrent")
		webui, peer := got.Inputs["webui_port"], got.Inputs["peer_port"]
		assert.Equal(t, "8080", webui)

		addrs := listening(t, instance)
		assert.Contains(t, addrs, "127.0.0.1:"+webui)

		// qBittorrent binds the peer port to each address of the machine,
		// and the web UI to loopback alone.
		on := func(port string, outside bool) bool {
			return slices.ContainsFunc(addrs, func(addr string) bool {
				host, have, err := net.SplitHostPort(addr)

				return err == nil && have == port && !net.ParseIP(host).IsLoopback() == outside
			})
		}

		assert.False(t, on(webui, true), "the web UI listens beyond loopback: %v", addrs)
		assert.True(t, on(peer, true), "the peer port listens on loopback alone: %v", addrs)

		assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+qbittorrentConfig))

		// The web UI takes the owner and the password brrito made, and only
		// those. With a password set, qBittorrent prints no temporary one.
		pw := password(t, instance, "qbittorrent")
		assert.Equal(t, "v"+newest, webUI(t, instance, webui, owner, pw))
		assert.Equal(t, "HTTP/1.1 401 Unauthorized", webUI(t, instance, webui, owner, pw[1:]))
		assert.Equal(t, "HTTP/1.1 401 Unauthorized", webUI(t, instance, webui, "admin", pw))
		assert.NotContains(t, brrito(t, instance, "logs", "qbittorrent", "--lines=1000"), "temporary password")

		// The password is root's alone, and the config holds its hash.
		assert.Equal(t, "root 600", sh(t, instance, "stat --format='%U %a' "+qbittorrentSecrets))
		assert.NotContains(t, sh(t, instance, "cat "+qbittorrentConfig+"/qBittorrent/config/qBittorrent.conf"), pw)

		assert.Contains(t, brrito(t, instance, "install", "qbittorrent", "--owner", owner), "is up to date")
	})

	step(t, "second_instance_on_another_line", func(t *testing.T) {
		src.install(t, instance, "qbittorrent", "--owner", owner, "--name", "qbittorrent-racing",
			"--version", older, "--set", "libtorrent=1.2")
		saved(t, instance, "qbittorrent-racing")

		assertUp(t, instance, "qbittorrent")
		assertUp(t, instance, "qbittorrent-racing")

		assertBuild(t, instance, src, "qbittorrent", newest, "2.1")
		assertBuild(t, instance, src, "qbittorrent-racing", older, "1.2")

		assert.Equal(t, "8081", status(t, instance, "qbittorrent-racing").Inputs["webui_port"])

		// Each instance has a password of its own, and the older version
		// reads the config as the newest does.
		racing := password(t, instance, "qbittorrent-racing")
		assert.NotEqual(t, password(t, instance, "qbittorrent"), racing)
		assert.Equal(t, "v"+older, webUI(t, instance, "8081", owner, racing))
		assert.NotEqual(t, src.build(t, instance, "qbittorrent-racing"), src.build(t, instance, "qbittorrent"))

		brrito(t, instance, "doctor")
	})

	step(t, "change_line", func(t *testing.T) {
		before := src.build(t, instance, "qbittorrent-racing")

		// The instance keeps its version and moves to the other build of it.
		brrito(t, instance, "install", "qbittorrent", "--owner", owner, "--name", "qbittorrent-racing", "--set", "libtorrent=2.1")

		assertUp(t, instance, "qbittorrent-racing")
		assertBuild(t, instance, src, "qbittorrent-racing", older, "2.1")
		assert.NotEqual(t, before, src.build(t, instance, "qbittorrent-racing"))

		// The build it left stays for a move back, in brrito's store or in
		// Podman's.
		if src == image {
			sh(t, instance, "podman image exists "+shipped(t, "qbittorrent").Source.Image.Image+"@"+before)
		} else {
			sh(t, instance, "test -d "+before)
		}

		brrito(t, instance, "doctor")
	})

	step(t, "custom_build", func(t *testing.T) {
		own := "/root/qbittorrent-nox"

		// The lock alone says which image an instance runs.
		if src == image {
			res, err := runBrrito(t, instance, "install", "qbittorrent", "--owner", owner, "--name", "qbittorrent-racing",
				"--url", own, "--sha256", strings.Repeat("0", 64), "--version", newest+"-own")
			require.Error(t, err, "stdout: %s", res.Stdout)
			assert.Equal(t, 2, res.ExitCode)
			assert.Contains(t, res.Stderr, "runs from an image, which the recipe's lock pins, and takes no url or sha256")

			assertUp(t, instance, "qbittorrent-racing")
			assertBuild(t, instance, src, "qbittorrent-racing", older, "2.1")

			return
		}

		// A build of one's own, here a copy of the one the first instance
		// runs, from a path on the machine.
		sh(t, instance, "cp /var/lib/brrito/instances/"+owner+"/qbittorrent/current/files/qbittorrent-nox "+own)
		sum := strings.Fields(sh(t, instance, "sha256sum "+own))[0]

		brrito(t, instance, "install", "qbittorrent", "--owner", owner, "--name", "qbittorrent-racing",
			"--url", own, "--sha256", sum, "--version", newest+"-own")

		check := func() {
			t.Helper()

			assertUp(t, instance, "qbittorrent-racing")

			var got variantStatus
			require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "status", "qbittorrent-racing", "--output=json")), &got))
			assert.Equal(t, newest+"-own", got.Version)
			assert.Equal(t, own, got.URL)
			assert.Equal(t, map[string]string{"libtorrent": "2.1"}, got.Variants, "the variants stay as they were")
			assert.Equal(t, sum, strings.Fields(sh(t, instance, "sha256sum "+src.build(t, instance, "qbittorrent-racing")+"/files/qbittorrent-nox"))[0])
		}

		check()

		// A repair and a plain install keep the build, and the file it came
		// from is no longer needed.
		sh(t, instance, "rm "+own)
		brrito(t, instance, "repair", "qbittorrent-racing")
		assert.Contains(t, brrito(t, instance, "install", "qbittorrent", "--owner", owner, "--name", "qbittorrent-racing"), "is up to date")
		check()
		brrito(t, instance, "doctor")

		// A version is the way back to the lock.
		brrito(t, instance, "install", "qbittorrent", "--owner", owner, "--name", "qbittorrent-racing", "--version", older)

		assertUp(t, instance, "qbittorrent-racing")
		assertBuild(t, instance, src, "qbittorrent-racing", older, "2.1")

		var got variantStatus
		require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "status", "qbittorrent-racing", "--output=json")), &got))
		assert.Empty(t, got.URL)
	})

	step(t, "remove_keeps_password", func(t *testing.T) {
		pw := password(t, instance, "qbittorrent")

		// The config stays and holds the hash, so the password stays too.
		brrito(t, instance, "remove", "qbittorrent")
		sh(t, instance, "test -f "+qbittorrentSecrets)

		src.install(t, instance, "qbittorrent", "--owner", owner)
		assertUp(t, instance, "qbittorrent")

		assert.Equal(t, pw, password(t, instance, "qbittorrent"))
		assert.Equal(t, "v"+newest, webUI(t, instance, status(t, instance, "qbittorrent").Inputs["webui_port"], owner, pw))
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "qbittorrent-racing", "--purge")
		brrito(t, instance, "remove", "qbittorrent", "--purge")

		// The passwords go with the configs that held their hashes.
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/secrets"))

		src.leave(t, instance)

		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*'"))

		assertNoStrays(t, before, files(t, instance))
	})
}
