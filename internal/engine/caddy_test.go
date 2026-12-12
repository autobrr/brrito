package engine

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/acme"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	caddyUnit     = "brrito-caddy.service"
	caddyUnitFile = "/etc/systemd/system/" + caddyUnit
	caddyServer   = "/etc/caddy/Caddyfile"
	caddyLogin    = "/etc/caddy/brrito/login"
	caddyRoutes   = "/etc/caddy/brrito/routes"
	caddyAppRoute = caddyRoutes + "/app.caddy"
	caddyHome     = "/var/lib/caddy"
	caddyLink     = testStateDir + "/instances/@machine/caddy/current"
	caddyValidate = caddyLink + "/bin/caddy validate --config " + caddyServer
)

var (
	caddyKey     = state.Key{Name: "caddy"}
	caddyRequest = Request{Recipe: "caddy"}
)

// caddyRecipe is a proxy brrito downloads: Caddy, which runs as a user of
// its own and gets its own certificate.
const caddyRecipe = `
schema      = 1
name        = "caddy"
description = "The proxy that gets its own certificates"
provides    = ["proxy"]

[inputs.user]
type    = "string"
default = "brrito"
` + tlsInputs + `
[secrets.password]
form = "bcrypt"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["caddy"]

[user]
name = "caddy"
home = "/var/lib/caddy"

[service]
exec         = "{{bin}}/caddy run --environ --config /etc/caddy/Caddyfile"
reload       = "{{bin}}/caddy reload --config /etc/caddy/Caddyfile --force"
notify       = true
capabilities = ["CAP_NET_BIND_SERVICE"]

[proxy]
type = "caddy"
`

// newCaddyEngine returns the engine of newGateEngine with a second proxy
// in its catalog: Caddy, as a download. The authority is there to show
// that brrito asks it nothing for Caddy.
//
// Its Caddy refuses what the real one does: a route that says "7999" here,
// which it logs as a line of JSON among the others.
func newCaddyEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo, *acme.Fake) {
	t.Helper()

	e, f, repo := newGateEngine(t, true)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"gate/recipe.toml":            {Data: []byte(gateRecipe)},
		"caddy/recipe.toml":           {Data: []byte(caddyRecipe)},
		"caddy/versions.lock":         {Data: []byte(demoLock)},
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

	e.recipes = c

	authority := &acme.Fake{}
	e.SetCertificates(authority, "/usr/local/bin/brrito")

	require.NoError(t, f.MkdirAll("/var/lib", 0o755))

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.String() != caddyValidate {
			return host.Result{}, nil
		}

		if data, err := f.ReadFile(caddyAppRoute); err == nil && strings.Contains(string(data), "7999") {
			return host.Result{ExitCode: 1, Stderr: `{"level":"info","ts":1797087324.27,"msg":"using config from file","file":"/etc/caddy/Caddyfile"}
{"level":"error","ts":1797087324.28,"msg":"adapting config using caddyfile: ` + caddyAppRoute + `:9: broken"}
`}, nil
		}

		return host.Result{}, nil
	})

	return e, f, repo, authority
}

// caddyChecks counts the times Caddy was asked to check its config.
func caddyChecks(f *host.Fake) int {
	n := 0

	for _, cmd := range f.Commands() {
		if cmd.String() == caddyValidate {
			n++
		}
	}

	return n
}

func owner(t *testing.T, f *host.Fake, name string) (fs.FileMode, [2]int) {
	t.Helper()

	info, err := f.Stat(name)
	require.NoError(t, err)

	return info.Mode.Perm(), [2]int{info.UID, info.GID}
}

