package engine

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	gateUnit    = "nginx.service"
	gateSite    = "/etc/nginx/sites-enabled/default"
	gateDefault = "/etc/nginx/sites-available/default"
	gateServer  = "/etc/nginx/conf.d/brrito.conf"
	gateLogins  = "/etc/nginx/brrito/htpasswd"
	gateRoutes  = "/etc/nginx/brrito/routes"
	appRoute    = gateRoutes + "/app.conf"
	appUnit     = "/etc/systemd/system/brrito-app.service"
)

var (
	gateKey     = state.Key{Name: "gate"}
	gateRequest = Request{Recipe: "gate"}
	appKey      = state.Key{Owner: "ze0s", Name: "app"}
	appRequest  = Request{Recipe: "app", Owner: "ze0s"}
)

// gateRecipe is a proxy: nginx from its package, with the login brrito puts
// in front of the routes.
const gateRecipe = `
schema      = 1
name        = "gate"
description = "The proxy in front of the apps"
provides    = ["proxy"]

[inputs.user]
type    = "string"
default = "brrito"

[secrets.password]
form = "bcrypt"

[source]
default = "package"

[source.package]
name = "nginx"

[service]
unit = "nginx.service"

[proxy]
type = "nginx"
`

// appRecipe is the demo app with a route, told its base URL in the unit's
// environment and checked under it.
func appRecipe(t *testing.T) string {
	t.Helper()

	text := demoRecipe + "\n[route]\nport = \"{{inputs.port}}\"\n"

	for old, replacement := range map[string]string{
		`name        = "demo"`:                      `name        = "app"`,
		`DEMO_HOST   = "{{inputs.host}}"`:           `DEMO_BASE   = "{{base_url}}/"`,
		`http = "/healthz"`:                         `http = "{{base_url}}/healthz"`,
		`[source.prebuilt]` + "\nbins = [\"demo\"]": "[source.prebuilt]\nbins = [\"demo\"]",
	} {
		require.Contains(t, text, old)

		text = strings.Replace(text, old, replacement, 1)
	}

	return text
}

// gateHost is a machine whose nginx package does what the real one does on
// an install: it turns its default site on.
type gateHost struct {
	*host.Fake
}

func (h *gateHost) InstallPackages(ctx context.Context, names []string) error {
	if err := h.Fake.InstallPackages(ctx, names); err != nil {
		return err
	}

	if _, err := h.Lstat(gateDefault); errors.Is(err, fs.ErrNotExist) {
		if err := h.MkdirAll("/etc/nginx/sites-available", 0o755); err != nil {
			return err
		}

		if err := h.MkdirAll("/etc/nginx/sites-enabled", 0o755); err != nil {
			return err
		}

		if err := h.WriteFile(gateDefault, []byte("server { listen 80 default_server; }\n"), 0o644); err != nil {
			return err
		}

		return h.Symlink(gateDefault, gateSite)
	}

	return nil
}

// gateCatalog is a catalog of a proxy, an app with a route and the demo
// app, which has none.
func gateCatalog(t *testing.T, gate string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"gate/recipe.toml":            {Data: []byte(gate)},
		"app/recipe.toml":             {Data: []byte(appRecipe(t))},
		"app/versions.lock":           {Data: []byte(demoLock)},
		"app/templates/config.toml":   {Data: []byte("port = {{inputs.port}}\n")},
		"app/templates/managed.conf":  {Data: []byte("peer_port={{inputs.peer_port}}\n")},
		"demo/recipe.toml":            {Data: []byte(demoRecipe)},
		"demo/versions.lock":          {Data: []byte(demoLock)},
		"demo/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"demo/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
	})
	require.NoError(t, err)

	return c
}

