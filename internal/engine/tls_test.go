package engine

import (
	"context"
	"crypto/tls"
	"io/fs"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/acme"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tlsDomain    = "box.example.com"
	tlsAuthority = "https://acme.example.com/directory"
	tlsChallenge = "/var/lib/brrito/acme-challenge"
	tlsAccounts  = "/var/lib/brrito/acme"
	tlsDir       = certificatesDir + "/" + tlsDomain
	tlsChain     = tlsDir + "/fullchain.pem"
	tlsKey       = tlsDir + "/privkey.pem"
	tlsServer    = "/etc/nginx/conf.d/brrito-tls.conf"
	tlsRedirects = "/etc/nginx/brrito/redirect"
	tlsRedirect  = tlsRedirects + "/https.conf"
	tlsTimer     = "/etc/systemd/system/brrito-renew.timer"
	tlsService   = "/etc/systemd/system/brrito-renew.service"
)

// tlsInputs are what a proxy that can serve https has on top of its login.
const tlsInputs = `
[inputs.domain]
type    = "string"
default = ""

[inputs.email]
type    = "string"
default = ""

[inputs.acme_server]
type    = "string"
default = "` + tlsAuthority + `"

[inputs.https_redirect]
type    = "string"
default = "true"
`

// tlsHost is what a test can change of the machine of newTLSEngine.
type tlsHost struct {
	// taken has nginx refuse the server on port 443, as it does when a
	// site of the admin's own is the default there.
	taken bool
}

// newTLSEngine returns the engine of newGateEngine with a proxy that can
// serve https, and the authority it asks, which gives ninety days from now.
//
// Its nginx refuses what the real one does on top: a server that names a
// certificate which is missing or does not go with its key.
func newTLSEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo, *acme.Fake) {
	t.Helper()

	e, f, repo, authority, _ := newTLSMachine(t)

	return e, f, repo, authority
}

func newTLSMachine(t *testing.T) (*Engine, *host.Fake, *state.Repo, *acme.Fake, *tlsHost) {
	t.Helper()

	e, f, repo := newGateEngine(t, true)
	e.recipes = gateCatalog(t, strings.Replace(gateRecipe, "[secrets.password]", tlsInputs+"\n[secrets.password]", 1))

	authority := &acme.Fake{}
	e.SetCertificates(authority, "/usr/local/bin/brrito")

	machine := &tlsHost{}

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.String() != "/usr/sbin/nginx -t -q" {
			return host.Result{}, nil
		}

		// nginx hands out what is in the challenge directory once it has
		// read brrito's server on port 80, and not before. An apply that
		// asked the authority first would find nothing there.
		if _, err := f.Lstat(gateServer); err == nil {
			f.ServeDir(proxy.LocalChallengeURL(""), proxy.ChallengeDir)
		}

		if _, err := f.Lstat(tlsServer); err != nil {
			return host.Result{}, nil
		}

		if machine.taken {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] a duplicate default server for 0.0.0.0:443 in " + tlsServer + ":4\n"}, nil
		}

		chain, err := f.ReadFile(tlsChain)
		if err != nil {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] cannot load certificate \"" + tlsChain + "\": BIO_new_file() failed\n"}, nil
		}

		key, err := f.ReadFile(tlsKey)
		if err != nil {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] cannot load certificate key \"" + tlsKey + "\": BIO_new_file() failed\n"}, nil
		}

		if _, err := tls.X509KeyPair(chain, key); err != nil {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] SSL_CTX_use_PrivateKey(\"" + tlsKey + "\") failed (SSL: key values mismatch)\n"}, nil
		}

		return host.Result{}, nil
	})

	return e, f, repo, authority, machine
}

func domainRequest(set map[string]string) Request {
	req := gateRequest
	req.Set = map[string]string{"domain": tlsDomain}

	maps.Copy(req.Set, set)

	return req
}

func missing(t *testing.T, f *host.Fake, names ...string) {
	t.Helper()

	for _, name := range names {
		_, err := f.Lstat(name)
		require.ErrorIs(t, err, fs.ErrNotExist, name)
	}
}

