package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/acme"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/images"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"

	"github.com/stretchr/testify/require"
)

const (
	testHome    = "/home/ze0s"
	testConfig  = testHome + "/.config/demo"
	testUnit    = "brrito-demo.service"
	testUnitDir = "/etc/systemd/system"
	testLink    = "/var/lib/brrito/instances/ze0s/demo/current"
	testHealth  = "http://127.0.0.1:7474/healthz"
	testWebUnit = "nginx.service"
)

const testRecipe = `
schema      = 1
name        = "demo"
description = "A demo app"
homepage    = "https://example.com"

[inputs.port]
type    = "port"
default = 7474

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["demo"]

[[dir]]
path = "{{config_dir}}"
perm = "0700"

[[file]]
path     = "{{config_dir}}/config.toml"
template = "templates/config.toml"
mode     = "seed"
perm     = "0600"

[[file]]
path     = "{{config_dir}}/managed.conf"
template = "templates/managed.conf"
format   = "qt-ini"
mode     = "managed"

[service]
exec = "{{bin}}/demo --config={{config_dir}}"

[health]
http = "/healthz"
port = "{{inputs.port}}"
`

// testTorrentRecipe has a variant. It names no health check, which the fake
// machine answers for the demo app alone.
const testTorrentRecipe = `
schema      = 1
name        = "torrent"
description = "A torrent client built against two libtorrent lines"

[variants.libtorrent]
values  = ["1.2", "2.1"]
default = "2.1"

[source]
default = "prebuilt"

[source.prebuilt]
format = "binary"
bins   = ["torrent"]

[service]
exec = "{{bin}}/torrent"
`

// testHookedRecipe is the demo app with a hook. An instance of it named demo
// answers health checks as the demo app does.
var testHookedRecipe = strings.Replace(testRecipe, `name        = "demo"`, `name        = "hooked"`, 1) + `
[hooks.post_install]
script = "hooks/setup.sh"
`

// testKeeperRecipe keeps a password and a token, which its seeded config
// holds. Both are plain, so the tests need no hash.
const testKeeperRecipe = `
schema      = 1
name        = "keeper"
description = "An app with a password and a token"

[secrets.password]
description = "Password of the web UI"

[secrets.token]

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["demo"]

[[file]]
path     = "{{config_dir}}/keeper.conf"
template = "templates/keeper.conf"
format   = "qt-ini"
mode     = "seed"
perm     = "0600"

[service]
exec = "{{bin}}/demo"
`

// testKitRecipe is a package with nothing to run: a runtime the machine has
// for other apps to use.
const testKitRecipe = `
schema      = 1
name        = "kit"
description = "A runtime from the distro's package, with no service"

[source]
default = "package"

[source.package]
name = "kit"
`

// testWebRecipe is an app that comes as a package: installed once for the
// machine, with no owner.
const testWebRecipe = `
schema      = 1
name        = "web"
provides    = ["gateway"]
description = "A web server from the distro's package"

[unsupported]
"ubuntu-22.04" = "it ships an nginx too old for the app"

[source]
default = "package"

[source.package]
name = "nginx"

[service]
unit = "nginx.service"

[health]
http = "/"
port = "80"
`

// testSiteRecipe is the demo app as one that cannot run without a gateway,
// which the web app provides.
var testSiteRecipe = strings.NewReplacer(
	`name        = "demo"`, "name        = \"site\"\nrequires    = [\"gateway\"]",
	"default = 7474", "default = 7490",
).Replace(testRecipe)

// testBoxedRecipe is the demo app as one that also comes as an image, and
// testPodRecipe what runs a container.
var testBoxedRecipe = strings.NewReplacer(
	`name        = "demo"`, `name        = "boxed"`,
	"default = 7474", "default = 7494",
	"bins = [\"demo\"]\n", "bins = [\"demo\"]\n\n[source.image]\nimage  = \"registry.example.com/demo/boxed\"\nconfig = \"/config\"\nowner  = \"user\"\n",
).Replace(testRecipe)

const (
	testBoxedImage = "registry.example.com/demo/boxed:2.0.0@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	testBoxedUnit  = "/etc/containers/systemd/brrito-boxed.container"
)

const testPodRecipe = `
schema      = 1
name        = "podman"
description = "Container runtime"
provides    = ["container-runtime"]

[source]
default = "package"

[source.package]
name = "podman"
`

