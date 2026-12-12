package engine

import (
	"io/fs"
	"slices"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/recipe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProvider(t *testing.T) {
	e, _, _ := newGateEngine(t, true)

	gate, err := e.recipes.FindByName("gate")
	require.NoError(t, err)

	p, err := provider(gate)
	require.NoError(t, err)
	assert.Equal(t, proxy.Nginx{}, p)

	app, err := e.recipes.FindByName("app")
	require.NoError(t, err)

	_, err = provider(app)
	require.EqualError(t, err, "recipe app is no proxy")

	// A recipe that parses names a kind brrito knows, so this takes one made
	// by hand.
	odd := *gate
	odd.Proxy = &recipe.Proxy{Type: "traefik"}

	_, err = provider(&odd)
	require.EqualError(t, err, "recipe gate is a proxy of type 'traefik', which this brrito does not know")
}

// State records a file of the proxy's with the unit the proxy runs as, and
// the proxy of the catalog that runs as it says how its config is checked.
func TestProxyCheck(t *testing.T) {
	e, _, _ := newGateEngine(t, true)

	assert.Equal(t, "/usr/sbin/nginx -t -q", e.proxyCheck(gateUnit).Command.String())

	// The unit of an app that is no proxy, and one no recipe names.
	assert.Empty(t, e.proxyCheck("brrito-app.service").Command.Name)
	assert.Empty(t, e.proxyCheck("apache2.service").Command.Name)
}

// A proxy runs as the unit its package ships, or as the one brrito writes for
// it, and a route is recorded with that unit either way.
func TestServing(t *testing.T) {
	e, _, _ := newGateEngine(t, true)

	gate, err := e.recipes.FindByName("gate")
	require.NoError(t, err)

	packaged, err := e.serving(gate)
	require.NoError(t, err)
	assert.Equal(t, gateUnit, packaged.unit)
	assert.Equal(t, "/usr/sbin/nginx -t -q", packaged.check.Command.String())
	assert.Equal(t, "nginx: [emerg] broken", packaged.check.Refusal("nginx: [emerg] broken\n"))

	// A recipe that names no unit has brrito write one.
	written := *gate
	written.Service = &recipe.Service{}

	own, err := e.serving(&written)
	require.NoError(t, err)
	assert.Equal(t, "brrito-gate.service", own.unit)

	// nginx's package turns on a site of its own, and brrito gets its
	// certificate. Neither is asked of every kind of proxy.
	_, ok := packaged.proxyProvider.(sited)
	assert.True(t, ok)

	_, ok = packaged.proxyProvider.(certified)
	assert.True(t, ok)
}

// Every resource of a proxy's config carries the check of its proxy, the
// ones an apply builds and the ones read back from state. The tests below
// count the times nginx is asked: a resource that lost its check asks
// nothing, and nothing else on the fake machine shows that.

// A first install asks once for each change to the config: the package's
// site turned off, the login and the server.
func TestInstall_Proxy_TestsEachChange(t *testing.T) {
	e, f, _ := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)
	assert.Equal(t, 3, nginxTests(f))

	// An apply that changes nothing asks nothing.
	mustInstall(t, e, gateRequest)
	assert.Equal(t, 3, nginxTests(f))

	// The package's site came back, as after the package was installed
	// again. The site that state records is turned off once more, and
	// nginx is asked about the config without it.
	require.NoError(t, f.Symlink(gateDefault, gateSite))

	mustInstall(t, e, gateRequest)
	assert.Equal(t, 4, nginxTests(f))

	_, err := f.Lstat(gateSite)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// A remove reads what it takes away from state. nginx is asked about the
// config without the route of an app that goes, and about each file of a
// proxy that goes.
func TestRemove_Proxy_TestsEachChange(t *testing.T) {
	e, f, _, _ := newTLSEngine(t)

	mustInstall(t, e, domainRequest(nil))
	mustInstall(t, e, appRequest)

	before := nginxTests(f)

	require.NoError(t, e.Remove(t.Context(), appKey, false))
	assert.Equal(t, 1, nginxTests(f)-before, "the route")

	before = nginxTests(f)

	require.NoError(t, e.Remove(t.Context(), gateKey, false))
	assert.Equal(t, 6, nginxTests(f)-before, "the redirect, the server on port 443, the server, the login, and the site twice: as the config is, and with the site back on")
}

// The config is tested before the authority is asked. One that nginx
// refuses would keep it from reading the certificate, so brrito asks for
// none.
func TestInstall_Proxy_Domain_ConfigRefused(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)

	mustInstall(t, e, gateRequest)

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name != "/usr/sbin/nginx" {
			return host.Result{}, nil
		}

		return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] unknown directive \"sevrer\" in /etc/nginx/conf.d/mine.conf:1\n"}, nil
	})

	_, err := e.Install(t.Context(), domainRequest(nil))
	require.ErrorContains(t, err, "nginx refuses its config with what is there now, so brrito asks for no certificate")
	assert.Empty(t, authority.Asked)
	missing(t, f, tlsDir, tlsServer)
}

// An apply that is undone reads the certificate it changed from its
// journal, puts back the one from before, and has nginx test its config
// with it before nginx is told to read it.
func TestInstall_Proxy_Domain_UndoneTestsCertificate(t *testing.T) {
	e, f, _, authority := newTLSEngine(t)

	mustInstall(t, e, domainRequest(map[string]string{"https_redirect": "false"}))

	first := read(t, f, tlsChain)

	// What nginx found for a certificate each time it was asked. It
	// refuses the redirect, which comes after the certificate.
	var tested []string

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name != "/usr/sbin/nginx" {
			return host.Result{}, nil
		}

		tested = append(tested, read(t, f, tlsChain))

		if _, err := f.Lstat(tlsRedirect); err == nil {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] \"if\" directive is not allowed here in " + tlsRedirect + ":2\n"}, nil
		}

		return host.Result{}, nil
	})

	// The other authority gives a certificate with too little time left to
	// keep, so the undo has one to put back.
	authority.Now = func() time.Time { return time.Now().Add(-80 * 24 * time.Hour) }

	_, err := e.Install(t.Context(), domainRequest(map[string]string{
		"acme_server":    "https://other.example.com/directory",
		"https_redirect": "true",
	}))
	require.ErrorContains(t, err, "directive is not allowed here")

	assert.Len(t, authority.Asked, 2)
	assert.Equal(t, first, read(t, f, tlsChain))
	missing(t, f, tlsRedirect)

	require.NotEmpty(t, tested)
	assert.True(t, slices.ContainsFunc(tested, func(chain string) bool { return chain != first }), "nginx read the certificate of the other authority")
	assert.Equal(t, first, tested[len(tested)-1], "the last test is of the certificate that came back")
}
