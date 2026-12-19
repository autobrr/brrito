package resource

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io/fs"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/acme"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testDomain          = "box.example.com"
	testCertificateDir  = "/var/lib/brrito/certificates/" + testDomain
	testChain           = testCertificateDir + "/fullchain.pem"
	testKey             = testCertificateDir + "/privkey.pem"
	testAccount         = "/var/lib/brrito/acme/account.json"
	testAuthority       = "https://acme.example.com/directory"
	testCertificateMail = "me@example.com"
	testLifetime        = 90 * 24 * time.Hour
)

var (
	_ resource = (*Certificate)(nil)

	testIssued = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

// newCertificate returns a certificate on a machine whose nginx runs, an
// authority that gives ninety days from the time the clock says, and the
// clock, which a test moves.
func newCertificate(t *testing.T) (*Certificate, *host.Fake, *acme.Fake, *time.Time) {
	t.Helper()

	f := newProxyHost(t, true)
	require.NoError(t, f.MkdirAll("/var/lib/brrito/certificates", 0o700))
	require.NoError(t, f.MkdirAll(proxy.ChallengeDir, 0o755))

	// nginx hands out what is in the challenge directory, as the server on
	// port 80 has it.
	f.ServeDir(proxy.LocalChallengeURL(""), proxy.ChallengeDir)

	now := testIssued
	clock := func() time.Time { return now }
	authority := &acme.Fake{Now: clock}

	c := NewCertificate(f, f, authority, testProxyCheck, testProxyUnit, testCertificateDir, testAccount, testDomain, testAuthority, testCertificateMail)
	c.now = clock
	c.probeEvery = time.Millisecond

	return c, f, authority, &now
}

// serial reads the serial number of the certificate on the machine.
func serial(t *testing.T, f *host.Fake) int64 {
	t.Helper()

	block, _ := pem.Decode(mustRead(t, f, testChain))
	require.NotNil(t, block)

	leaf, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)

	return leaf.SerialNumber.Int64()
}

func TestCertificate(t *testing.T) {
	c, f, authority, _ := newCertificate(t)

	assert.Equal(t, KindCertificate, c.Kind())
	assert.Equal(t, testDomain, c.ID())
	assert.Equal(t, testChain, c.ChainPath())
	assert.Equal(t, testKey, c.KeyPath())

	change, err := c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	// nginx tests its config before the authority is asked and with the
	// certificate, and then reads it.
	starts := f.Unit(testProxyUnit).Starts

	require.NoError(t, c.Apply(t.Context()))
	assert.Equal(t, []string{testAuthority + " " + testCertificateMail + " " + testDomain}, authority.Asked)
	assert.Equal(t, 2, tests(f))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)
	assert.Equal(t, starts, f.Unit(testProxyUnit).Starts, "a new certificate is no reason to start nginx over")

	// The key is root's alone.
	assertPath(t, f, testCertificateDir, 0o700, rootOwner)
	assertPath(t, f, testKey, 0o600, rootOwner)
	assertPath(t, f, testChain, 0o644, rootOwner)

	change, err = c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// A certificate with time left costs the authority and nginx nothing.
	require.NoError(t, c.Apply(t.Context()))
	assert.Len(t, authority.Asked, 1)
	assert.Equal(t, 2, tests(f))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	// State keeps where it is and whom it came from, and no part of it.
	attrs, err := c.Attrs()
	require.NoError(t, err)
	assert.JSONEq(t, `{"dir":"`+testCertificateDir+`","account":"`+testAccount+`","server":"`+testAuthority+`","email":"`+testCertificateMail+`","unit":"nginx.service"}`, string(attrs))

	loaded, err := LoadCertificate(f, f, testCheckOf, testDomain, attrs)
	require.NoError(t, err)

	loaded.now = c.now

	change, err = loaded.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// It stays through a remove, for the install that comes after, and
	// goes with a purge.
	assert.True(t, loaded.Stays(false))
	assert.False(t, loaded.Stays(true))

	require.NoError(t, loaded.Delete(t.Context(), false))
	assertPath(t, f, testKey, 0o600, rootOwner)

	require.NoError(t, loaded.Delete(t.Context(), true))
	assertMissing(t, f, testCertificateDir)
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads, "what read it is gone from the config by then")

	// One that state gave back can ask no authority.
	require.ErrorContains(t, loaded.Apply(t.Context()), "could not get a certificate for box.example.com: this brrito has no way to ask for one")
}

