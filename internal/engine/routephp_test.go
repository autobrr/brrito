package engine

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	phpUnit  = "/etc/systemd/system/brrito-phpdemo.service"
	phpRoute = gateRoutes + "/phpdemo.conf"
	phpLink  = testStateDir + "/instances/ze0s/phpdemo/current"
)

var (
	phpKey     = state.Key{Owner: "ze0s", Name: "phpdemo"}
	phpRequest = Request{Recipe: "phpdemo", Owner: "ze0s"}
)

// newPHPEngine returns an engine on a machine of a release, with a proxy
// installed and a catalog that has the app of the PHP route's own test: a
// tree of PHP files, and the release's PHP-FPM.
func newPHPEngine(t *testing.T, osReleaseFile string) (*Engine, *host.Fake) {
	t.Helper()

	e, f, _ := newGateEngine(t, true)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"gate/recipe.toml":      {Data: []byte(gateRecipe)},
		"phpdemo/recipe.toml":   {Data: []byte(phpRecipe)},
		"phpdemo/versions.lock": {Data: []byte(phpLock)},
	})
	require.NoError(t, err)

	e.recipes = c

	for _, name := range []string{"php8.1-fpm", "php8.2-fpm", "php8.3-fpm", "php8.4-fpm", "php8.5-fpm"} {
		f.AddMirrorPackage(name)
	}

	f.ListenSocket("/run/brrito-phpdemo/php.sock")

	if osReleaseFile != "" {
		require.NoError(t, f.WriteFile(osRelease, []byte(osReleaseFile), 0o644))
	}

	_, err = e.Install(t.Context(), gateRequest)
	require.NoError(t, err)

	return e, f
}

// A recipe's values per release reach its templates as the machine's
// release has them, and its PHP route reaches the proxy with the directory
// the recipe names, as a whole path.
func TestInstall_RoutePHP(t *testing.T) {
	tests := []struct {
		name      string
		osRelease string
		php       string
	}{
		{name: "debian", osRelease: debian12, php: "8.2"},
		{name: "ubuntu", osRelease: ubuntu24, php: "8.3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f := newPHPEngine(t, tt.osRelease)

			plan, err := e.Install(t.Context(), phpRequest)
			require.NoError(t, err)
			assert.Contains(t, summary(plan), "create package php"+tt.php+"-fpm")
			assert.Contains(t, summary(plan), "create proxy_file "+phpRoute)

			assert.Contains(t, read(t, f, phpUnit), "ExecStart="+phpLink+"/bin/phpdemo-fpm "+tt.php+" "+phpLink+"/files/fpm.conf\n")

			// PHP-FPM gets a directory of the unit's for its socket, and is
			// told who the proxy runs as.
			unit := read(t, f, phpUnit)
			assert.Contains(t, unit, "RuntimeDirectory=brrito-phpdemo\nRuntimeDirectoryMode=0711\n")
			assert.Contains(t, unit, `Environment="PHPDEMO_SOCKET=/run/brrito-phpdemo/php.sock"`+"\n")
			assert.Contains(t, unit, `Environment="PHPDEMO_PROXY=`+proxy.Nginx{}.User()+`"`+"\n")

			want, err := proxy.Nginx{}.Route(proxy.Route{
				Instance:  "phpdemo",
				BasicAuth: true,
				SkipAuth:  []string{"/api"},
				PHP:       &proxy.PHP{Root: phpLink + "/files/www", Socket: "/run/brrito-phpdemo/php.sock", Deny: []string{"/conf", "/uploads"}},
			})
			require.NoError(t, err)
			assert.Equal(t, want.Content, read(t, f, phpRoute))

			plan, err = e.Doctor(t.Context(), phpKey)
			require.NoError(t, err)
			assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))

			// The login goes off as it does on any route.
			open := phpRequest
			open.Set = map[string]string{"basic_auth": "false"}

			_, err = e.Install(t.Context(), open)
			require.NoError(t, err)
			assert.NotContains(t, read(t, f, phpRoute), "auth_basic")
			assert.Contains(t, read(t, f, phpRoute), "alias "+phpLink+"/files/www/;")

			// The route goes with the app.
			require.NoError(t, e.Remove(t.Context(), phpKey, false))

			_, err = f.Lstat(phpRoute)
			require.Error(t, err)
		})
	}
}

// A recipe with values per release needs the machine's release to be one
// of them, and says so before it changes anything.
func TestPlan_Release_Errors(t *testing.T) {
	tests := []struct {
		name      string
		osRelease string
		wantErr   string
	}{
		{
			name:    "no_os_release",
			wantErr: "could not read the machine's release",
		},
		{
			name:      "release_brrito_does_not_support",
			osRelease: "ID=debian\nVERSION_ID=\"11\"\n",
			wantErr:   "could not use recipe phpdemo: release values are set for debian-12, debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, and not for this machine's release debian-11",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f := newPHPEngine(t, tt.osRelease)

			_, err := e.Plan(t.Context(), phpRequest)
			require.ErrorContains(t, err, tt.wantErr)

			_, err = f.Lstat(phpUnit)
			require.Error(t, err)
		})
	}
}

// A recipe that sets no value per release asks nothing of the machine: the
// demo app installs with no os-release.
func TestInstall_NoRelease(t *testing.T) {
	e, _ := newPHPEngine(t, "")
	e.recipes = gateCatalog(t, gateRecipe)

	_, err := e.Install(t.Context(), appRequest)
	require.NoError(t, err)
}