// newGateEngine returns an engine on a machine whose mirrors offer nginx,
// with a catalog of a proxy, an app with a route and the demo app, which
// has none. started says whether the package's scripts start nginx.
//
// Its nginx refuses what the real one does: two default servers, which is
// brrito's server next to the package's site, and a file that says "broken".
func newGateEngine(t *testing.T, started bool) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	e.host = &gateHost{Fake: f}

	e.recipes = gateCatalog(t, gateRecipe)

	f.AddUser(host.User{Name: "www-data", UID: 33, GID: 33, Home: "/var/www"})
	f.AddMirrorPackage("nginx")
	f.ShipUnit("nginx", gateUnit, started)

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.String() != "/usr/sbin/nginx -t -q" {
			return host.Result{}, nil
		}

		_, site := f.Lstat(gateSite)
		_, server := f.Lstat(gateServer)

		if site == nil && server == nil {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] a duplicate default server for 0.0.0.0:80 in " + gateServer + ":9\n"}, nil
		}

		if data, err := f.ReadFile(appRoute); err == nil && server == nil && strings.Contains(string(data), "7999") {
			return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] broken in " + appRoute + ":3\n"}, nil
		}

		return host.Result{}, nil
	})

	f.OnHTTP(func(string) (int, error) { return 200, nil })

	return e, f, repo
}

// nginxTests counts the times nginx was asked to test its config.
func nginxTests(f *host.Fake) int {
	n := 0

	for _, cmd := range f.Commands() {
		if cmd.Name == "/usr/sbin/nginx" {
			n++
		}
	}

	return n
}

func read(t *testing.T, f *host.Fake, name string) string {
	t.Helper()

	data, err := f.ReadFile(name)
	require.NoError(t, err)

	return string(data)
}

func TestInstall_Proxy(t *testing.T) {
	for _, started := range []bool{true, false} {
		t.Run("started_by_the_package_"+map[bool]string{false: "no", true: "yes"}[started], func(t *testing.T) {
			e, f, repo := newGateEngine(t, started)

			plan, err := e.Install(t.Context(), gateRequest)
			require.NoError(t, err)

			// The site goes off before the server that takes its place.
			want := []string{
				"create file " + testStateDir + "/secrets/@machine/gate.json",
				"create package nginx",
				"create dir /etc/nginx/brrito",
				"create dir " + gateRoutes,
				"create disabled_site " + gateSite,
				"create proxy_file " + gateLogins,
				"create proxy_file " + gateServer,
				"create unit " + gateUnit,
			}
			assert.Equal(t, want, summary(plan))
			assert.Equal(t, []string{"password"}, plan.Secrets)
			assert.Empty(t, plan.Route)

			_, err = f.Lstat(gateSite)
			require.ErrorIs(t, err, fs.ErrNotExist)

			assert.Contains(t, read(t, f, gateServer), "include /etc/nginx/brrito/routes/*.conf;")
			assert.Regexp(t, `^brrito:\$2a\$10\$[./A-Za-z0-9]{53}\n$`, read(t, f, gateLogins))

			// The hash is for root and for nginx's workers, and no one else.
			info, err := f.Stat(gateLogins)
			require.NoError(t, err)
			assert.Equal(t, fs.FileMode(0o640), info.Mode.Perm())
			assert.Equal(t, [2]int{0, 33}, [2]int{info.UID, info.GID})

			unit := f.Unit(gateUnit)
			assert.Equal(t, host.UnitActive, unit.Active)
			assert.Equal(t, 1, unit.Starts, "nginx reads its config again, and never starts over for it")

			if started {
				// Once for the site, the logins and the server each.
				assert.Equal(t, 3, unit.Reloads)
			} else {
				assert.Zero(t, unit.Reloads, "a unit that has yet to start reads the config when it does")
			}

			instance, err := repo.FindByKey(gateKey)
			require.NoError(t, err)
			assert.Equal(t, map[string]string{"user": "brrito"}, instance.Inputs)

			// The password the user logs in with is the one brrito secret
			// prints, and nginx has its hash.
			secrets, err := e.Secrets(gateKey)
			require.NoError(t, err)
			assert.NotEmpty(t, secrets["password"])
			assert.NotContains(t, read(t, f, gateLogins), secrets["password"])

			// A second apply finds nothing to do, and asks nginx nothing.
			asked, reloads := nginxTests(f), unit.Reloads

			plan, err = e.Install(t.Context(), gateRequest)
			require.NoError(t, err)
			assert.False(t, plan.Changes(), summary(plan))
			assert.Equal(t, asked, nginxTests(f))
			assert.Equal(t, reloads, f.Unit(gateUnit).Reloads)
		})
	}
}

