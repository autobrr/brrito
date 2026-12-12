package cli

import (
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/acme"
	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testDomain = "box.example.com"
	testChain  = "/var/lib/brrito/certificates/" + testDomain + "/fullchain.pem"
	testKey    = "/var/lib/brrito/certificates/" + testDomain + "/privkey.pem"
)

func TestRenew(t *testing.T) {
	a, f := newTestApp(t)

	// A machine with no certificate has none that is due.
	assert.Equal(t, "no certificate is due\n", mustRun(t, a, "renew"))

	mustRun(t, a, "install", "demo", "--owner", "ze0s")

	out := mustRun(t, a, "install", "shield", "--set", "domain="+testDomain)
	assert.Contains(t, out, "create certificate "+testDomain+"\n")
	assert.Contains(t, out, "create timer brrito-renew.timer\n")
	assert.Contains(t, readFile(t, f, "/etc/systemd/system/brrito-renew.service"), "ExecStart=/usr/local/bin/brrito renew\n")

	assert.Equal(t, "no certificate is due\n", mustRun(t, a, "renew"))
	assert.JSONEq(t, "[]", mustRun(t, a, "renew", "-o", "json"))

	// Sixty-one days into its ninety, a third of its time is left.
	from := time.Now().Add(-61 * 24 * time.Hour)

	chain, key, err := acme.SelfSigned(testDomain, 100, from, from.Add(90*24*time.Hour))
	require.NoError(t, err)
	require.NoError(t, f.WriteFile(testChain, chain, 0o644))
	require.NoError(t, f.WriteFile(testKey, key, 0o600))

	// Until the timer's next run, doctor reports it as what an apply
	// would change.
	out, err = run(t, a, "doctor", "shield")
	require.ErrorContains(t, err, "found problems with 1 of 1 instances")
	assert.Contains(t, out, "valid: until ")

	out = mustRun(t, a, "renew")
	assert.Contains(t, out, "update certificate "+testDomain+"\n")
	assert.Contains(t, out, "the certificate of shield is renewed\n")
	assert.NotContains(t, out, "demo")
	assert.NotEqual(t, string(chain), readFile(t, f, testChain))

	assert.Equal(t, "no certificate is due\n", mustRun(t, a, "renew"))

	// Without the domain there is nothing to renew.
	mustRun(t, a, "install", "shield", "--set", "domain=")
	assert.Equal(t, "no certificate is due\n", mustRun(t, a, "renew"))

	_, err = run(t, a, "renew", "now")
	require.Error(t, err)
}

// A renewal that fails is a failure of the command, which is what the
// timer's service reports.
func TestRenew_Fails(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "shield", "--set", "domain="+testDomain)

	require.NoError(t, f.Remove(testChain))
	require.NoError(t, f.Remove(testKey))

	// nginx refuses its config over a file of the admin's own, so brrito
	// asks for no certificate.
	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name != "/usr/sbin/nginx" {
			return host.Result{}, nil
		}

		return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] unknown directive in /etc/nginx/conf.d/own.conf:1\n"}, nil
	})

	out, err := run(t, a, "renew")
	require.Error(t, err)
	assert.Equal(t, 1, exitCode(err))
	assert.NotContains(t, out, "is renewed")
	assert.NotContains(t, out, "no certificate is due")
	require.ErrorContains(t, err, "could not renew the certificate of instance: shield")
	require.ErrorContains(t, err, "nginx refuses its config")
}