func TestInstall_OwnUser(t *testing.T) {
	e, f, repo, authority := newCaddyEngine(t)

	// No plan knows the numbers of a user that is still to be made.
	plan, err := e.Plan(t.Context(), caddyRequest)
	require.NoError(t, err)

	want := []string{
		"create file " + testStateDir + "/secrets/@machine/caddy.json",
		"none package ca-certificates",
		"create user caddy",
		"create dir " + caddyHome,
		"create artifact " + caddyLink,
		"create dir /etc/caddy",
		"create dir /etc/caddy/brrito",
		"create dir " + caddyRoutes,
		"create proxy_file " + caddyLogin,
		"create proxy_file " + caddyServer,
		"create unit " + caddyUnit,
	}
	assert.Equal(t, want, summary(plan))
	assert.Equal(t, "2.0.0", plan.Instance.Version)

	_, err = f.LookupUser("caddy")
	require.ErrorIs(t, err, host.ErrUserNotFound, "a plan makes nothing")

	plan, err = e.Install(t.Context(), caddyRequest)
	require.NoError(t, err)
	assert.Equal(t, want, summary(plan))
	assert.Equal(t, []string{"password"}, plan.Secrets)

	// brrito made the user, with no place among the people of the machine.
	// www-data has 33 and the first system user gets the highest free id.
	made, err := f.LookupUser("caddy")
	require.NoError(t, err)
	assert.Equal(t, host.User{Name: "caddy", UID: 999, GID: 999, Home: caddyHome, Comment: "made by brrito"}, made)

	// Its home is its own, and the hash of the login is for root and for
	// it, and no one else.
	perm, owned := owner(t, f, caddyHome)
	assert.Equal(t, fs.FileMode(0o750), perm)
	assert.Equal(t, [2]int{999, 999}, owned)

	perm, owned = owner(t, f, caddyLogin)
	assert.Equal(t, fs.FileMode(0o640), perm)
	assert.Equal(t, [2]int{0, 999}, owned)

	assert.Regexp(t, `basic_auth bcrypt brrito \{\n\tbrrito \$2a\$10\$[./A-Za-z0-9]{53}\n\}\n$`, read(t, f, caddyLogin))
	assert.Contains(t, read(t, f, caddyServer), "import /etc/caddy/brrito/routes/*.caddy")
	assert.Contains(t, read(t, f, caddyServer), "\n:80 {\n\timport brrito_routes\n}\n")
	assert.NotContains(t, read(t, f, caddyServer), "acme_ca")

	// It runs as its user, with the one capability its recipe gives it,
	// and a start on a config it cannot load fails.
	assert.Equal(t, `# Written by brrito. A change made here is undone by the next apply.
[Unit]
Description=The proxy that gets its own certificates (caddy)
After=network-online.target
Wants=network-online.target

[Service]
Type=notify
User=caddy
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
RuntimeDirectory=brrito-caddy
RuntimeDirectoryMode=0750
ExecStart=`+caddyLink+`/bin/caddy run --environ --config /etc/caddy/Caddyfile
ExecReload=`+caddyLink+`/bin/caddy reload --config /etc/caddy/Caddyfile --force
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
`, read(t, f, caddyUnitFile))

	unit := f.Unit(caddyUnit)
	assert.Equal(t, host.UnitActive, unit.Active)
	assert.Equal(t, 1, unit.Starts)
	assert.Zero(t, unit.Reloads, "a unit that has yet to start reads the config when it does")
	assert.Zero(t, caddyChecks(f), "and its start is what checks it")

	// State keeps the numbers the apply found, for a remove that comes
	// once the user is gone.
	instance, err := repo.FindByKey(caddyKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version)
	assert.Empty(t, instance.Owner)

	for _, r := range instance.Resources {
		switch r.Kind + " " + r.ID {
		case "user caddy":
			assert.JSONEq(t, `{"home":"/var/lib/caddy"}`, string(r.Attrs))
		case "dir " + caddyHome:
			assert.JSONEq(t, `{"perm":"0750","owner":{"uid":999,"gid":999},"lasting":true}`, string(r.Attrs))
		case "proxy_file " + caddyLogin:
			assert.Contains(t, string(r.Attrs), `"owner":{"uid":0,"gid":999}`)
		}
	}

	// Without a domain brrito asks no authority, and Caddy none either.
	assert.Empty(t, authority.Asked)

	// A second apply finds nothing to do, and asks Caddy nothing.
	plan, err = e.Install(t.Context(), caddyRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), summary(plan))
	assert.Zero(t, caddyChecks(f))
	assert.Zero(t, f.Unit(caddyUnit).Reloads)
}