func TestInstall_Proxy_Login(t *testing.T) {
	e, f, _ := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)

	before := read(t, f, gateLogins)

	// Another user keeps the password, whose hash stays as it is.
	req := gateRequest
	req.Set = map[string]string{"user": "ze0s"}

	plan, err := e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, "update proxy_file "+gateLogins, strings.Join(changes(plan), "\n"))
	assert.Equal(t, "ze0s:"+strings.TrimPrefix(before, "brrito:"), read(t, f, gateLogins))
	assert.Equal(t, 1, f.Unit(gateUnit).Starts)

	// A name that would end the line of the file, or split it, is refused.
	for _, user := range []string{"a:b", "a b", "", "a\nb"} {
		req.Set = map[string]string{"user": user}

		_, err = e.Plan(t.Context(), req)
		require.Error(t, err, "%q", user)
		assert.True(t, errors.IsInvalid(err), "%q", user)
	}

	req.Set = map[string]string{"user": "a:b"}

	_, err = e.Plan(t.Context(), req)
	require.ErrorContains(t, err, "invalid user 'a:b' for the proxy's login")

	req.Set = map[string]string{"basic_auth": "false"}

	_, err = e.Plan(t.Context(), req)
	require.ErrorContains(t, err, "recipe gate has no input or variant 'basic_auth'")

	// The password is given as any secret is, and kept from then on.
	e, f, _ = newGateEngine(t, true)

	req = gateRequest
	req.Secrets = map[string]string{"password": "correct horse"}

	mustInstall(t, e, req)

	secrets, err := e.Secrets(gateKey)
	require.NoError(t, err)
	assert.Equal(t, "correct horse", secrets["password"])
	assert.NotContains(t, read(t, f, gateLogins), "correct horse")
}

// changes lists the steps of a plan that change the machine.
func changes(plan *Plan) []string {
	var lines []string

	for _, step := range plan.Steps {
		if step.Action != ActionNone {
			lines = append(lines, step.Action.String()+" "+step.Kind+" "+step.ID)
		}
	}

	return lines
}

func TestRemove_Proxy(t *testing.T) {
	for _, purge := range []bool{false, true} {
		t.Run(map[bool]string{false: "kept", true: "purged"}[purge], func(t *testing.T) {
			e, f, repo := newGateEngine(t, true)

			mustInstall(t, e, gateRequest)
			mustInstall(t, e, appRequest)
			mustInstall(t, e, demoRequest)

			events := listen(e)

			require.NoError(t, e.Remove(t.Context(), gateKey, purge))

			// The machine serves what it did before brrito.
			target, err := f.Readlink(gateSite)
			require.NoError(t, err)
			assert.Equal(t, gateDefault, target)

			for _, name := range []string{gateServer, gateLogins, appRoute} {
				_, err = f.Lstat(name)
				require.ErrorIs(t, err, fs.ErrNotExist, name)
			}

			_, err = repo.FindByKey(gateKey)
			require.ErrorIs(t, err, state.ErrNotFound)

			// The app gave its route up first, and was told so. The app
			// with no route was left alone.
			assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/"`)
			assert.NotContains(t, recordedOf(t, repo, appKey), "proxy_file "+appRoute)
			assert.IsIncreasing(t, []int{
				slices.Index(*events, "step delete proxy_file "+appRoute),
				slices.Index(*events, "step delete proxy_file "+gateServer),
			})
			assert.NotContains(t, strings.Join(*events, "\n"), "brrito-demo.service")

			plan, err := e.Install(t.Context(), appRequest)
			require.NoError(t, err)
			assert.Empty(t, changes(plan))
			assert.Empty(t, plan.Route)
			assert.Equal(t, "http://127.0.0.1:7474/healthz", plan.Health)
		})
	}
}