// Without a domain the proxy serves http alone. It still owns where the
// certificates are kept, so that a purge takes what an earlier install left.
func TestInstall_Proxy_NoDomain(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)

	plan, err := e.Install(t.Context(), gateRequest)
	require.NoError(t, err)

	assert.Equal(t, []string{
		"create unit " + gateUnit,
		"create dir " + tlsChallenge,
		"create dir " + tlsAccounts,
		"create dir " + certificatesDir,
	}, summary(plan)[7:])
	assert.Empty(t, authority.Asked)
	missing(t, f, tlsServer, tlsRedirects, tlsTimer, tlsService)

	// The keys that go there are root's alone, and the answer to the
	// authority is for nginx's workers to read.
	for name, perm := range map[string]fs.FileMode{tlsChallenge: 0o755, tlsAccounts: 0o700, certificatesDir: 0o700} {
		info, err := f.Stat(name)
		require.NoError(t, err)
		assert.Equal(t, perm, info.Mode.Perm(), name)
	}

	plans, err := e.Renew(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plans)
}

func TestInstall_Proxy_Domain(t *testing.T) {
	e, f, repo, authority := newTLSEngine(t)

	plan, err := e.Install(t.Context(), domainRequest(map[string]string{"email": "me@example.com"}))
	require.NoError(t, err)

	// nginx runs and answers on port 80 by the time the authority asks.
	// The server on 443 comes once its certificate is there, and port 80
	// sends its requests on last, when there is somewhere to send them.
	assert.Equal(t, []string{
		"create proxy_file " + gateServer,
		"create unit " + gateUnit,
		"create dir " + tlsChallenge,
		"create dir " + tlsAccounts,
		"create dir " + certificatesDir,
		"create certificate " + tlsDomain,
		"create proxy_file " + tlsServer,
		"create dir " + tlsRedirects,
		"create proxy_file " + tlsRedirect,
		"create timer brrito-renew.timer",
	}, summary(plan)[7:])

	// brrito checks the authority against the machine's CA certificates, so
	// their package is the instance's while it has a domain.
	assert.Equal(t, []string{"none package ca-certificates", "create package nginx"}, summary(plan)[1:3])

	assert.Equal(t, []string{tlsAuthority + " me@example.com " + tlsDomain}, authority.Asked)

	assert.Contains(t, read(t, f, tlsServer), "ssl_certificate "+tlsChain+";")
	assert.Contains(t, read(t, f, tlsServer), "ssl_certificate_key "+tlsKey+";")
	assert.Contains(t, read(t, f, tlsRedirect), "return 301 https://"+tlsDomain+"$request_uri;")
	assert.Contains(t, read(t, f, gateServer), "include "+tlsRedirects+"/*.conf;")

	info, err := f.Stat(tlsKey)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode.Perm())

	// The timer runs the brrito that set it up.
	assert.Contains(t, read(t, f, tlsService), "ExecStart=/usr/local/bin/brrito renew\n")
	assert.Contains(t, read(t, f, tlsTimer), "Persistent=true\n")
	assert.Equal(t, host.UnitActive, f.Unit("brrito-renew.timer").Active)
	assert.True(t, f.Unit("brrito-renew.timer").Enabled)
	assert.Zero(t, f.Unit("brrito-renew.service").Starts)

	instance, err := repo.FindByKey(gateKey)
	require.NoError(t, err)
	assert.Equal(t, tlsDomain, instance.Inputs["domain"])

	// A second apply asks nothing of the authority or of nginx, and so
	// does a renewal of a certificate with its time ahead of it.
	asked, unit := nginxTests(f), f.Unit(gateUnit)

	plan, err = e.Install(t.Context(), domainRequest(map[string]string{"email": "me@example.com"}))
	require.NoError(t, err)
	assert.False(t, plan.Changes(), summary(plan))

	plans, err := e.Renew(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plans)

	assert.Len(t, authority.Asked, 1)
	assert.Equal(t, asked, nginxTests(f))
	assert.Equal(t, unit, f.Unit(gateUnit))
}