// testEggRecipe and testHenRecipe each require what only the other provides.
var (
	testEggRecipe = strings.NewReplacer(
		`name        = "demo"`, "name        = \"egg\"\nrequires    = [\"hen\"]\nprovides    = [\"egg\"]",
		"default = 7474", "default = 7492",
	).Replace(testRecipe)
	testHenRecipe = strings.NewReplacer(
		`name        = "demo"`, "name        = \"hen\"\nrequires    = [\"egg\"]\nprovides    = [\"hen\"]",
		"default = 7474", "default = 7493",
	).Replace(testRecipe)
)

// testGateRecipe is a proxy, from a package of its own so that it sits next
// to the web app.
const testGateRecipe = `
schema      = 1
name        = "gate"
provides    = ["proxy"]
description = "The proxy in front of the apps"

[inputs.user]
type        = "string"
description = "User of the login in front of the apps"
default     = "brrito"
ask         = true

[secrets.password]
form = "bcrypt"

[source]
default = "package"

[source.package]
name = "gate"

[service]
unit = "gate.service"

[proxy]
type = "nginx"
`

// testShieldRecipe is a proxy that can serve https, from a package of its
// own.
var testShieldRecipe = strings.NewReplacer(
	`name        = "gate"`, `name        = "shield"`,
	`name = "gate"`, `name = "shield"`,
	"gate.service", "shield.service",
	"[secrets.password]", `[inputs.domain]
type        = "string"
description = "Name the machine is reached by. With one, the apps are served over https"
default     = ""
ask         = true

[inputs.email]
type        = "string"
description = "Address the certificate authority may write to"
default     = ""
ask         = true

[inputs.acme_server]
type    = "string"
default = "https://acme.example.com/directory"

[inputs.https_redirect]
type    = "string"
default = "true"

[secrets.password]`,
).Replace(testGateRecipe)

// testCaddyRecipe is the other kind of proxy: one brrito downloads, which
// runs as a user of its own and gets its own certificate. It takes what
// the shield takes.
var testCaddyRecipe = strings.NewReplacer(
	`name        = "shield"`, `name        = "caddy"`,
	"The proxy in front of the apps", "The proxy that gets its own certificates",
	"[source]\ndefault = \"package\"\n\n[source.package]\nname = \"shield\"\n", `[source]
default = "prebuilt"

[source.prebuilt]
bins = ["demo"]

[user]
name = "caddy"
home = "/var/lib/caddy"
`,
	"[service]\nunit = \"shield.service\"\n", `[service]
exec         = "{{bin}}/demo run --config /etc/caddy/Caddyfile"
reload       = "{{bin}}/demo reload --config /etc/caddy/Caddyfile"
notify       = true
capabilities = ["CAP_NET_BIND_SERVICE"]
`,
	`type = "nginx"`, `type = "caddy"`,
).Replace(testShieldRecipe)

// testRoutedRecipe is the demo app with a route, told its base URL.
var testRoutedRecipe = strings.NewReplacer(
	`name        = "demo"`, `name        = "routed"`,
	"default = 7474", "default = 7491",
	`http = "/healthz"`, `http = "{{base_url}}/healthz"`,
	`exec = "{{bin}}/demo --config={{config_dir}}"`, `exec = "{{bin}}/demo --config={{config_dir}} --base={{base_url}}/"`,
).Replace(testRecipe) + `
[route]
port = "{{inputs.port}}"
`

// testArchive is a release of the demo app: a tar.gz with its one program.
func testArchive(t *testing.T) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)

	program := []byte("#!/bin/sh\n")

	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "demo", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(program))}))

	_, err := tw.Write(program)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, zw.Close())

	return buf.Bytes()
}

// releases serves the demo release, whatever the URL.
type releases struct {
	archive []byte
}

func (r *releases) Do(*http.Request) (*http.Response, error) {
	return &http.Response{
		Status:     "200 OK",
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader(r.archive)),
	}, nil
}

