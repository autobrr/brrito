//go:build e2e

package e2e

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noCACertificates is what brrito says of a download on a machine that has no
// CA certificates.
const noCACertificates = "the machine has no CA certificates to check the server against, which the ca-certificates package installs"

// TestNoCACertificates sets up a machine that has no CA certificates, as a
// minimal image comes, with one brrito apply of two apps. The first is autobrr,
// whose recipe lists no package, and brrito checks its download against the
// certificates. qui's recipe lists them, for qui's own sake.
//
// Every other test installs the certificates before brrito runs, so none of
// them sees what brrito does without.
func TestNoCACertificates(t *testing.T) {
	uses(t, "autobrr", "qui")
	t.Parallel()

	instance := launch(t)
	connected(t, instance)

	packages := []string{"ca-certificates"}

	// An image may ship the package, and others that depend on it. dpkg
	// takes the one away and leaves the rest, which apt is content with
	// again once brrito installs it.
	sh(t, instance, "dpkg --purge --force-depends ca-certificates 2>/dev/null; true")
	require.Equal(t, map[string]string{"ca-certificates": "missing"}, aptMarks(t, instance, packages))
	sh(t, instance, "! test -e "+caBundle)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	sh(t, instance, `cat >/root/brrito.toml <<'EOF'
schema = 1

[[instance]]
recipe = "autobrr"
owner  = "`+owner+`"

[[instance]]
recipe = "qui"
owner  = "`+owner+`"
EOF`)

	step(t, "apply", func(t *testing.T) {
		out := brrito(t, instance, "apply", "--config", "/root/brrito.toml")

		assertUp(t, instance, "autobrr")
		assertUp(t, instance, "qui")

		// brrito installed the certificates once, for the first app, and
		// before it downloaded anything.
		assert.Equal(t, 1, strings.Count(out, "create package ca-certificates\n"), out)
		assert.Less(t, strings.Index(out, "create package ca-certificates\n"), strings.Index(out, "create artifact "), out)

		assert.Equal(t, map[string]string{"ca-certificates": "manual"}, aptMarks(t, instance, packages))
		sh(t, instance, "test -s "+caBundle)

		// Both apps record the package as one brrito installed, so the last
		// of them hands it back.
		for _, name := range []string{"autobrr", "qui"} {
			assert.Equal(t, "1", sh(t, instance, `grep --count '"installed_by_brrito": *true' /var/lib/brrito/instances/`+owner+`/`+name+`/state.json || true`), name)
		}

		assert.Regexp(t, `(?m)^`+owner+`/autobrr \S+ is up to date$`, brrito(t, instance, "apply"))
		brrito(t, instance, "doctor")
	})

	step(t, "remove", func(t *testing.T) {
		// The package stays for as long as an app needs it.
		brrito(t, instance, "remove", "autobrr", "--purge")
		assert.Equal(t, map[string]string{"ca-certificates": "manual"}, aptMarks(t, instance, packages))

		brrito(t, instance, "remove", "qui", "--purge")
		assert.Equal(t, map[string]string{"ca-certificates": "auto"}, aptMarks(t, instance, packages))
		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
	})

	// The package can be there without a certificate in it, as after an
	// admin turned every one off. A download then fails, and says why.
	step(t, "no_certificates", func(t *testing.T) {
		// The store keeps a release for the next install, which would
		// need no download.
		sh(t, instance, "rm -rf /opt/brrito/store /var/lib/brrito/cache /etc/ssl/certs/*")

		res, err := runBrrito(t, instance, "install", "autobrr", "--owner", owner)
		require.Error(t, err, "stdout: %s", res.Stdout)
		assert.Contains(t, res.Stderr, noCACertificates)
		assert.Contains(t, res.Stderr, "certificate signed by unknown authority")
		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))

		sh(t, instance, "update-ca-certificates --fresh >/dev/null")

		brrito(t, instance, "install", "autobrr", "--owner", owner)
		assertUp(t, instance, "autobrr")
	})
}