// An app of the machine that brrito downloads takes a version as an owner's
// app does, and an upgrade moves it.
func TestInstall_OwnUser_Version(t *testing.T) {
	e, f, repo, _ := newCaddyEngine(t)

	req := caddyRequest
	req.Version = "1.0.0"

	plan, err := e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", plan.Instance.Version)

	req.Version = ""
	req.Upgrade = true

	plan, err = e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", plan.Instance.Version)
	assert.Equal(t, []string{"update artifact " + caddyLink}, changes(plan))
	assert.Equal(t, 2, f.Unit(caddyUnit).Starts, "the new version starts in place of the old")

	instance, err := repo.FindByKey(caddyKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version)

	// It has no owner and one name all the same.
	for _, bad := range []Request{
		{Recipe: "caddy", Owner: "ze0s"},
		{Recipe: "caddy", Name: "other"},
	} {
		_, err = e.Plan(t.Context(), bad)
		require.ErrorContains(t, err, "recipe caddy is installed once for the machine")
		assert.True(t, errors.IsInvalid(err))
	}
}

// With a domain Caddy is told the name, the authority and the address, and
// gets the certificate itself. brrito asks no authority, keeps no certificate
// and sets no timer to renew one.
func TestInstall_OwnUser_Domain(t *testing.T) {
	e, f, repo, authority := newCaddyEngine(t)

	req := caddyRequest
	req.Set = map[string]string{"domain": tlsDomain, "email": "me@example.com"}

	plan, err := e.Install(t.Context(), req)
	require.NoError(t, err)

	server := read(t, f, caddyServer)
	assert.Contains(t, server, "\temail me@example.com\n")
	assert.Contains(t, server, "\tacme_ca "+tlsAuthority+"\n\tauto_https disable_redirects\n")
	assert.Contains(t, server, "\n"+tlsDomain+" {\n\timport brrito_routes\n}\n\n:80 {\n\tredir https://"+tlsDomain+"{uri} 301\n}\n")

	for _, step := range plan.Steps {
		assert.NotContains(t, []string{resource.KindCertificate, resource.KindTimer}, step.Kind, step.ID)
		assert.NotContains(t, step.ID, "acme", "no place for brrito's own account or the authority's question")
	}

	assert.Empty(t, authority.Asked)
	missing(t, f, "/var/lib/brrito/acme-challenge", certificatesDir, "/etc/systemd/system/"+renewTimer)

	// There is nothing of Caddy's for brrito to renew.
	plans, err := e.Renew(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plans)
	assert.Empty(t, authority.Asked)

	// The redirect off has port 80 serve the routes too. Caddy takes the
	// new Caddyfile after it checked it.
	req.Set["https_redirect"] = "false"

	plan, err = e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"update proxy_file " + caddyServer}, changes(plan))
	assert.Contains(t, read(t, f, caddyServer), "\n:80 {\n\timport brrito_routes\n}\n")
	assert.Equal(t, 1, caddyChecks(f))
	assert.Equal(t, 1, f.Unit(caddyUnit).Reloads)
	assert.Equal(t, 1, f.Unit(caddyUnit).Starts)

	instance, err := repo.FindByKey(caddyKey)
	require.NoError(t, err)
	assert.Equal(t, tlsDomain, instance.Inputs["domain"])

	// What goes into the Caddyfile is held to what Caddy reads as it is
	// written.
	for name, value := range map[string]string{
		"email":       "{env.HOME}@example.com",
		"acme_server": "https://acme.example.com/{$HOME}",
		"domain":      "192.0.2.1",
	} {
		bad := caddyRequest
		bad.Set = map[string]string{"domain": tlsDomain, name: value}

		_, err = e.Plan(t.Context(), bad)
		require.Error(t, err, name)
		assert.True(t, errors.IsInvalid(err), "%s: %v", name, err)
	}
}

