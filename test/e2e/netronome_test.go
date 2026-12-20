//go:build e2e

package e2e

import (
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	netronomeConfig = ownerHome + "/.config/netronome"
	netronomeURL    = "http://127.0.0.1:7575/api"
)

// netronomeAPI asks netronome's API with curl, which the hook brought, and
// returns the status code and the body. The request goes with the cookies
// in jar, and keeps the ones netronome sets there. body goes into the
// request as it is, so it may hold no single quote.
func netronomeAPI(t *testing.T, instance *incus.Instance, method, path, body, jar string) (string, string) {
	t.Helper()

	out := sh(t, instance, "curl --silent --cookie "+jar+" --cookie-jar "+jar+
		" --header 'Content-Type: application/json' --request "+method+" --data '"+body+"'"+
		" --write-out '\\n%{http_code}' "+netronomeURL+path)

	respBody, code, _ := strings.Cut(out, "\n")
	if code == "" {
		respBody, code = "", out
	}

	return code, respBody
}

// TestNetronome installs netronome, checks that the hook signed the owner
// up with the password brrito made, that the sign-in outlives a restart,
// and that its tests find what they run, and removes it.
func TestNetronome(t *testing.T) {
	uses(t, "netronome", machinePodman)
	t.Parallel()

	eachSource(t, testNetronome)
}

func testNetronome(t *testing.T, src source) {
	instance := src.machine(t)
	before := files(t, instance)

	step(t, "install", func(t *testing.T) {
		out := src.install(t, instance, "netronome", "--owner", owner)
		assertUp(t, instance, "netronome")
		runsAs(t, instance, "netronome", owner)

		secret := strings.TrimSpace(brrito(t, instance, "secret", "netronome", "session_secret"))
		require.Regexp(t, `^[A-Z2-7]{64}$`, secret)
		assert.NotContains(t, out, secret)
		assert.Equal(t, "1", sh(t, instance, "grep --count --fixed-strings 'session_secret = \""+secret+"\"' "+netronomeConfig+"/config.toml"))

		assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+netronomeConfig))
		assert.Equal(t, owner+" 600", sh(t, instance, "stat --format='%U %a' "+netronomeConfig+"/config.toml"))

		assert.Contains(t, brrito(t, instance, "install", "netronome", "--owner", owner), "is up to date")
		brrito(t, instance, "doctor")
	})

	const jar = "/root/netronome-cookies"

	step(t, "owner_signed_up", func(t *testing.T) {
		password := strings.TrimSpace(brrito(t, instance, "secret", "netronome", "webui_password"))

		code, body := netronomeAPI(t, instance, "GET", "/auth/status", "", jar)
		require.Equal(t, "200", code, body)
		assert.Contains(t, body, `"hasUsers":true`)

		// netronome takes one user, and the hook signed up the owner.
		code, body = netronomeAPI(t, instance, "POST", "/auth/register", `{"username":"someone","password":"hunter22"}`, jar)
		assert.NotEqual(t, "201", code, body)

		code, body = netronomeAPI(t, instance, "POST", "/auth/login", `{"username":"`+owner+`","password":"`+password[1:]+`"}`, jar)
		assert.Equal(t, "401", code, body)

		code, body = netronomeAPI(t, instance, "POST", "/auth/login", `{"username":"`+owner+`","password":"`+password+`"}`, jar)
		require.Equal(t, "200", code, body)

		code, body = netronomeAPI(t, instance, "GET", "/auth/user", "", jar)
		require.Equal(t, "200", code, body)
		assert.Contains(t, body, `"username":"`+owner+`"`)
	})

	step(t, "restart", func(t *testing.T) {
		brrito(t, instance, "restart", "netronome")
		assertUp(t, instance, "netronome")

		// The session secret signed the cookie, so the sign-in outlives
		// the restart.
		code, body := netronomeAPI(t, instance, "GET", "/auth/user", "", jar)
		require.Equal(t, "200", code, body)

		// Versions are brrito's to change, so netronome asks GitHub for no
		// release.
		assert.Contains(t, strings.Fields(src.environment(t, instance, "netronome")), "NETRONOME__CHECK_FOR_UPDATES=false")

		// netronome opens the directory of its database at each start, and
		// the instance's stays closed around it.
		assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+netronomeConfig))
		assert.Equal(t, owner+" 755", sh(t, instance, "stat --format='%U %a' "+netronomeConfig+"/db"))
		brrito(t, instance, "doctor")
	})

	step(t, "tools", func(t *testing.T) {
		// netronome finds the programs of its tests on its PATH. Natively
		// MTR sends ICMP as the owner, with no capability from brrito:
		// mtr-packet comes with its own. In the image it has none, and
		// netronome falls back to its own ping.
		run := "runuser --user " + owner + " -- "
		probes := []string{"iperf3 --version", "traceroute --version", "mtr --report --report-cycles=1 --no-dns 127.0.0.1"}

		if src == image {
			run = "podman exec brrito-netronome "
			probes = []string{"iperf3 --version", "traceroute --version", "librespeed-cli --version"}
		}

		for _, probe := range probes {
			sh(t, instance, run+probe)
		}
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "netronome", "--purge")
		sh(t, instance, "rm --force "+jar+" && ! test -e "+netronomeConfig)

		src.leave(t, instance)
		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))

		// brrito removes no package, and the packages of netronome's tests
		// and of its hook leave their files in /etc.
		assertNoStrays(t, besideApt(before), besideApt(files(t, instance)))
	})
}