func TestCertificate_Due(t *testing.T) {
	c, f, authority, now := newCertificate(t)

	require.NoError(t, c.Apply(t.Context()))

	first := serial(t, f)

	// With more than a third of its time left it is left alone.
	*now = testIssued.Add(testLifetime*2/3 - time.Second)

	change, err := c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	*now = testIssued.Add(testLifetime * 2 / 3)

	change, err = c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionUpdate, Differences: []Difference{
		{Field: "valid", Have: "until 2026-04-01T00:00:00Z", Want: "more than a third of its time left"},
	}}, change)

	// The next one takes the place of the first, and nginx reads it.
	require.NoError(t, c.Apply(t.Context()))
	assert.Len(t, authority.Asked, 2)
	assert.NotEqual(t, first, serial(t, f))
	assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)
	assertPath(t, f, testKey, 0o600, rootOwner)

	change, err = c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// One whose time is over says so.
	*now = now.Add(testLifetime)

	change, err = c.Diff(t.Context())
	require.NoError(t, err)
	require.Len(t, change.Differences, 1)
	assert.Equal(t, "ended 2026-05-31T00:00:00Z", change.Differences[0].Have)
}

func TestCertificate_Diff_Unusable(t *testing.T) {
	c, f, _, _ := newCertificate(t)

	require.NoError(t, f.MkdirAll(testCertificateDir, 0o700))

	other, otherKey, err := acme.SelfSigned("other.example.com", 1, testIssued, testIssued.Add(testLifetime))
	require.NoError(t, err)

	chain, key, err := acme.SelfSigned(testDomain, 2, testIssued, testIssued.Add(testLifetime))
	require.NoError(t, err)

	tests := []struct {
		name  string
		chain []byte
		key   []byte
		field string
		have  string
	}{
		{name: "another_name", chain: other, key: otherKey, field: "domain", have: "other.example.com"},
		{name: "a_key_of_another", chain: chain, key: otherKey, field: "certificate", have: "not one the proxy can serve: tls: private key does not match public key"},
		{name: "no_key", chain: chain, field: "certificate", have: "not one the proxy can serve: tls: failed to find any PEM data in key input"},
		{name: "no_certificate_in_the_file", chain: []byte("gone\n"), key: key, field: "certificate", have: "not one the proxy can serve: tls: failed to find any PEM data in certificate input"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, f.WriteFile(testChain, tt.chain, 0o644))

			if tt.key == nil {
				if err := f.Remove(testKey); err != nil {
					require.ErrorIs(t, err, fs.ErrNotExist)
				}
			} else {
				require.NoError(t, f.WriteFile(testKey, tt.key, 0o600))
			}

			change, err := c.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, ActionUpdate, change.Action)
			require.Len(t, change.Differences, 1)
			assert.Equal(t, tt.field, change.Differences[0].Field)
			assert.Equal(t, tt.have, change.Differences[0].Have)
			assert.NotContains(t, change.Differences[0].Have, "PRIVATE")
		})
	}

	// A good one that someone else put there is taken as it is.
	require.NoError(t, f.WriteFile(testChain, chain, 0o644))
	require.NoError(t, f.WriteFile(testKey, key, 0o600))

	change, err := c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
}

// A config nginx refuses would keep it from reading the certificate, so the
// authority is not asked for one.
func TestCertificate_Apply_RefusedConfig(t *testing.T) {
	c, f, authority, _ := newCertificate(t)

	require.NoError(t, f.MkdirAll("/etc/nginx/brrito/routes", 0o755))
	require.NoError(t, f.WriteFile(testRoute, []byte("broken\n"), 0o644))

	err := c.Apply(t.Context())
	require.ErrorContains(t, err, "nginx refuses its config with what is there now, so brrito asks for no certificate: nginx: [emerg]")
	assert.Empty(t, authority.Asked)
	assertMissing(t, f, testCertificateDir)
}