// An app gets its route from Caddy as it does from nginx, and a route
// Caddy refuses is taken back, with what Caddy said was wrong with it.
func TestInstall_OwnUser_Route(t *testing.T) {
	e, f, repo, _ := newCaddyEngine(t)

	mustInstall(t, e, caddyRequest)

	plan, err := e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.Equal(t, "/app/", plan.Route)
	assert.Contains(t, summary(plan), "create proxy_file "+caddyAppRoute)
	assert.Contains(t, read(t, f, caddyAppRoute), "reverse_proxy 127.0.0.1:7474 {")
	assert.Contains(t, read(t, f, caddyAppRoute), "import "+caddyLogin)
	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/app/"`)
	assert.Equal(t, 1, caddyChecks(f))
	assert.Equal(t, 1, f.Unit(caddyUnit).Reloads)
	assert.Zero(t, nginxTests(f), "nginx is asked nothing about Caddy's files")

	before := read(t, f, caddyAppRoute)

	req := appRequest
	req.Set = map[string]string{"port": "7999"}

	_, err = e.Install(t.Context(), req)
	require.ErrorContains(t, err, "caddy refuses its config with "+caddyAppRoute+": adapting config using caddyfile: "+caddyAppRoute+":9: broken")
	assert.NotContains(t, err.Error(), "using config from file")
	assert.Equal(t, before, read(t, f, caddyAppRoute))
	assert.Equal(t, 1, f.Unit(caddyUnit).Reloads, "Caddy runs on with the config it had")

	// The remove of Caddy takes the route first, and state from then on
	// loads with Caddy's own check.
	require.NoError(t, e.Remove(t.Context(), caddyKey, false))
	missing(t, f, caddyAppRoute, caddyServer, caddyLogin, caddyUnitFile)
	assert.NotContains(t, recordedOf(t, repo, appKey), "proxy_file "+caddyAppRoute)
	assert.Contains(t, read(t, f, appUnit), `Environment="DEMO_BASE=/"`)
}

// The command that checks a file state records comes from the proxy that
// runs as the file's unit, which for Caddy is the unit brrito writes.
func TestProxyCheck_OwnUser(t *testing.T) {
	e, _, _, _ := newCaddyEngine(t)

	check := e.proxyCheck(caddyUnit)
	assert.Equal(t, caddyValidate, check.Command.String())
	assert.Equal(t, "broken", check.Refusal(`{"level":"error","msg":"broken"}`+"\n"))

	assert.Equal(t, "/usr/sbin/nginx -t -q", e.proxyCheck(gateUnit).Command.String())
	assert.Empty(t, e.proxyCheck("brrito-app.service").Command.Name)
}

// Both proxies take ports 80 and 443, so a machine has one. The second is
// refused, whichever came first, until the first is on its way out.
func TestInstall_SecondProxy(t *testing.T) {
	for _, tt := range []struct {
		name   string
		first  Request
		second Request
		key    state.Key
	}{
		{name: "caddy_after_nginx", first: gateRequest, second: caddyRequest, key: gateKey},
		{name: "nginx_after_caddy", first: caddyRequest, second: gateRequest, key: caddyKey},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, _, repo, _ := newCaddyEngine(t)

			mustInstall(t, e, tt.first)

			for _, call := range []func(Request) (*Plan, error){
				func(req Request) (*Plan, error) { return e.Plan(t.Context(), req) },
				func(req Request) (*Plan, error) { return e.Install(t.Context(), req) },
			} {
				_, err := call(tt.second)
				require.EqualError(t, err, tt.key.Name+" is the proxy of this machine, and a machine has one: remove "+tt.key.Name+" before "+tt.second.Recipe+" is installed, and brrito apply then routes the apps through "+tt.second.Recipe)
				assert.True(t, errors.IsInvalid(err))
			}

			_, err := repo.FindByKey(state.Key{Name: tt.second.Recipe})
			require.ErrorIs(t, err, state.ErrNotFound)

			// The one that is there applies as before.
			plan, err := e.Install(t.Context(), tt.first)
			require.NoError(t, err)
			assert.False(t, plan.Changes())

			// A dry run of a file that swaps them plans the second with
			// the first on its way out.
			leaving := tt.second
			leaving.Leaving = []state.Key{tt.key}

			_, err = e.Plan(t.Context(), leaving)
			require.NoError(t, err)

			// With the first gone, the second installs.
			require.NoError(t, e.Remove(t.Context(), tt.key, false))
			mustInstall(t, e, tt.second)
		})
	}
}