func TestPlan_Proxy_Domain_Invalid(t *testing.T) {
	e, _, _, _ := newTLSEngine(t)

	tests := []struct {
		name    string
		set     map[string]string
		wantErr string
	}{
		{name: "an_address", set: map[string]string{"domain": "1.2.3.4"}, wantErr: "invalid domain '1.2.3.4'"},
		{name: "every_name_under_one", set: map[string]string{"domain": "*.example.com"}, wantErr: "invalid domain '*.example.com'"},
		{name: "what_ends_the_line", set: map[string]string{"domain": "box.example.com;"}, wantErr: "invalid domain 'box.example.com;'"},
		{name: "a_path", set: map[string]string{"domain": "../../etc"}, wantErr: "invalid domain '../../etc'"},
		{name: "no_address_to_write_to", set: map[string]string{"email": "me"}, wantErr: "invalid email 'me': must be an address such as me@example.com"},
		{name: "an_address_with_a_name", set: map[string]string{"email": "Me <me@example.com>"}, wantErr: "invalid email 'Me <me@example.com>'"},
		{name: "an_authority_over_http", set: map[string]string{"acme_server": "http://acme.example.com/directory"}, wantErr: "invalid acme_server 'http://acme.example.com/directory': must be an https URL"},
		{name: "an_authority_with_a_login", set: map[string]string{"acme_server": "https://me:secret@acme.example.com/directory"}, wantErr: "must be an https URL"},
		{name: "an_authority_and_more", set: map[string]string{"acme_server": "https://acme.example.com/directory x"}, wantErr: "must be an https URL"},
		{name: "no_authority", set: map[string]string{"acme_server": ""}, wantErr: "invalid acme_server '': must be an https URL"},
		{name: "half_a_redirect", set: map[string]string{"https_redirect": "maybe"}, wantErr: "https_redirect is 'maybe' and has to be true or false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := e.Plan(t.Context(), domainRequest(tt.set))
			require.ErrorContains(t, err, tt.wantErr)
			assert.True(t, errors.IsInvalid(err))
		})
	}

	// The rest is checked without a domain too, on the day it is set.
	req := gateRequest
	req.Set = map[string]string{"https_redirect": "maybe"}

	_, err := e.Plan(t.Context(), req)
	require.ErrorContains(t, err, "https_redirect is 'maybe'")

	req.Set = map[string]string{"email": "me"}

	_, err = e.Plan(t.Context(), req)
	require.ErrorContains(t, err, "invalid email 'me'")
}

// An authority that gives nothing leaves the machine on http, as it was.
func TestInstall_Proxy_Domain_AuthorityFails(t *testing.T) {
	e, f, repo, authority := newTLSEngine(t)

	mustInstall(t, e, gateRequest)

	before := picture(t, f, "/etc/nginx", "/var/lib/brrito/certificates", "/etc/systemd/system")

	authority.Err = errors.New("the authority could not reach box.example.com")

	_, err := e.Install(t.Context(), domainRequest(nil))
	require.ErrorContains(t, err, "could not get a certificate for box.example.com: the authority could not reach box.example.com")

	assert.Equal(t, before, picture(t, f, "/etc/nginx", "/var/lib/brrito/certificates", "/etc/systemd/system"))
	assert.Equal(t, host.UnitActive, f.Unit(gateUnit).Active)

	instance, err := repo.FindByKey(gateKey)
	require.NoError(t, err)
	assert.Empty(t, instance.Inputs["domain"])

	// The next try gets it.
	authority.Err = nil

	mustInstall(t, e, domainRequest(nil))
	assert.Contains(t, read(t, f, tlsServer), tlsChain)
}