func TestCertificate_Apply_AuthorityFails(t *testing.T) {
	c, f, authority, now := newCertificate(t)

	authority.Err = errors.New("the authority could not reach the machine")

	err := c.Apply(t.Context())
	require.ErrorContains(t, err, "could not get a certificate for box.example.com: the authority could not reach the machine")
	assertMissing(t, f, testChain)
	assertMissing(t, f, testKey)
	assert.Zero(t, f.Unit(testProxyUnit).Reloads)

	// A renewal that fails leaves the certificate that is there.
	authority.Err = nil
	require.NoError(t, c.Apply(t.Context()))

	first := serial(t, f)

	*now = testIssued.Add(testLifetime)
	authority.Err = errors.New("down")

	require.Error(t, c.Apply(t.Context()))
	assert.Equal(t, first, serial(t, f))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)
}

// An apply that was killed may have written the certificate and never told
// nginx, so the next one tells it.
func TestCertificate_Reread(t *testing.T) {
	c, f, authority, _ := newCertificate(t)

	require.NoError(t, c.Apply(t.Context()))

	c.Reread()

	require.NoError(t, c.Apply(t.Context()))
	assert.Len(t, authority.Asked, 1)
	assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)
}

// A certificate the authority gave stays when the apply that asked for it
// is undone: the authority counts it, and the next apply serves with it.
func TestCertificate_Restore_KeepsWhatTheAuthorityGave(t *testing.T) {
	c, f, authority, now := newCertificate(t)

	snapshot, err := c.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, c.Apply(t.Context()))

	first := serial(t, f)

	require.NoError(t, c.Restore(t.Context(), snapshot))
	assert.Equal(t, first, serial(t, f))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	require.NoError(t, c.Apply(t.Context()))
	assert.Len(t, authority.Asked, 1)

	// The same for the next one, which took the place of one that was due.
	*now = testIssued.Add(testLifetime * 2 / 3)

	snapshot, err = c.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, c.Apply(t.Context()))

	second := serial(t, f)
	require.NotEqual(t, first, second)

	require.NoError(t, c.Restore(t.Context(), snapshot))
	assert.Equal(t, second, serial(t, f))
}

// An apply that got no further than half a certificate is undone in full.
func TestCertificate_Restore_Created(t *testing.T) {
	c, f, _, _ := newCertificate(t)

	snapshot, err := c.Snapshot(t.Context())
	require.NoError(t, err)

	_, key, err := acme.SelfSigned(testDomain, 7, testIssued, testIssued.Add(testLifetime))
	require.NoError(t, err)

	require.NoError(t, f.MkdirAll(testCertificateDir, 0o700))
	require.NoError(t, f.WriteFile(testKey, key, 0o600))

	require.NoError(t, c.Restore(t.Context(), snapshot))

	assertMissing(t, f, testCertificateDir)
	assert.Zero(t, f.Unit(testProxyUnit).Reloads, "nothing nginx reads was there before")

	// A restore of what never changed does nothing.
	require.NoError(t, c.Restore(t.Context(), snapshot))
}

// The key of the next certificate with the certificate from before is no
// pair, so both go back as they were.
func TestCertificate_Restore_Renewed(t *testing.T) {
	c, f, _, now := newCertificate(t)

	require.NoError(t, c.Apply(t.Context()))

	first, firstKey := mustRead(t, f, testChain), mustRead(t, f, testKey)

	*now = testIssued.Add(testLifetime * 2 / 3)

	snapshot, err := c.Snapshot(t.Context())
	require.NoError(t, err)

	// Nothing changed since: nginx is not asked to read it again.
	require.NoError(t, c.Restore(t.Context(), snapshot))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	_, key, err := acme.SelfSigned(testDomain, 7, *now, now.Add(testLifetime))
	require.NoError(t, err)
	require.NoError(t, f.WriteFile(testKey, key, 0o600))

	require.NoError(t, c.Restore(t.Context(), snapshot))
	assert.Equal(t, first, mustRead(t, f, testChain))
	assert.Equal(t, firstKey, mustRead(t, f, testKey))
	assertPath(t, f, testKey, 0o600, rootOwner)
	assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)
}