// A dry run of a file that lists both plans the second as if the first
// were installed, and refuses it with what the apply says.
func TestPlan_SecondProxy(t *testing.T) {
	e, _, _, _ := newCaddyEngine(t)

	_, err := e.Plan(t.Context(), gateRequest)
	require.NoError(t, err)

	second := caddyRequest
	second.Provided = []string{recipe.CapabilityProxy}
	second.Proxy = "gate"

	_, err = e.Plan(t.Context(), second)
	require.EqualError(t, err, "gate is the proxy of this machine, and a machine has one: remove gate before caddy is installed, and brrito apply then routes the apps through caddy")
	assert.True(t, errors.IsInvalid(err))

	// The proxy that is planned ahead is no second one to itself.
	second.Proxy = "caddy"

	_, err = e.Plan(t.Context(), second)
	require.NoError(t, err)
}

// A switch from nginx to Caddy is a remove and an install, and each app
// gets its route from Caddy at its next apply.
func TestInstall_SwitchProxy(t *testing.T) {
	e, f, _, _ := newCaddyEngine(t)

	mustInstall(t, e, gateRequest)
	mustInstall(t, e, appRequest)
	assert.Contains(t, read(t, f, appRoute), "proxy_pass http://127.0.0.1:7474;")

	require.NoError(t, e.Remove(t.Context(), gateKey, false))
	missing(t, f, appRoute)

	plan, err := e.Install(t.Context(), caddyRequest)
	require.NoError(t, err)
	assert.True(t, plan.StartsProxy())

	plan, err = e.Install(t.Context(), appRequest)
	require.NoError(t, err)
	assert.Equal(t, "/app/", plan.Route)
	assert.Contains(t, read(t, f, caddyAppRoute), "reverse_proxy 127.0.0.1:7474 {")
	missing(t, f, appRoute)
}

