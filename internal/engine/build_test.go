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

const demoBuildSource = `
[source.build]
script   = "build/build.sh"
bins     = ["bin/demo"]
builders = ["host"]

[source.build.host]
packages = ["build-essential"]
`

// demoBuildLock is the demo lock with a version that has a build alone.
const demoBuildLock = demoLock + demoBuildVersion

// demoBuildVersion is a version of the demo app that the lock has as a build
// alone, older than every download.
const demoBuildVersion = `
[[version]]
version = "0.9.0"

[[version.build]]

[[version.build.source]]
name   = "demo"
url    = "https://example.com/demo-0.9.0.tar.gz"
sha256 = "` + testSHA256 + `"
`

// withBuild gives the demo recipe a build beside its download, or as its one
// source when alone is set.
func withBuild(t *testing.T, e *Engine, defaultKind string, alone bool) {
	t.Helper()

	const prebuilt = "[source.prebuilt]\nbins = [\"demo\"]\n"
	require.Contains(t, demoRecipe, prebuilt)

	recipeTOML := strings.Replace(demoRecipe, prebuilt, prebuilt+demoBuildSource, 1)
	lock := demoBuildLock

	if alone {
		recipeTOML = strings.Replace(demoRecipe, prebuilt, demoBuildSource, 1)
		lock = "schema = 1\n" + demoBuildVersion
	}

	recipeTOML = strings.Replace(recipeTOML, `default = "prebuilt"`, `default = "`+defaultKind+`"`, 1)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":            {Data: []byte(recipeTOML)},
		"demo/versions.lock":          {Data: []byte(lock)},
		"demo/build/build.sh":         {Data: []byte("#!/bin/sh\nmake install PREFIX=\"$BRRITO_OUT\"\n")},
		"demo/templates/config.toml":  {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
	})
	require.NoError(t, err)

	e.recipes = c
}

// A recipe that lists a build beside its download installs the download.
func TestInstall_BuildBesideTheDownload(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)
	withBuild(t, e, recipe.SourcePrebuilt, false)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, recipe.SourcePrebuilt, instance.Source)
	assert.Equal(t, "2.0.0", instance.Version)

	// A version the lock has as a build alone is no download.
	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "0.9.0"})
	require.Error(t, err)
	assert.True(t, errors.IsInvalid(err))
}

// This brrito runs no build, so an install from one is refused before
// anything changes, and names the sources that do install.
func TestInstall_Build(t *testing.T) {
	const wantErr = "recipe demo has a build source, and this brrito builds nothing yet: install it with --source prebuilt"

	tests := []struct {
		name        string
		defaultKind string
		alone       bool
		source      string
		wantErr     string
	}{
		{name: "asked", defaultKind: recipe.SourcePrebuilt, source: recipe.SourceBuild, wantErr: wantErr},
		{name: "by_default", defaultKind: recipe.SourceBuild, wantErr: wantErr},
		{name: "alone", defaultKind: recipe.SourceBuild, alone: true, wantErr: "recipe demo has a build source, and this brrito builds nothing yet"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newEngine(t)
			healthy(f)
			withBuild(t, e, tt.defaultKind, tt.alone)

			req := demoRequest
			req.Source = tt.source

			_, err := e.Plan(t.Context(), req)
			require.EqualError(t, err, tt.wantErr)
			assert.True(t, errors.IsInvalid(err))

			_, err = e.Install(t.Context(), req)
			require.EqualError(t, err, tt.wantErr)

			instances, err := repo.List()
			require.NoError(t, err)
			assert.Empty(t, instances)
		})
	}
}

// An instance from the download is not told to remove itself and install
// from the build, which would then be refused.
func TestInstall_BuildForAnInstanceOfTheDownload(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)
	withBuild(t, e, recipe.SourcePrebuilt, false)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	req := demoRequest
	req.Source = recipe.SourceBuild

	// The instance runs from the download already, so the refusal gives no
	// --source to install with.
	_, err = e.Plan(t.Context(), req)
	require.EqualError(t, err, "recipe demo has a build source, and this brrito builds nothing yet: instance ze0s/demo runs from its prebuilt source")

	// The instance stays on its download when the build becomes the
	// default, as it would for an image.
	withBuild(t, e, recipe.SourceBuild, false)

	plan, err := e.Plan(t.Context(), demoRequest)
	require.NoError(t, err)
	assert.Equal(t, recipe.SourcePrebuilt, plan.Instance.Source)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, recipe.SourcePrebuilt, instance.Source)
}

// boxBuildCatalog is the demo recipe with a download, an image and a build,
// the build by default, and a Podman recipe that does not install on Debian
// 12.
func boxBuildCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()

	const prebuilt = "[source.prebuilt]\nbins = [\"demo\"]\n"

	recipeTOML := boxRecipe(t)
	require.Contains(t, recipeTOML, prebuilt)

	recipeTOML = strings.Replace(recipeTOML, prebuilt, prebuilt+demoBuildSource, 1)
	recipeTOML = strings.Replace(recipeTOML, `default = "prebuilt"`, `default = "build"`, 1)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":            {Data: []byte(recipeTOML)},
		"demo/versions.lock":          {Data: []byte(boxLock + demoBuildVersion)},
		"demo/build/build.sh":         {Data: []byte("#!/bin/sh\nmake install PREFIX=\"$BRRITO_OUT\"\n")},
		"demo/templates/config.toml":  {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
		"podman/recipe.toml":          {Data: []byte(podRecipe + "\n[unsupported]\ndebian-12 = \"it ships Podman 4.3\"\n")},
	})
	require.NoError(t, err)

	return c
}

// The refusal names only the sources that install on the machine, and the
// refusal of an image there does not offer the build.
func TestInstall_Build_AdviceOnRelease(t *testing.T) {
	e, f, _ := bareBoxEngine(t)
	e.recipes = boxBuildCatalog(t)

	require.NoError(t, f.WriteFile(osRelease, []byte(debian12), 0o644))

	_, err := e.Plan(t.Context(), demoRequest)
	require.EqualError(t, err, "recipe demo has a build source, and this brrito builds nothing yet: install it with --source prebuilt")

	_, err = e.Plan(t.Context(), boxRequest)
	require.EqualError(t, err, "recipe demo requires container-runtime, which nothing installed provides to ze0s/demo: recipe podman does not install on debian-12: it ships Podman 4.3: "+
		"demo installs here from its prebuilt source, without --source image")

	require.NoError(t, f.WriteFile(osRelease, []byte(ubuntu24), 0o644))

	_, err = e.Plan(t.Context(), demoRequest)
	require.EqualError(t, err, "recipe demo has a build source, and this brrito builds nothing yet: install it with --source prebuilt or --source image")
}