// An app that does not come up without its route keeps it, and the proxy
// stays as it was.
func TestRemove_Proxy_RouteStays(t *testing.T) {
	e, f, repo := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)
	mustInstall(t, e, appRequest)

	second := Request{Recipe: "app", Owner: "ze0s", Name: "app2"}

	plan, err := e.Install(t.Context(), second)
	require.NoError(t, err)

	route := read(t, f, gateRoutes+"/app2.conf")
	recorded := recordedOf(t, repo, gateKey)

	// The second app answers under its route and nowhere else.
	unrouted := strings.Replace(plan.Health, "/app2/", "/", 1)
	require.NotEqual(t, plan.Health, unrouted)

	// Long enough for the first app to be asked under the race detector.
	e.healthTimeout = 500 * time.Millisecond

	f.OnHTTP(func(url string) (int, error) {
		if url == unrouted {
			return 503, nil
		}

		return 200, nil
	})

	err = e.Remove(t.Context(), gateKey, false)
	require.ErrorContains(t, err, "could not remove instance: gate: brrito apply puts back the route of ze0s/app: repair or remove ze0s/app2 first: could not take away the route of instance: ze0s/app2: instance ze0s/app2 did not become healthy within 500ms")

	_, untouched := errors.AsType[*UntouchedError](err)
	assert.True(t, untouched)

	_, hook := errors.AsType[*HookError](err)
	assert.False(t, hook)

	assert.Equal(t, route, read(t, f, gateRoutes+"/app2.conf"))
	assert.Contains(t, read(t, f, "/etc/systemd/system/brrito-app2.service"), `Environment="DEMO_BASE=/app2/"`)
	assert.Equal(t, recorded, recordedOf(t, repo, gateKey))
	assert.Contains(t, read(t, f, gateServer), "include /etc/nginx/brrito/routes/*.conf;")

	// The first app gave its route up before that, and an apply puts it
	// back.
	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/"`)

	plan, err = e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.Equal(t, "/app/", plan.Route)

	// A canceled remove has no app to repair.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err = e.Remove(ctx, gateKey, false)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), "repair or remove")
}

// A hook that fails on an app leaves its apply in place, so the route is
// gone and the proxy goes too. The hook is what the remove reports.
func TestRemove_Proxy_HookFails(t *testing.T) {
	e, f, repo := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)
	mustInstall(t, e, appRequest)

	// The recipe gains a hook, which has yet to run.
	c, err := catalog.NewCatalog(fstest.MapFS{
		"gate/recipe.toml":           {Data: []byte(gateRecipe)},
		"app/recipe.toml":            {Data: []byte(appRecipe(t) + "\n[hooks.post_install]\nscript = \"hooks/set-login.sh\"\n")},
		"app/versions.lock":          {Data: []byte(demoLock)},
		"app/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"app/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
		"app/hooks/set-login.sh":     {Data: []byte(hookScript)},
	})
	require.NoError(t, err)

	e.recipes = c

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name == "/bin/bash" {
			return host.Result{Stderr: "boom\n", ExitCode: 7}, nil
		}

		return host.Result{}, nil
	})

	err = e.Remove(t.Context(), gateKey, false)
	require.ErrorContains(t, err, "applied instance ze0s/app, whose hook runs again at the next install or repair")

	_, hook := errors.AsType[*HookError](err)
	assert.True(t, hook)

	_, untouched := errors.AsType[*UntouchedError](err)
	assert.False(t, untouched)

	_, err = repo.FindByKey(gateKey)
	require.ErrorIs(t, err, state.ErrNotFound)

	for _, name := range []string{gateServer, appRoute} {
		_, err = f.Lstat(name)
		require.ErrorIs(t, err, fs.ErrNotExist, name)
	}

	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/"`)
}

// An app the proxy never served is left alone by its remove, unless an
// apply of the app was cut off: state may then be ahead of what it runs on.
func TestRemove_Proxy_Unrouted(t *testing.T) {
	for _, cutOff := range []bool{false, true} {
		t.Run(map[bool]string{false: "whole", true: "cut_off"}[cutOff], func(t *testing.T) {
			e, f, repo := newGateEngine(t, true)

			mustInstall(t, e, appRequest)
			mustInstall(t, e, gateRequest)

			if cutOff {
				instance, err := repo.FindByKey(appKey)
				require.NoError(t, err)

				_, err = openJournal(e.host, e.journalPath(appKey), instance)
				require.NoError(t, err)
			}

			starts := f.Unit("brrito-app.service").Starts

			require.NoError(t, e.Remove(t.Context(), gateKey, false))

			want := starts
			if cutOff {
				want++
			}

			assert.Equal(t, want, f.Unit("brrito-app.service").Starts)
		})
	}
}