func TestInstall_Proxy_Redirect(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))

	// Without the redirect both ports serve.
	plan, err := e.Install(t.Context(), domainRequest(map[string]string{"https_redirect": "false"}))
	require.NoError(t, err)
	assert.Equal(t, []string{"delete proxy_file " + tlsRedirect, "keep dir " + tlsRedirects}, changes(plan))
	missing(t, f, tlsRedirect)
	assert.Contains(t, read(t, f, tlsServer), tlsChain)

	plan, err = e.Install(t.Context(), domainRequest(map[string]string{"https_redirect": "true"}))
	require.NoError(t, err)
	assert.Equal(t, []string{"create proxy_file " + tlsRedirect}, changes(plan))
	assert.Len(t, authority.Asked, 1)
}

// A domain that is taken away takes https with it, and the certificate
// stays for the day the domain is back.
func TestInstall_Proxy_DomainRemoved(t *testing.T) {
	e, f, repo, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))

	req := gateRequest
	req.Set = map[string]string{"domain": ""}

	starts := f.Unit(gateUnit).Starts

	plan, err := e.Install(t.Context(), req)
	require.NoError(t, err)

	// Port 80 stops sending its requests on before 443 goes.
	assert.Equal(t, []string{
		"delete timer brrito-renew.timer",
		"delete proxy_file " + tlsRedirect,
		"keep dir " + tlsRedirects,
		"delete proxy_file " + tlsServer,
		"keep certificate " + tlsDomain,
		// Without a domain brrito asks no authority, and needs no
		// certificates to check one against.
		"keep package ca-certificates",
	}, changes(plan))

	missing(t, f, tlsServer, tlsRedirect, tlsTimer, tlsService)
	assert.NotEmpty(t, read(t, f, tlsKey))
	assert.NotContains(t, recordedOf(t, repo, gateKey), "certificate "+tlsDomain)

	plans, err := e.Renew(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plans)

	// The certificate that is there has time left, so the authority is
	// not asked for another.
	plan, err = e.Install(t.Context(), domainRequest(nil))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"create proxy_file " + tlsServer,
		"create proxy_file " + tlsRedirect,
		"create timer brrito-renew.timer",
	}, changes(plan))
	assert.Len(t, authority.Asked, 1)
	assert.Contains(t, recordedOf(t, repo, gateKey), "certificate "+tlsDomain)

	// nginx read its config again each time, and never started over: a
	// timer that comes or goes is no part of what it runs on.
	assert.Equal(t, starts, f.Unit(gateUnit).Starts)
}

func TestRemove_Proxy_Certificate(t *testing.T) {
	t.Run("kept", func(t *testing.T) {
		e, f, _, authority := newTLSEngine(t)

		mustInstall(t, e, domainRequest(nil))
		require.NoError(t, e.Remove(t.Context(), gateKey, false))

		missing(t, f, tlsServer, tlsRedirect, tlsTimer, tlsService, gateServer)
		assert.NotEmpty(t, read(t, f, tlsChain))
		assert.NotEmpty(t, read(t, f, tlsKey))

		// The next install serves with it, and a purge takes it even
		// from an install that was given no domain.
		mustInstall(t, e, domainRequest(nil))
		assert.Len(t, authority.Asked, 1)

		require.NoError(t, e.Remove(t.Context(), gateKey, false))
		mustInstall(t, e, gateRequest)
		require.NoError(t, e.Remove(t.Context(), gateKey, true))

		missing(t, f, certificatesDir, tlsAccounts, tlsChallenge, "/etc/nginx/brrito")
	})

	t.Run("purged", func(t *testing.T) {
		e, f, _, _ := newTLSEngine(t)

		mustInstall(t, e, domainRequest(nil))

		// The account with the authority is kept beside the certificates.
		require.NoError(t, f.WriteFile(accountPath, []byte("{}\n"), 0o600))

		require.NoError(t, e.Remove(t.Context(), gateKey, true))

		missing(t, f, certificatesDir, tlsAccounts, tlsChallenge, tlsServer, tlsRedirects, tlsTimer, tlsService)
	})
}

// aged puts a certificate on the machine that the authority gave so many
// days ago, for ninety.
func aged(t *testing.T, f *host.Fake, days int) {
	t.Helper()

	from := time.Now().Add(-time.Duration(days) * 24 * time.Hour)

	chain, key, err := acme.SelfSigned(tlsDomain, 100, from, from.Add(90*24*time.Hour))
	require.NoError(t, err)

	require.NoError(t, f.WriteFile(tlsChain, chain, 0o644))
	require.NoError(t, f.WriteFile(tlsKey, key, 0o600))
}