// A purge that is undone puts the certificate back, directory and all.
func TestCertificate_Restore_Purged(t *testing.T) {
	c, f, _, _ := newCertificate(t)

	require.NoError(t, c.Apply(t.Context()))

	first, firstKey := mustRead(t, f, testChain), mustRead(t, f, testKey)

	snapshot, err := c.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, c.Delete(t.Context(), true))
	assertMissing(t, f, testCertificateDir)

	require.NoError(t, c.Restore(t.Context(), snapshot))
	assert.Equal(t, first, mustRead(t, f, testChain))
	assert.Equal(t, firstKey, mustRead(t, f, testKey))
	assertPath(t, f, testCertificateDir, 0o700, rootOwner)
	assertPath(t, f, testKey, 0o600, rootOwner)

	change, err := c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
}

// refusing has nginx refuse its config the way it does once a server of it
// names the certificate: for a file that is missing, and for a key that
// goes with another certificate.
func refusing(t *testing.T, f *host.Fake) {
	t.Helper()

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.String() != "/usr/sbin/nginx -t -q" {
			return host.Result{}, nil
		}

		if data, err := f.ReadFile(testRoute); err == nil && strings.Contains(string(data), "broken") {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] unknown directive \"broken\" in " + testRoute + ":1\n"}, nil
		}

		chain, err := f.ReadFile(testChain)
		if err != nil {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] cannot load certificate \"" + testChain + "\": BIO_new_file() failed (SSL: error:80000002:system library::No such file or directory)\n"}, nil
		}

		key, err := f.ReadFile(testKey)
		if err != nil {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] cannot load certificate key \"" + testKey + "\": BIO_new_file() failed (SSL: error:80000002:system library::No such file or directory)\n"}, nil
		}

		if _, err := tls.X509KeyPair(chain, key); err != nil {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] SSL_CTX_use_PrivateKey(\"" + testKey + "\") failed (SSL: error:05800074:x509 certificate routines::key values mismatch)\n"}, nil
		}

		return host.Result{}, nil
	})
}

// Once a server names the certificate, nginx refuses its config while the
// certificate is missing or does not go with its key. That is what Apply
// mends, so it asks the authority all the same.
func TestCertificate_Apply_RefusedForItself(t *testing.T) {
	c, f, authority, _ := newCertificate(t)

	refusing(t, f)

	require.NoError(t, c.Apply(t.Context()))
	assert.Len(t, authority.Asked, 1)

	_, key, err := acme.SelfSigned(testDomain, 7, testIssued, testIssued.Add(testLifetime))
	require.NoError(t, err)
	require.NoError(t, f.WriteFile(testKey, key, 0o600))

	require.NoError(t, c.Apply(t.Context()))
	assert.Len(t, authority.Asked, 2)

	require.NoError(t, f.Remove(testKey))

	require.NoError(t, c.Apply(t.Context()))
	assert.Len(t, authority.Asked, 3)

	change, err := c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// A config that is refused for something else ahead of it still stops
	// the certificate that is due.
	require.NoError(t, f.Remove(testChain))
	require.NoError(t, f.MkdirAll("/etc/nginx/brrito/routes", 0o755))
	require.NoError(t, f.WriteFile(testRoute, []byte("broken\n"), 0o644))

	require.ErrorContains(t, c.Apply(t.Context()), "unknown directive")
	assert.Len(t, authority.Asked, 3)
}

// A certificate brrito got from one authority is no answer once it is told to
// ask another, as after a try against an authority's staging.
func TestCertificate_Diff_Authority(t *testing.T) {
	c, f, authority, _ := newCertificate(t)

	require.NoError(t, c.Apply(t.Context()))
	assert.Equal(t, testAuthority+"\n", string(mustRead(t, f, testCertificateDir+"/authority")))

	other := NewCertificate(f, f, authority, testProxyCheck, testProxyUnit, testCertificateDir, testAccount, testDomain, "https://other.example.com/directory", testCertificateMail)
	other.now = c.now

	change, err := other.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionUpdate, Differences: []Difference{
		{Field: "authority", Have: testAuthority, Want: "https://other.example.com/directory"},
	}}, change)

	first := serial(t, f)

	require.NoError(t, other.Apply(t.Context()))
	assert.Equal(t, "https://other.example.com/directory "+testCertificateMail+" "+testDomain, authority.Asked[1])
	assert.NotEqual(t, first, serial(t, f))

	change, err = other.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// One with no note of where it came from is someone else's, and is
	// taken as it is.
	require.NoError(t, f.Remove(testCertificateDir+"/authority"))

	change, err = c.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
}

