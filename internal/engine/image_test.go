package engine

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const demoImageSource = `
[source.image]
image  = "registry.example.com/demo/demo"
config = "/config"
owner  = "user"
`

// demoImageLock is the demo lock with a version that is out as an image
// alone, newer than every download, and an image of the newest download.
const demoImageLock = `
schema = 1

[[version]]
version = "3.0.0"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "registry.example.com/demo/demo:3.0.0"
digest = "sha256:` + testSHA256 + `"

[[version]]
version = "2.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/demo_2.0.0_linux_x86_64.tar.gz"
sha256 = "` + testSHA256 + `"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "registry.example.com/demo/demo:2.0.0"
digest = "sha256:` + testSHA256 + `"

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/demo_1.0.0_linux_x86_64.tar.gz"
sha256 = "` + testSHA256 + `"
`

// withImage gives the demo recipe an image beside its download.
func withImage(t *testing.T, e *Engine, defaultKind string) {
	t.Helper()

	const afterBins = "bins = [\"demo\"]\n"
	require.Contains(t, demoRecipe, afterBins)

	recipeTOML := strings.Replace(demoRecipe, afterBins, afterBins+demoImageSource, 1)
	recipeTOML = strings.Replace(recipeTOML, `default = "prebuilt"`, `default = "`+defaultKind+`"`, 1)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":            {Data: []byte(recipeTOML)},
		"demo/versions.lock":          {Data: []byte(demoImageLock)},
		"demo/templates/config.toml":  {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
	})
	require.NoError(t, err)

	e.recipes = c
}

// A recipe that lists an image beside its download installs the download,
// and never a version that is out as an image alone.
func TestInstall_ImageBesideTheDownload(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)
	withImage(t, e, recipe.SourcePrebuilt)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version)
	assert.Equal(t, recipe.SourcePrebuilt, instance.Source)

	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "3.0.0"})
	require.EqualError(t, err, "recipe demo has no amd64 build of version 3.0.0: the newest version with one is 2.0.0")
	assert.True(t, errors.IsInvalid(err))
}

func TestInstall_ImageByDefault(t *testing.T) {
	e, _, _ := newEngine(t)
	withImage(t, e, recipe.SourceImage)

	_, err := e.Install(t.Context(), demoRequest)
	require.EqualError(t, err, "recipe demo installs from an image, and this brrito runs no containers")
	assert.True(t, errors.IsInvalid(err))
}

// An instance that runs the download goes on doing so when its recipe makes
// the image the default.
func TestUpgrade_ImageBecomesTheDefault(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
	require.NoError(t, err)

	e, _, _ = withEngine(t, f)
	withImage(t, e, recipe.SourceImage)

	plan, err := e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))

	status, err := e.Status(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", status.Instance.Version)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version, "the newest version with a download")
	assert.Equal(t, recipe.SourcePrebuilt, instance.Source)

	// A second instance would be a new install, from the image.
	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "second"})
	require.EqualError(t, err, "recipe demo installs from an image, and this brrito runs no containers")
}

const boxedRecipe = `
schema      = 1
name        = "demo"
description = "The demo app, shipped as an image alone"

[inputs.port]
type    = "port"
default = 7474

[source]
default = "image"

[source.image]
image  = "registry.example.com/demo/demo"
config = "/config"
owner  = "user"
exec   = ["serve", "--port={{inputs.port}}"]

[[dir]]
path = "{{config_dir}}"

[health]
http = "/healthz"
port = "{{inputs.port}}"
`

const boxedLock = `
schema = 1

[[version]]
version = "3.0.0"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "registry.example.com/demo/demo:3.0.0"
digest = "sha256:` + testSHA256 + `"
`

// A recipe with an image alone has no download for the engine to fall back
// on. It is refused, for a new instance and for one from when the recipe had
// a download, which can still be removed.
func TestInstall_ImageAlone(t *testing.T) {
	const wantErr = "recipe demo installs from an image, and this brrito runs no containers"

	boxed, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":   {Data: []byte(boxedRecipe)},
		"demo/versions.lock": {Data: []byte(boxedLock)},
	})
	require.NoError(t, err)

	e, f, repo := newEngine(t)
	healthy(f)

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	e, _, _ = withEngine(t, f)
	e.recipes = boxed

	for name, run := range map[string]func() error{
		"plan": func() error { _, err := e.Plan(t.Context(), demoRequest); return err },
		"upgrade": func() error {
			_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
			return err
		},
		"doctor": func() error { _, err := e.Doctor(t.Context(), demoKey); return err },
		"second": func() error {
			_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "second"})
			return err
		},
	} {
		err := run()
		require.ErrorContains(t, err, wantErr, name)
		assert.True(t, errors.IsInvalid(err), name)
	}

	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	_, err = repo.FindByKey(demoKey)
	require.Error(t, err)
}