func TestRenew(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))
	mustInstall(t, e, appRequest)

	// With more than a third of its time left it is left alone.
	aged(t, f, 59)

	plans, err := e.Renew(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plans)
	assert.Len(t, authority.Asked, 1)

	aged(t, f, 61)

	old := read(t, f, tlsChain)
	unit := f.Unit(gateUnit)

	plans, err = e.Renew(t.Context())
	require.NoError(t, err)
	require.Len(t, plans, 1)
	assert.Equal(t, gateKey, plans[0].Instance.Key)
	assert.Equal(t, []string{"update certificate " + tlsDomain}, changes(plans[0]))
	assert.Len(t, authority.Asked, 2)
	assert.NotEqual(t, old, read(t, f, tlsChain))

	// nginx reads the next one, and does not start over for it.
	assert.Equal(t, unit.Starts, f.Unit(gateUnit).Starts)
	assert.Equal(t, unit.Reloads+1, f.Unit(gateUnit).Reloads)

	plans, err = e.Renew(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plans)
}

// A renewal that fails keeps the certificate that is there, which has a
// month left, for the timer's next run.
func TestRenew_AuthorityFails(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))
	aged(t, f, 61)

	old := read(t, f, tlsChain)
	authority.Err = errors.New("the authority is down")

	plans, err := e.Renew(t.Context())
	require.ErrorContains(t, err, "could not renew the certificate of instance: gate")
	require.ErrorContains(t, err, "the authority is down")
	assert.False(t, errors.IsInvalid(err))
	assert.Empty(t, plans)
	assert.Equal(t, old, read(t, f, tlsChain))
	assert.Contains(t, read(t, f, tlsServer), tlsChain)
	assert.Equal(t, host.UnitActive, f.Unit(gateUnit).Active)
}

// An apply that was killed may have written the certificate and never told
// nginx. The next one tells it, and asks the authority for nothing.
func TestInstall_Proxy_Domain_Resumed(t *testing.T) {
	e, f, repo, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))

	instance, err := repo.FindByKey(gateKey)
	require.NoError(t, err)

	_, err = openJournal(e.host, e.journalPath(gateKey), instance)
	require.NoError(t, err)

	plan, err := e.Install(t.Context(), domainRequest(nil))
	require.NoError(t, err)
	assert.Contains(t, changes(plan), "update certificate "+tlsDomain)
	assert.Len(t, authority.Asked, 1)
	assert.NotEmpty(t, read(t, f, tlsChain))
}

// registering is an authority that has brrito make an account with it before
// it gives, or refuses, a certificate, as a real one does.
type registering struct {
	*acme.Fake

	files *host.Fake
}

func (r *registering) Obtain(ctx context.Context, account, server, email, domain string) ([]byte, []byte, error) {
	if _, err := r.files.Stat(account); err != nil {
		if err := r.files.WriteFile(account, []byte(`{"server":"`+server+`"}`+"\n"), 0o600); err != nil {
			return nil, nil, err
		}
	}

	return r.Fake.Obtain(ctx, account, server, email, domain)
}

// The first install of all fails at the authority. It is undone, but the
// account the authority has on its books by then is kept for the next try.
func TestInstall_Proxy_Domain_FirstInstallFails(t *testing.T) {
	e, f, repo, authority := newTLSEngine(t)
	e.SetCertificates(&registering{Fake: authority, files: f}, "/usr/local/bin/brrito")

	authority.Err = errors.New("the authority could not reach box.example.com")

	_, err := e.Install(t.Context(), domainRequest(nil))
	require.ErrorContains(t, err, "could not get a certificate for box.example.com")

	_, err = repo.FindByKey(gateKey)
	require.ErrorIs(t, err, state.ErrNotFound)

	missing(t, f, gateServer, tlsServer, tlsChallenge, tlsDir)

	account := read(t, f, accountPath)
	assert.NotEmpty(t, account)

	info, err := f.Stat(tlsAccounts)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o700), info.Mode.Perm())

	// The next try uses it, and a purge takes it.
	authority.Err = nil

	mustInstall(t, e, domainRequest(nil))
	assert.Equal(t, account, read(t, f, accountPath))

	require.NoError(t, e.Remove(t.Context(), gateKey, true))
	missing(t, f, tlsAccounts, certificatesDir)
}

