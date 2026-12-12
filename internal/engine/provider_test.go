package engine

import (
	"testing"

	"github.com/autobrr/bale/internal/proxy"
	"github.com/autobrr/bale/internal/recipe"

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

	// A recipe that parses names a kind bale knows, so this takes one made
	// by hand.
	odd := *gate
	odd.Proxy = &recipe.Proxy{Type: "traefik"}

	_, err = provider(&odd)
	require.EqualError(t, err, "recipe gate is a proxy of type 'traefik', which this bale does not know")
}

// State records a file of the proxy's with the unit the proxy runs as, and
// the proxy of the catalog that runs as it says how its config is checked.
func TestProxyCheck(t *testing.T) {
	e, _, _ := newGateEngine(t, true)

	assert.Equal(t, "/usr/sbin/nginx -t -q", e.proxyCheck(gateUnit).String())

	// The unit of an app that is no proxy, and one no recipe names.
	assert.Empty(t, e.proxyCheck("bale-app.service").Name)
	assert.Empty(t, e.proxyCheck("apache2.service").Name)
}