func TestRemove_OwnUser(t *testing.T) {
	t.Run("kept", func(t *testing.T) {
		e, f, repo, _ := newCaddyEngine(t)

		mustInstall(t, e, caddyRequest)

		// Caddy keeps its certificates and its account in its home.
		kept := caddyHome + "/.local/share/caddy/certificates/box.crt"
		require.NoError(t, f.MkdirAll(caddyHome+"/.local/share/caddy/certificates", 0o700))
		require.NoError(t, f.WriteFile(kept, []byte("certificate"), 0o600))

		events := listen(e)

		require.NoError(t, e.Remove(t.Context(), caddyKey, false))

		assert.Contains(t, *events, "step keep dir "+caddyHome)
		assert.Contains(t, *events, "step keep user caddy")
		assert.Equal(t, "certificate", read(t, f, kept))
		missing(t, f, caddyServer, caddyLogin, caddyUnitFile, caddyLink)

		// What it kept belongs to the user by number, so the user stays.
		_, err := f.LookupUser("caddy")
		require.NoError(t, err)

		_, err = repo.FindByKey(caddyKey)
		require.ErrorIs(t, err, state.ErrNotFound)

		// The next install finds both, and a purge of it takes them: the
		// user is still the one brrito made.
		plan, err := e.Install(t.Context(), caddyRequest)
		require.NoError(t, err)
		assert.Contains(t, summary(plan), "none user caddy")
		assert.Contains(t, summary(plan), "none dir "+caddyHome)

		require.NoError(t, e.Remove(t.Context(), caddyKey, true))
		missing(t, f, caddyHome, "/etc/caddy")

		_, err = f.LookupUser("caddy")
		require.ErrorIs(t, err, host.ErrUserNotFound)
	})

	// usermod -aG caddy ze0s, then a purge: userdel keeps a group that
	// others are in. The next install does not put Caddy into it, since
	// its members would read the hash of the login.
	t.Run("a_group_left_behind", func(t *testing.T) {
		e, f, repo, _ := newCaddyEngine(t)

		mustInstall(t, e, caddyRequest)
		require.NoError(t, f.JoinGroup("caddy", "ze0s"))
		require.NoError(t, e.Remove(t.Context(), caddyKey, true))

		_, err := e.Install(t.Context(), caddyRequest)
		require.ErrorContains(t, err, "could not create user caddy: the machine has a group caddy and no user of that name")
		require.ErrorContains(t, err, "remove it with `groupdel caddy`")

		_, err = repo.FindByKey(caddyKey)
		require.ErrorIs(t, err, state.ErrNotFound)

		_, err = f.LookupUser("caddy")
		require.ErrorIs(t, err, host.ErrUserNotFound)
		missing(t, f, caddyServer, caddyLogin, caddyHome)

		require.NoError(t, f.DeleteGroup("caddy"))
		mustInstall(t, e, caddyRequest)
	})

	t.Run("a_user_from_before", func(t *testing.T) {
		e, f, _, _ := newCaddyEngine(t)

		// Someone made the user by hand, or a package did.
		f.AddUser(host.User{Name: "caddy", UID: 120, GID: 130, Home: caddyHome, Comment: "Caddy web server"})

		plan, err := e.Install(t.Context(), caddyRequest)
		require.NoError(t, err)
		assert.Contains(t, summary(plan), "none user caddy")

		_, owned := owner(t, f, caddyHome)
		assert.Equal(t, [2]int{120, 130}, owned)

		_, owned = owner(t, f, caddyLogin)
		assert.Equal(t, [2]int{0, 130}, owned)

		events := listen(e)

		require.NoError(t, e.Remove(t.Context(), caddyKey, true))
		assert.Contains(t, *events, "step keep user caddy")
		missing(t, f, caddyHome)

		_, err = f.LookupUser("caddy")
		require.NoError(t, err, "brrito removes only a user it made")
	})

	t.Run("a_user_with_another_home", func(t *testing.T) {
		e, f, _, _ := newCaddyEngine(t)

		f.AddUser(host.User{Name: "caddy", UID: 1001, GID: 1001, Home: "/home/caddy"})

		_, err := e.Plan(t.Context(), caddyRequest)
		require.ErrorContains(t, err, "could not use user caddy: its home is /home/caddy, and the app keeps its data in /var/lib/caddy")
	})
}

// An install that fails is undone: a Caddy that never started leaves no
// user and no home. One that started and wrote to its home keeps both, for
// what an authority gave it is not given twice.
func TestInstall_OwnUser_Undone(t *testing.T) {
	t.Run("before_it_wrote", func(t *testing.T) {
		e, f, repo, _ := newCaddyEngine(t)

		f.FailUnit(caddyUnit)

		_, err := e.Install(t.Context(), caddyRequest)
		require.Error(t, err)

		missing(t, f, caddyHome, "/etc/caddy", caddyUnitFile, caddyLink)

		_, err = f.LookupUser("caddy")
		require.ErrorIs(t, err, host.ErrUserNotFound)

		_, err = repo.FindByKey(caddyKey)
		require.ErrorIs(t, err, state.ErrNotFound)
	})

	t.Run("after_it_wrote", func(t *testing.T) {
		e, f, _, _ := newCaddyEngine(t)

		e.host = &writesOnStart{gateHost: &gateHost{Fake: f}}

		_, err := e.Install(t.Context(), caddyRequest)
		require.Error(t, err)

		assert.Equal(t, "account", read(t, f, caddyHome+"/account.json"))
		missing(t, f, "/etc/caddy", caddyUnitFile, caddyLink)

		_, err = f.LookupUser("caddy")
		require.NoError(t, err, "what is in the home belongs to the user by number")
	})
}

// writesOnStart is a machine whose Caddy gets as far as an account with
// the authority, which it keeps in its home, before its start fails.
type writesOnStart struct {
	*gateHost
}

func (h *writesOnStart) StartUnit(_ context.Context, name string) error {
	if err := h.WriteFile(caddyHome+"/account.json", []byte("account"), 0o600); err != nil {
		return err
	}

	return errors.New("could not start unit: %s: unit failed to start", name)
}