// A proxy an earlier brrito installed has its package and no server of
// brrito's. It serves no route until its own apply gives it one.
func TestInstall_Routed_ProxyWithoutServer(t *testing.T) {
	e, f, repo := newGateEngine(t, true)

	plan, err := e.Install(t.Context(), gateRequest)
	require.NoError(t, err)
	assert.True(t, plan.StartsProxy())

	plan, err = e.Install(t.Context(), gateRequest)
	require.NoError(t, err)
	assert.False(t, plan.StartsProxy())

	// State as that brrito left it: the package and its unit.
	instance, err := repo.FindByKey(gateKey)
	require.NoError(t, err)

	instance.Resources = slices.DeleteFunc(instance.Resources, func(r state.Resource) bool {
		return r.Kind == resource.KindProxyFile || r.Kind == resource.KindDisabledSite || r.Kind == resource.KindDir
	})
	require.NoError(t, repo.Store(instance))
	require.NoError(t, f.Remove(gateServer))

	plan, err = e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.Empty(t, plan.Route)
	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/"`)

	_, err = f.Lstat(appRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)

	plan, err = e.Install(t.Context(), gateRequest)
	require.NoError(t, err)
	assert.True(t, plan.StartsProxy())

	plan, err = e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.Equal(t, "/app/", plan.Route)
}

// An apply that was killed may have written a file of the proxy's and never
// told it. The apply that picks up its journal tells the proxy of each.
func TestInstall_Proxy_Resumed(t *testing.T) {
	e, f, repo := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)

	instance, err := repo.FindByKey(gateKey)
	require.NoError(t, err)

	_, err = openJournal(e.host, e.journalPath(gateKey), instance)
	require.NoError(t, err)

	tests, reloads := nginxTests(f), f.Unit(gateUnit).Reloads

	plan, err := e.Install(t.Context(), gateRequest)
	require.NoError(t, err)
	assert.Equal(t, []string{"update proxy_file " + gateLogins, "update proxy_file " + gateServer, "update unit " + gateUnit}, changes(plan))

	// The logins and the server, each tested and read.
	assert.Equal(t, tests+2, nginxTests(f))
	assert.Equal(t, reloads+2, f.Unit(gateUnit).Reloads)

	// The same for the route of an app, whose own unit is not the proxy's.
	mustInstall(t, e, appRequest)

	instance, err = repo.FindByKey(appKey)
	require.NoError(t, err)

	_, err = openJournal(e.host, e.journalPath(appKey), instance)
	require.NoError(t, err)

	tests, reloads = nginxTests(f), f.Unit(gateUnit).Reloads

	plan, err = e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.Equal(t, []string{"update unit brrito-app.service", "update proxy_file " + appRoute}, changes(plan))
	assert.Equal(t, tests+1, nginxTests(f))
	assert.Equal(t, reloads+1, f.Unit(gateUnit).Reloads)

	// The journal is gone, and the next apply says nothing to nginx.
	mustInstall(t, e, appRequest)
	assert.Equal(t, tests+1, nginxTests(f))
}

