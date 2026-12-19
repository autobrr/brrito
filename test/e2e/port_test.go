//go:build e2e

package e2e

import (
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// address returns the IPv4 address the instance has on the network it
// shares with the other instances of the run. hostname lists the addresses
// of every interface but loopback, and the image needs no other tool for it.
func address(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	all := sh(t, instance, "hostname --all-ip-addresses")

	for addr := range strings.FieldsSeq(all) {
		if ip := net.ParseIP(addr); ip != nil && ip.To4() != nil {
			return addr
		}
	}

	require.FailNow(t, "no IPv4 address", "instance %s has '%s'", instance.Name, all)

	return ""
}

// reach asks autobrr's health check on a port of another machine from
// instance. It returns the status code, closed for a port that refuses the
// connection, and silent for one that gives no answer within seconds, as a
// firewall that drops the packets has it.
func reach(t *testing.T, instance *incus.Instance, addr, port string) string {
	t.Helper()

	// bash opens the connection itself, so the image needs no curl.
	return sh(t, instance, `
timeout 10 bash -c '
exec 3<>/dev/tcp/$0/$1 || exit 7
printf "GET /api/healthz/liveness HTTP/1.0\r\nHost: %s\r\n\r\n" "$0" >&3
read -r -t 5 _ code _ <&3
echo "$code"
' `+addr+` `+port+` 2>/dev/null

case $? in
0) ;;
124) echo silent ;;
*) echo closed ;;
esac
`)
}

// TestLocalPort asks from a second machine on the same network for what an
// app's host input promises: a web UI on 127.0.0.1 is closed to every other
// machine, and one on 0.0.0.0 is open to them. It holds from the release and
// from the image, whose container is on the machine's own network for it.
func TestLocalPort(t *testing.T) {
	uses(t, "autobrr", machinePodman)
	t.Parallel()

	eachSource(t, testLocalPort)
}

func testLocalPort(t *testing.T, src source) {
	instance := src.machine(t)

	src.install(t, instance, "autobrr", "--owner", owner)
	src.install(t, instance, "autobrr", "--owner", owner, "--name", "autobrr-open", "--set", "host=0.0.0.0")

	assertUp(t, instance, "autobrr")
	assertUp(t, instance, "autobrr-open")

	local, open := status(t, instance, "autobrr").Inputs["port"], status(t, instance, "autobrr-open").Inputs["port"]
	require.NotEqual(t, local, open)

	on := func(port string) []string {
		return slices.DeleteFunc(listening(t, instance), func(addr string) bool {
			_, have, err := net.SplitHostPort(addr)

			return err != nil || have != port
		})
	}

	assert.Equal(t, []string{"127.0.0.1:" + local}, on(local))

	// Every address is one socket, of IPv4 or of both families.
	if everywhere := on(open); assert.Len(t, everywhere, 1) {
		host, _, err := net.SplitHostPort(everywhere[0])
		require.NoError(t, err)
		assert.True(t, net.ParseIP(host).IsUnspecified(), "autobrr-open listens on %s", everywhere[0])
	}

	// A container on a network of Podman's would have an address of its
	// own, which a machine on the same network segment reaches through a
	// route, past a port published on 127.0.0.1 alone.
	if src == image {
		for _, name := range []string{"brrito-autobrr", "brrito-autobrr-open"} {
			assert.Equal(t, "host", sh(t, instance, "podman inspect "+name+" --format '{{.HostConfig.NetworkMode}}'"))
			assert.Empty(t, sh(t, instance, "podman inspect "+name+" --format '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}'"))
		}
	}

	peer := launchPeer(t)
	connected(t, peer)

	addr := address(t, instance)
	require.NotEqual(t, addr, address(t, peer))

	// The open port shows that the peer reaches the machine, so the closed
	// one is closed by the app's address and by nothing in between.
	assert.Equal(t, "200", reach(t, peer, addr, open))
	assert.Equal(t, "closed", reach(t, peer, addr, local))

	// On the machine itself both answer.
	assert.Equal(t, "200", reach(t, instance, "127.0.0.1", local))
	assert.Equal(t, "200", reach(t, instance, "127.0.0.1", open))
}
