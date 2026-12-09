package engine

import (
	"testing"
	"testing/fstest"

	"github.com/autobrr/bale/internal/catalog"
	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/internal/store"

	"github.com/stretchr/testify/require"
)

const (
	testStateDir = "/var/lib/bale"
	testStoreDir = "/opt/bale/store"
	testHome     = "/home/ze0s"

	testSHA256 = "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420"
)

// demoRecipe uses every part of the schema the planner reads, which the
// first shipped recipe does not.
const demoRecipe = `
schema      = 1
name        = "demo"
description = "A demo app, 100% made up"
homepage    = "https://example.com"

[inputs.host]
type    = "string"
default = "127.0.0.1"

[inputs.port]
type    = "port"
default = 7474

[inputs.peer_port]
type = "port"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["demo"]

[[dir]]
path = "{{config_dir}}"
perm = "0700"

[[dir]]
path = "{{config_dir}}/logs"

[[file]]
path     = "{{config_dir}}/config.toml"
template = "templates/config.toml"
mode     = "seed"
perm     = "0600"

[[file]]
path     = "{{config_dir}}/managed.conf"
template = "templates/managed.conf"
mode     = "managed"

[service]
exec = "{{bin}}/demo --config={{config_dir}} --port={{inputs.port}}"

[service.env]
DEMO_HOST   = "{{inputs.host}}"
DEMO_BANNER = 'say "hi" to C:\demo, 100% of the time'

[health]
http = "/healthz"
port = "{{inputs.port}}"
`

const demoLock = `
schema = 1

[[version]]
version = "2.0.0"

[version.prebuilt.amd64]
url    = "https://example.com/demo_2.0.0_linux_x86_64.tar.gz"
sha256 = "` + testSHA256 + `"

[version.prebuilt.arm64]
url    = "https://example.com/demo_2.0.0_linux_arm64.tar.gz"
sha256 = "` + testSHA256 + `"

[[version]]
version = "1.0.0"

[version.prebuilt.amd64]
url    = "https://example.com/demo_1.0.0_linux_x86_64.tar.gz"
sha256 = "` + testSHA256 + `"
`

// requiredRecipe has an input the user has to set.
const requiredRecipe = `
schema      = 1
name        = "required"
description = "An app that needs a token"

[inputs.token]
type = "string"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["required"]

[[file]]
path     = "{{config_dir}}/{{inputs.token}}/config.toml"
template = "templates/config.toml"
mode     = "seed"
`

func testCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":               {Data: []byte(demoRecipe)},
		"demo/versions.lock":             {Data: []byte(demoLock)},
		"demo/templates/config.toml":     {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf":    {Data: []byte("peer_port={{inputs.peer_port}}\n")},
		"required/recipe.toml":           {Data: []byte(requiredRecipe)},
		"required/versions.lock":         {Data: []byte(demoLock)},
		"required/templates/config.toml": {Data: []byte("token = \"{{inputs.token}}\"\n")},
	})
	require.NoError(t, err)

	return c
}

// newEngine returns an engine on a machine that has one user and nothing
// installed.
func newEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	f := host.NewFake()
	f.AddUser(host.User{Name: "ze0s", UID: 1000, GID: 1000, Home: testHome})
	require.NoError(t, f.MkdirAll(testHome, 0o755))
	require.NoError(t, f.Chown(testHome, 1000, 1000))
	require.NoError(t, f.MkdirAll("/etc/systemd/system", 0o755))

	repo := state.NewRepo(f, testStateDir)

	e := NewEngine(f, testCatalog(t), repo, store.NewStore(f, nil, testStoreDir, testStateDir+"/cache"))
	e.arch = "amd64"

	return e, f, repo
}