func TestInstall_Routed(t *testing.T) {
	e, f, repo := newGateEngine(t, true)

	// With no proxy on the machine the app is at the root of its own port.
	plan, err := e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.NotContains(t, strings.Join(summary(plan), "\n"), "proxy_file")
	assert.Empty(t, plan.Route)
	assert.Equal(t, "http://127.0.0.1:7474/healthz", plan.Health)
	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/"`)

	instance, err := repo.FindByKey(appKey)
	require.NoError(t, err)
	assert.Equal(t, "true", instance.Inputs["basic_auth"])

	mustInstall(t, e, gateRequest)

	starts := f.Unit("brrito-app.service").Starts
	reloads := f.Unit(gateUnit).Reloads

	// The next apply finds the proxy: the app is told where it is served,
	// starts over once to read that, and gets its route.
	plan, err = e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.Equal(t, []string{"update unit brrito-app.service", "create proxy_file " + appRoute}, changes(plan))
	assert.Equal(t, "/app/", plan.Route)
	assert.Equal(t, "http://127.0.0.1:7474/app/healthz", plan.Health)
	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/app/"`)

	assert.Equal(t, starts+1, f.Unit("brrito-app.service").Starts, "the route is no reason to start the app a second time")
	assert.Equal(t, reloads+1, f.Unit(gateUnit).Reloads)

	route := read(t, f, appRoute)
	assert.Contains(t, route, "location /app/ {\n    auth_basic \"brrito\";\n    auth_basic_user_file "+gateLogins+";\n")
	assert.Contains(t, route, "proxy_pass http://127.0.0.1:7474;")

	lines := recordedOf(t, repo, appKey)
	assert.Equal(t, "proxy_file "+appRoute, lines[len(lines)-1], "the route is the first to go on a remove")

	plan, err = e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), summary(plan))

	// Another port moves the route with the app.
	req := appRequest
	req.Set = map[string]string{"port": "7475"}

	mustInstall(t, e, req)
	assert.Contains(t, read(t, f, appRoute), "proxy_pass http://127.0.0.1:7475;")

	// A remove takes the route, and nginx is told.
	reloads = f.Unit(gateUnit).Reloads

	require.NoError(t, e.Remove(t.Context(), appKey, false))

	_, err = f.Lstat(appRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.Equal(t, reloads+1, f.Unit(gateUnit).Reloads)
}

func TestInstall_Routed_BasicAuth(t *testing.T) {
	e, f, repo := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)
	mustInstall(t, e, appRequest)

	unit := f.Unit("brrito-app.service")

	req := appRequest
	req.Set = map[string]string{"basic_auth": "false"}

	plan, err := e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"update proxy_file " + appRoute}, changes(plan))
	assert.NotContains(t, read(t, f, appRoute), "auth_basic")
	assert.NotContains(t, read(t, f, appRoute), "Authorization")
	assert.Equal(t, unit, f.Unit("brrito-app.service"), "the app reads nothing of its route")

	instance, err := repo.FindByKey(appKey)
	require.NoError(t, err)
	assert.Equal(t, "false", instance.Inputs["basic_auth"])
	assert.NotContains(t, read(t, f, appUnit), "basic_auth")

	// The instance keeps it, as it keeps an input.
	plan, err = e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), summary(plan))

	_, err = e.Repair(t.Context(), appKey)
	require.NoError(t, err)
	assert.NotContains(t, read(t, f, appRoute), "auth_basic")

	req.Set = map[string]string{"basic_auth": "true"}

	mustInstall(t, e, req)
	assert.Contains(t, read(t, f, appRoute), "auth_basic \"brrito\";")

	for _, value := range []string{"", "no", "False", "0"} {
		req.Set = map[string]string{"basic_auth": value}

		_, err = e.Plan(t.Context(), req)
		require.ErrorContains(t, err, "basic_auth is '"+value+"' and has to be true or false")
	}

	// An app with no route has no such setting.
	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"basic_auth": "false"}})
	require.ErrorContains(t, err, "recipe demo has no input or variant 'basic_auth'")
}