// newTestApp returns the commands' app on a fake machine that has one user
// and no app installed. It has the CA certificates a download is checked
// against, installed by hand. The engine, the store and the catalog are the real
// ones, so a command runs here as it does on a machine. The catalog has
// every test recipe, or with only just the ones it names.
func newTestApp(t *testing.T, only ...string) (*app, *host.Fake) {
	t.Helper()

	f := host.NewFake()
	f.AddUser(host.User{Name: "ze0s", UID: 1000, GID: 1000, Home: testHome})
	require.NoError(t, f.MkdirAll(testHome, 0o755))
	require.NoError(t, f.Chown(testHome, 1000, 1000))
	require.NoError(t, f.MkdirAll(testUnitDir, 0o755))
	f.PutPackage("ca-certificates", false)

	// The mirrors offer the package of the web app, whose scripts start its
	// unit.
	f.AddMirrorPackage("nginx")
	f.ShipUnit("nginx", testWebUnit, true)

	// And a package that ships no unit.
	f.AddMirrorPackage("kit")

	// And the package of the proxy, whose workers run as www-data.
	f.AddMirrorPackage("gate")
	f.ShipUnit("gate", "gate.service", true)
	f.AddUser(host.User{Name: "www-data", UID: 33, GID: 33, Home: "/var/www"})

	// And the package of the proxy that can serve https.
	f.AddMirrorPackage("shield")
	f.ShipUnit("shield", "shield.service", true)

	// And Podman, with a registry that has the image of the boxed app.
	f.AddMirrorPackage("podman")
	f.OfferImage(testBoxedImage)

	// An app answers for as long as its unit runs. The tests install a
	// second instance, which gets the next port up.
	f.OnHTTP(func(url string) (int, error) {
		unit := testUnit

		switch {
		case strings.Contains(url, ":7475/"):
			unit = "brrito-second.service"
		case strings.Contains(url, ":80/"):
			unit = testWebUnit
		case strings.Contains(url, ":7490/"):
			unit = "brrito-site.service"
		case strings.Contains(url, ":7491/"):
			unit = "brrito-routed.service"
		case strings.Contains(url, ":7494/"):
			unit = "brrito-boxed.service"
		}

		if f.Unit(unit).Active != host.UnitActive {
			return 0, syscall.ECONNREFUSED
		}

		return http.StatusOK, nil
	})

	archive := testArchive(t)
	sum := sha256.Sum256(archive)

	lock := `
schema = 1

[[version]]
version = "2.0.0"

[[version.prebuilt]]
arch   = "` + runtime.GOARCH + `"
url    = "https://example.com/demo_2.0.0.tar.gz"
sha256 = "` + hex.EncodeToString(sum[:]) + `"
`

	// Every download is the same archive, so the builds share their bytes.
	// Each is still its own entry, picked by its version and variant.
	torrentBuild := func(version, libtorrent string) string {
		return `
[[version.prebuilt]]
arch     = "` + runtime.GOARCH + `"
variants = { libtorrent = "` + libtorrent + `" }
url      = "https://example.com/torrent_` + version + `_v` + libtorrent + `"
sha256   = "` + hex.EncodeToString(sum[:]) + `"
`
	}

	boxedLock := lock + `
[[version.image]]
arch   = ["amd64", "arm64"]
image  = "registry.example.com/demo/boxed:2.0.0"
digest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
`

	torrentLock := "schema = 1\n\n[[version]]\nversion = \"5.3.1\"\n" + torrentBuild("5.3.1", "2.1") +
		"\n[[version]]\nversion = \"5.3.0\"\n" + torrentBuild("5.3.0", "2.1") + torrentBuild("5.3.0", "1.2")

	files := fstest.MapFS{
		"demo/recipe.toml":              {Data: []byte(testRecipe)},
		"demo/versions.lock":            {Data: []byte(lock)},
		"demo/templates/config.toml":    {Data: []byte("port = {{inputs.port}}\n")},
		"demo/templates/managed.conf":   {Data: []byte("port={{inputs.port}}\n")},
		"torrent/recipe.toml":           {Data: []byte(testTorrentRecipe)},
		"torrent/versions.lock":         {Data: []byte(torrentLock)},
		"keeper/recipe.toml":            {Data: []byte(testKeeperRecipe)},
		"keeper/versions.lock":          {Data: []byte(lock)},
		"keeper/templates/keeper.conf":  {Data: []byte("password=\"{{secrets.password}}\"\ntoken=\"{{secrets.token}}\"\n")},
		"hooked/recipe.toml":            {Data: []byte(testHookedRecipe)},
		"hooked/versions.lock":          {Data: []byte(lock)},
		"hooked/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"hooked/templates/managed.conf": {Data: []byte("port={{inputs.port}}\n")},
		"hooked/hooks/setup.sh":         {Data: []byte("#!/bin/bash\ntrue\n")},
		"boxed/recipe.toml":             {Data: []byte(testBoxedRecipe)},
		"boxed/versions.lock":           {Data: []byte(boxedLock)},
		"boxed/templates/config.toml":   {Data: []byte("port = {{inputs.port}}\n")},
		"boxed/templates/managed.conf":  {Data: []byte("port={{inputs.port}}\n")},
		"podman/recipe.toml":            {Data: []byte(testPodRecipe)},
		"web/recipe.toml":               {Data: []byte(testWebRecipe)},
		"kit/recipe.toml":               {Data: []byte(testKitRecipe)},
		"egg/recipe.toml":               {Data: []byte(testEggRecipe)},
		"egg/versions.lock":             {Data: []byte(lock)},
		"egg/templates/config.toml":     {Data: []byte("port = {{inputs.port}}\n")},
		"egg/templates/managed.conf":    {Data: []byte("port={{inputs.port}}\n")},
		"hen/recipe.toml":               {Data: []byte(testHenRecipe)},
		"hen/versions.lock":             {Data: []byte(lock)},
		"hen/templates/config.toml":     {Data: []byte("port = {{inputs.port}}\n")},
		"hen/templates/managed.conf":    {Data: []byte("port={{inputs.port}}\n")},
		"gate/recipe.toml":              {Data: []byte(testGateRecipe)},
		"shield/recipe.toml":            {Data: []byte(testShieldRecipe)},
		"caddy/recipe.toml":             {Data: []byte(testCaddyRecipe)},
		"caddy/versions.lock":           {Data: []byte(lock)},
		"routed/recipe.toml":            {Data: []byte(testRoutedRecipe)},
		"routed/versions.lock":          {Data: []byte(lock)},
		"routed/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"routed/templates/managed.conf": {Data: []byte("port={{inputs.port}}\n")},
		"site/recipe.toml":              {Data: []byte(testSiteRecipe)},
		"site/versions.lock":            {Data: []byte(lock)},
		"site/templates/config.toml":    {Data: []byte("port = {{inputs.port}}\n")},
		"site/templates/managed.conf":   {Data: []byte("port={{inputs.port}}\n")},
	}

	if len(only) > 0 {
		maps.DeleteFunc(files, func(name string, _ *fstest.MapFile) bool {
			recipe, _, _ := strings.Cut(name, "/")

			return !slices.Contains(only, recipe)
		})
	}

	recipes, err := catalog.NewCatalog(files)
	require.NoError(t, err)

	artifacts := store.NewStore(f, &releases{archive: archive}, storeDir, cacheDir)
	e := engine.NewEngine(f, recipes, state.NewRepo(f, stateDir), artifacts)
	e.SetHealthInterval(time.Millisecond)
	e.SetImages(images.NewLedger(f, imageLedger))

	// The authority gives what it is asked for, and asks the machine nothing.
	e.SetCertificates(&acme.Fake{}, "/usr/local/bin/brrito")
	f.ServeDir(proxy.LocalChallengeURL(""), proxy.ChallengeDir)

	// A test has no terminal, as a provisioning run has none.
	return &app{
		engine:   func() (engineService, error) { return e, nil },
		desired:  desired.NewRepo(f, desiredPath, desiredLock),
		machine:  f,
		terminal: func(io.Reader, io.Writer) bool { return false },
	}, f
}

// run runs brrito with the arguments and returns what it printed.
func run(t *testing.T, a *app, args ...string) (string, error) {
	t.Helper()

	var out bytes.Buffer

	command := newRootCommand(a)
	command.SetOut(&out)
	command.SetErr(io.Discard)
	command.SetArgs(args)

	err := execute(t.Context(), command)

	return out.String(), err
}

// mustRun runs a command that has to succeed.
func mustRun(t *testing.T, a *app, args ...string) string {
	t.Helper()

	out, err := run(t, a, args...)
	require.NoError(t, err)

	return out
}

// lines splits what a command printed into its lines.
func lines(out string) []string {
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}