// nginx refuses the server on port 443, which comes after the certificate.
// The apply is undone, and the certificate the authority gave is kept: the
// authority counts each one, and the next try serves with it.
func TestInstall_Proxy_Domain_ServerRefused(t *testing.T) {
	e, f, _, authority, machine := newTLSMachine(t)

	mustInstall(t, e, gateRequest)

	machine.taken = true

	for range 3 {
		_, err := e.Install(t.Context(), domainRequest(nil))
		require.ErrorContains(t, err, "a duplicate default server for 0.0.0.0:443")
	}

	assert.Len(t, authority.Asked, 1)
	assert.NotEmpty(t, read(t, f, tlsChain))
	missing(t, f, tlsServer, tlsRedirect, tlsTimer)
	assert.Equal(t, host.UnitActive, f.Unit(gateUnit).Active)

	machine.taken = false

	mustInstall(t, e, domainRequest(nil))
	assert.Len(t, authority.Asked, 1)
	assert.Contains(t, read(t, f, tlsServer), tlsChain)
}

// A certificate that is gone, or whose key is another's, has nginx refuse
// the config that names it. A repair and the timer get the next one all the
// same.
func TestRepair_Proxy_CertificateGone(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))

	require.NoError(t, f.Remove(tlsChain))
	require.NoError(t, f.Remove(tlsKey))

	plan, err := e.Repair(t.Context(), gateKey)
	require.NoError(t, err)
	assert.Equal(t, []string{"create certificate " + tlsDomain}, changes(plan))
	assert.Len(t, authority.Asked, 2)

	_, key, err := acme.SelfSigned(tlsDomain, 7, time.Now(), time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.NoError(t, f.WriteFile(tlsKey, key, 0o600))

	plans, err := e.Renew(t.Context())
	require.NoError(t, err)
	require.Len(t, plans, 1)
	assert.Len(t, authority.Asked, 3)

	plan, err = e.Install(t.Context(), domainRequest(nil))
	require.NoError(t, err)
	assert.Empty(t, changes(plan))
}

// A certificate from one authority is no answer once brrito is told to ask
// another, as after a try against an authority's staging.
func TestInstall_Proxy_Domain_AuthorityChanged(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))

	first := read(t, f, tlsChain)

	plan, err := e.Install(t.Context(), domainRequest(map[string]string{"acme_server": "https://other.example.com/directory"}))
	require.NoError(t, err)
	assert.Equal(t, []string{"update certificate " + tlsDomain}, changes(plan))
	assert.Equal(t, "https://other.example.com/directory  "+tlsDomain, authority.Asked[1])
	assert.NotEqual(t, first, read(t, f, tlsChain))
}

// The timer renews, and leaves the rest of an apply that was cut off to the
// next apply: it reports no certificate it did not get.
func TestRenew_CutOff(t *testing.T) {
	e, _, repo, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))

	instance, err := repo.FindByKey(gateKey)
	require.NoError(t, err)

	_, err = openJournal(e.host, e.journalPath(gateKey), instance)
	require.NoError(t, err)

	plans, err := e.Renew(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plans)
	assert.Len(t, authority.Asked, 1)
}

// The path of brrito goes into the unit as one word, whatever is in it.
func TestInstall_Proxy_Domain_RenewService(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)
	e.SetCertificates(authority, "/opt/my tools/100%/brrito")

	mustInstall(t, e, domainRequest(nil))
	assert.Contains(t, read(t, f, tlsService), `ExecStart=/opt/my\stools/100%%/brrito renew`+"\n")
}