// An app that answers at the root is asked there by brrito, and gets the
// path without its base URL from the proxy.
func TestInstall_Routed_Strip(t *testing.T) {
	e, f, _ := newGateEngine(t, true)

	text := strings.NewReplacer(
		"[route]\n", "[route]\nstrip = true\n",
		`http = "{{base_url}}/healthz"`, `http = "/healthz"`,
		`"{{base_url}}/"`, `"{{route_path}}"`,
	).Replace(appRecipe(t))
	require.Contains(t, text, "strip = true")
	require.Contains(t, text, `DEMO_BASE   = "{{route_path}}"`)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"gate/recipe.toml":           {Data: []byte(gateRecipe)},
		"app/recipe.toml":            {Data: []byte(text)},
		"app/versions.lock":          {Data: []byte(demoLock)},
		"app/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"app/templates/managed.conf": {Data: []byte("peer_port={{inputs.port}}\n")},
	})
	require.NoError(t, err)

	e.recipes = c

	// A variable with nothing in it is left out of the unit, so the app
	// with no route runs on its own default.
	mustInstall(t, e, appRequest)
	assert.NotContains(t, read(t, f, appUnit), "DEMO_BASE")

	mustInstall(t, e, gateRequest)

	plan, err := e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.Equal(t, "/app/", plan.Route)
	assert.Equal(t, "http://127.0.0.1:7474/healthz", plan.Health)
	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/app/"`+"\n")
	assert.Contains(t, read(t, f, appRoute), "location /app/ {")
	assert.Contains(t, read(t, f, appRoute), "proxy_pass http://127.0.0.1:7474/;")
}

// The paths a recipe guards with a key of the app's get no login, until the
// instance turns the login off for all of its route.
func TestInstall_Routed_SkipAuth(t *testing.T) {
	e, f, _ := newGateEngine(t, true)

	text := strings.Replace(appRecipe(t), "[route]\n", "[route]\nskip_auth = [\"/api\"]\n", 1)
	require.Contains(t, text, "skip_auth")

	c, err := catalog.NewCatalog(fstest.MapFS{
		"gate/recipe.toml":           {Data: []byte(gateRecipe)},
		"app/recipe.toml":            {Data: []byte(text)},
		"app/versions.lock":          {Data: []byte(demoLock)},
		"app/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"app/templates/managed.conf": {Data: []byte("peer_port={{inputs.port}}\n")},
	})
	require.NoError(t, err)

	e.recipes = c

	mustInstall(t, e, gateRequest)
	mustInstall(t, e, appRequest)

	route := read(t, f, appRoute)
	assert.Contains(t, route, "location /app/ {\n    auth_basic \"brrito\";")
	assert.Contains(t, route, "location = /app/api {\n    # The path is as the client wrote it")
	assert.Contains(t, route, "location /app/api/ {\n    # The path is as the client wrote it")
	assert.Equal(t, 1, strings.Count(route, "auth_basic_user_file"))

	open := appRequest
	open.Set = map[string]string{"basic_auth": "false"}
	mustInstall(t, e, open)

	route = read(t, f, appRoute)
	assert.NotContains(t, route, "auth_basic")
	assert.NotContains(t, route, "location /app/api/")
}

// An app with an HTTP login of its own gets no login of the proxy, whatever
// basic_auth says, and the login a browser sends reaches the app.
func TestInstall_Routed_OwnLogin(t *testing.T) {
	e, f, repo := newGateEngine(t, true)

	text := strings.Replace(appRecipe(t), "[route]\n", "[route]\nown_login = true\n", 1)
	require.Contains(t, text, "own_login")

	c, err := catalog.NewCatalog(fstest.MapFS{
		"gate/recipe.toml":           {Data: []byte(gateRecipe)},
		"app/recipe.toml":            {Data: []byte(text)},
		"app/versions.lock":          {Data: []byte(demoLock)},
		"app/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"app/templates/managed.conf": {Data: []byte("peer_port={{inputs.port}}\n")},
	})
	require.NoError(t, err)

	e.recipes = c

	mustInstall(t, e, gateRequest)
	mustInstall(t, e, appRequest)

	route := read(t, f, appRoute)
	assert.Contains(t, route, "location /app/ {\n    proxy_pass ")
	assert.NotContains(t, route, "auth_basic")
	assert.NotContains(t, route, "Authorization")

	instance, err := repo.FindByKey(appKey)
	require.NoError(t, err)
	assert.NotContains(t, instance.Inputs, "basic_auth")

	// The route has no login of the proxy to turn on or off.
	for _, value := range []string{"true", "false"} {
		req := appRequest
		req.Set = map[string]string{"basic_auth": value}

		_, err = e.Plan(t.Context(), req)
		require.EqualError(t, err, "app asks for a login of its own, so its route has none of the proxy's, and basic_auth is no setting of it")
	}

	plan, err := e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), summary(plan))
}