// An app whose proxy leaves is told of no proxy's user, and keeps the socket
// to its owner.
func TestRemove_RoutePHP_Proxy(t *testing.T) {
	e, f := newPHPEngine(t, debian12)

	_, err := e.Install(t.Context(), phpRequest)
	require.NoError(t, err)
	require.Contains(t, read(t, f, phpUnit), "PHPDEMO_PROXY=")

	require.NoError(t, e.Remove(t.Context(), gateKey, false))

	unit := read(t, f, phpUnit)
	assert.NotContains(t, unit, "PHPDEMO_PROXY")
	assert.Contains(t, unit, `Environment="PHPDEMO_SOCKET=/run/brrito-phpdemo/php.sock"`+"\n")

	_, err = f.Lstat(phpRoute)
	require.Error(t, err)
}

// phpGuarded is the PHP app as one with no login of its own, whose package
// starts a PHP-FPM the app has no use for.
func phpGuarded(t *testing.T) *catalog.Catalog {
	t.Helper()

	const skip = "[route]\nskip_auth = [\"/api\"]\n"
	require.Contains(t, phpRecipe, skip)

	guarded := strings.Replace(phpRecipe, skip, "[apt.stop]\n\"php8.2-fpm\" = \"php8.2-fpm.service\"\n\n[route]\nrequire_auth = true\n", 1)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"gate/recipe.toml":      {Data: []byte(gateRecipe)},
		"phpdemo/recipe.toml":   {Data: []byte(guarded)},
		"phpdemo/versions.lock": {Data: []byte(phpLock)},
	})
	require.NoError(t, err)

	return c
}

// An app with no login of its own keeps the proxy's, whatever its instance
// asks for or had.
func TestInstall_Route_RequireAuth(t *testing.T) {
	open := phpRequest
	open.Set = map[string]string{"basic_auth": "false"}

	t.Run("refused", func(t *testing.T) {
		e, f := newPHPEngine(t, debian12)
		e.recipes = phpGuarded(t)

		f.ShipUnit("php8.2-fpm", "php8.2-fpm.service", true)

		_, err := e.Install(t.Context(), open)
		require.EqualError(t, err, "recipe phpdemo has no login of its own, so basic_auth cannot be false: its route would be open to anyone who reaches the proxy")
		assert.True(t, errors.IsInvalid(err))

		_, err = f.Lstat(phpUnit)
		require.Error(t, err, "nothing was installed")

		asked := phpRequest
		asked.Set = map[string]string{"basic_auth": "true"}

		_, err = e.Install(t.Context(), asked)
		require.NoError(t, err)
		assert.Contains(t, read(t, f, phpRoute), "auth_basic")

		// And not on a change to the installed one either.
		_, err = e.Install(t.Context(), open)
		require.ErrorContains(t, err, "basic_auth cannot be false")
		assert.Contains(t, read(t, f, phpRoute), "auth_basic")
	})

	t.Run("an_instance_that_had_it_off_gets_it_back", func(t *testing.T) {
		e, f := newPHPEngine(t, debian12)

		_, err := e.Install(t.Context(), open)
		require.NoError(t, err)
		require.NotContains(t, read(t, f, phpRoute), "auth_basic")

		e.recipes = phpGuarded(t)

		plan, err := e.Doctor(t.Context(), phpKey)
		require.NoError(t, err)
		assert.Contains(t, summary(plan), "update proxy_file "+phpRoute)

		_, err = e.Repair(t.Context(), phpKey)
		require.NoError(t, err)
		assert.Contains(t, read(t, f, phpRoute), "auth_basic")
	})
}

// The service a package starts by itself is stopped where brrito installs
// the package, and left alone where the machine had it.
func TestInstall_AptStop(t *testing.T) {
	const fpm = "php8.2-fpm.service"

	t.Run("installed_by_brrito", func(t *testing.T) {
		e, f := newPHPEngine(t, debian12)
		e.recipes = phpGuarded(t)

		f.ShipUnit("php8.2-fpm", fpm, true)

		_, err := e.Install(t.Context(), phpRequest)
		require.NoError(t, err)
		assert.Equal(t, host.UnitInactive, f.Unit(fpm).Active)
		assert.False(t, f.Unit(fpm).Enabled)

		// The admin starts it for a site of their own, and keeps it.
		require.NoError(t, f.EnableUnit(t.Context(), fpm))
		require.NoError(t, f.StartUnit(t.Context(), fpm))

		_, err = e.Repair(t.Context(), phpKey)
		require.NoError(t, err)
		assert.Equal(t, host.UnitActive, f.Unit(fpm).Active)
		assert.True(t, f.Unit(fpm).Enabled)
	})

	t.Run("on_the_machine_before", func(t *testing.T) {
		e, f := newPHPEngine(t, debian12)
		e.recipes = phpGuarded(t)

		f.ShipUnit("php8.2-fpm", fpm, true)
		require.NoError(t, f.UpdatePackageLists(t.Context()))
		require.NoError(t, f.InstallPackages(t.Context(), []string{"php8.2-fpm"}))

		_, err := e.Install(t.Context(), phpRequest)
		require.NoError(t, err)
		assert.Equal(t, host.UnitActive, f.Unit(fpm).Active)
		assert.True(t, f.Unit(fpm).Enabled)
	})
}