// stopServing has nginx's answers on port 80 come from the handler of
// OnHTTP.
func stopServing(f *host.Fake) {
	f.ServeDir(proxy.LocalChallengeURL(""), "")
}

// probeURL is where Apply asks nginx for its probe.
const probeURL = "http://127.0.0.1/.well-known/acme-challenge/brrito-probe-"

// assertNoProbe checks that Apply took its probe away again.
func assertNoProbe(t *testing.T, f *host.Fake) {
	t.Helper()

	names, err := f.ReadDir(proxy.ChallengeDir)
	require.NoError(t, err)
	assert.Empty(t, names)
}

// A reload is a signal, and nginx takes a moment to read its config again
// after systemctl returns. Until it does, port 80 may have nothing on it, or
// the default site, which knows nothing of the challenge directory. The
// authority is asked once nginx hands out the probe.
func TestCertificate_Apply_WaitsForTheProxy(t *testing.T) {
	c, f, authority, _ := newCertificate(t)

	var asked []string

	stopServing(f)
	f.OnHTTP(func(url string) (int, error) {
		asked = append(asked, url)

		switch {
		case len(asked) <= 2:
			return 0, syscall.ECONNREFUSED
		case len(asked) <= 4:
			return http.StatusNotFound, nil
		}

		// From here on the new config is loaded: the probe is there.
		token, ok := strings.CutPrefix(url, proxy.LocalChallengeURL(""))
		require.True(t, ok, url)

		data, err := f.ReadFile(proxy.ChallengeFile(token))
		require.NoError(t, err)
		assert.Equal(t, token+"\n", string(data))
		assert.Empty(t, authority.Asked, "the authority is asked after nginx hands out the probe")

		return http.StatusOK, nil
	})

	require.NoError(t, c.Apply(t.Context()))
	require.Len(t, asked, 5)
	assert.True(t, strings.HasPrefix(asked[0], probeURL), asked[0])
	assert.Len(t, authority.Asked, 1)
	assertNoProbe(t, f)
}

// A port 80 with nothing on it would fail the authority's validation, which
// the authority counts against the name. It is not asked.
func TestCertificate_Apply_ProxyNeverServes(t *testing.T) {
	c, f, authority, _ := newCertificate(t)
	c.probeTimeout = 20 * time.Millisecond

	// An answer early on is the old config, which is gone by the end.
	answers := 0

	stopServing(f)
	f.OnHTTP(func(string) (int, error) {
		answers++
		if answers == 1 {
			return http.StatusNotFound, nil
		}

		return 0, syscall.ECONNREFUSED
	})

	err := c.Apply(t.Context())
	require.ErrorContains(t, err, "nginx.service did not hand out the answers to the certificate authority within 20ms, so brrito asks for no certificate for box.example.com: could not reach: "+probeURL)
	require.ErrorContains(t, err, ": connection refused")
	assert.Empty(t, authority.Asked)
	assertMissing(t, f, testCertificateDir)
	assertNoProbe(t, f)
}

// A server of the admin's that listens on 127.0.0.1, as one for nginx's
// status page can, answers the probe in place of brrito's. The authority
// asks the public address and gets brrito's, so it is asked once the wait
// is over.
func TestCertificate_Apply_LoopbackTakenElsewhere(t *testing.T) {
	c, f, authority, _ := newCertificate(t)
	c.probeTimeout = 20 * time.Millisecond

	stopServing(f)
	f.OnHTTP(func(string) (int, error) { return http.StatusNotFound, nil })

	require.NoError(t, c.Apply(t.Context()))
	assert.Len(t, authority.Asked, 1)
	assertNoProbe(t, f)
}

// An apply that is cut off stops waiting, and says so rather than blame
// the proxy.
func TestCertificate_Apply_ProbeCancelled(t *testing.T) {
	c, f, authority, _ := newCertificate(t)

	ctx, cancel := context.WithCancel(t.Context())

	stopServing(f)
	f.OnHTTP(func(string) (int, error) {
		cancel()

		return 0, syscall.ECONNREFUSED
	})

	err := c.Apply(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), "did not hand out")
	assert.Empty(t, authority.Asked)
	assertNoProbe(t, f)
}