// A dry run of a file that lists the proxy ahead of an app shows the app
// with its route, though the proxy is not on the machine yet.
func TestPlan_Routed_Provided(t *testing.T) {
	e, _, _ := newGateEngine(t, true)

	req := appRequest
	req.Provided = []string{"proxy"}

	plan, err := e.Plan(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, "/app/", plan.Route)
	assert.Contains(t, summary(plan), "create proxy_file "+appRoute)

	req.Provided = []string{"gateway"}

	plan, err = e.Plan(t.Context(), req)
	require.NoError(t, err)
	assert.Empty(t, plan.Route)
}

// An apply that is about to remove the proxy takes the app's route while
// nginx is still there to drop it.
func TestInstall_Routed_ProxyLeaving(t *testing.T) {
	e, f, _ := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)
	mustInstall(t, e, appRequest)

	reloads := f.Unit(gateUnit).Reloads

	req := appRequest
	req.Leaving = []state.Key{gateKey}

	plan, err := e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"update unit brrito-app.service", "delete proxy_file " + appRoute}, changes(plan))
	assert.Empty(t, plan.Route)
	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/"`)
	assert.Equal(t, reloads+1, f.Unit(gateUnit).Reloads)

	// Another instance that leaves is nothing to the route.
	req.Leaving = []state.Key{{Owner: "ze0s", Name: "demo"}}

	plan, err = e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, "/app/", plan.Route)
}

// A route nginx refuses fails the apply, which leaves the app and nginx as
// they were.
func TestInstall_Routed_Refused(t *testing.T) {
	e, f, repo := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)
	mustInstall(t, e, appRequest)

	before := read(t, f, appRoute)
	reloads := f.Unit(gateUnit).Reloads

	req := appRequest
	req.Set = map[string]string{"port": "7999"}

	_, err := e.Install(t.Context(), req)
	require.ErrorContains(t, err, "nginx refuses its config with "+appRoute+": nginx: [emerg] broken in "+appRoute+":3")

	assert.Equal(t, before, read(t, f, appRoute))
	assert.Contains(t, read(t, f, appUnit), "--port=7474")
	assert.Equal(t, reloads, f.Unit(gateUnit).Reloads, "nginx never read the route it refused")

	instance, err := repo.FindByKey(appKey)
	require.NoError(t, err)
	assert.Equal(t, "7474", instance.Inputs["port"])
}

// The package's site stays off after brrito took its place, and a site the
// admin wrote in its place stops the install before it changes anything.
func TestInstall_Proxy_Site(t *testing.T) {
	e, f, _ := newGateEngine(t, true)

	mustInstall(t, e, gateRequest)

	// Someone turns the site on again.
	require.NoError(t, f.Symlink(gateDefault, gateSite))

	starts := f.Unit(gateUnit).Starts

	plan, err := e.Install(t.Context(), gateRequest)
	require.NoError(t, err)
	assert.Equal(t, []string{"update disabled_site " + gateSite}, changes(plan))
	assert.Equal(t, starts, f.Unit(gateUnit).Starts, "nginx reads its config again and keeps its connections")

	_, err = f.Lstat(gateSite)
	require.ErrorIs(t, err, fs.ErrNotExist)

	require.NoError(t, f.WriteFile(gateSite, []byte("server {}\n"), 0o644))

	_, err = e.Install(t.Context(), gateRequest)
	require.ErrorContains(t, err, "could not turn off site "+gateSite+": it is no link")
	assert.Equal(t, "server {}\n", read(t, f, gateSite))
}

// A machine with no www-data has no nginx that could read the logins.
func TestPlan_Proxy_NoWorkers(t *testing.T) {
	e, _, _ := newEngine(t)

	c, err := catalog.NewCatalog(fstest.MapFS{"gate/recipe.toml": {Data: []byte(gateRecipe)}})
	require.NoError(t, err)

	e.recipes = c

	_, err = e.Plan(t.Context(), gateRequest)
	require.ErrorContains(t, err, "could not find the user nginx runs as: www-data")
}
