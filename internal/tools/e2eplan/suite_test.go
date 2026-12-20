package main

import (
	"maps"
	"os"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func realSuite(t *testing.T) *suite {
	t.Helper()

	s, err := indexSuite(os.DirFS("../../../test/e2e"))
	require.NoError(t, err)

	return s
}

// TestIndexSuite_Runtimes holds the index to the runtimes each test ran on
// in CI: the runtime of each job of #100 it passed in. A new test goes in
// here, which is where a runtime the index gets wrong shows, to be put in
// runtimeOverrides.
func TestIndexSuite_Runtimes(t *testing.T) {
	native := []string{runtimeNative}
	container := []string{runtimeContainer}
	both := []string{runtimeContainer, runtimeNative}
	build := []string{runtimeBuild}

	want := map[string][]string{
		"TestApply": native, "TestApplyImage": container, "TestAutobrr": both,
		"TestCaddy": native, "TestCaddyTLS": native, "TestDeluge": container, "TestDelugeBuild": build,
		"TestFreshMachine": native, "TestFreshMachineCaddy": native,
		"TestHostApt": native, "TestHostIsolated": native, "TestHostIsolatedUnnested": native,
		"TestHostPodman": container, "TestHostUsers": native,
		"TestInit": native, "TestInstallScript": native, "TestJellyfin": both, "TestLocalPort": both, "TestNetronome": both,
		"TestNginx": native, "TestNoCACertificates": native, "TestPodman": container,
		"TestProwlarr": both, "TestQbittorrent": both, "TestQbittorrentBuild": build,
		"TestQui": both, "TestRadarr": both, "TestRecipe": both,
		"TestRoute": native, "TestRouteApps": native, "TestRouteAppsCaddy": native,
		"TestRoutePHP": native, "TestRoutePHPCaddy": native,
		"TestRtorrent": both, "TestRtorrentBuild": build, "TestRutorrent": both,
		"TestSonarr": both, "TestSwitchProxy": native, "TestTLS": native,
		"TestTransmission": native, "TestTransmissionBuild": build,
		"TestVersion": native,
	}

	s := realSuite(t)

	got := map[string][]string{}
	for name, test := range s.tests {
		got[name] = test.Runtimes
	}

	assert.Equal(t, want, got)

	for name := range runtimeOverrides {
		assert.Contains(t, s.tests, name, "runtimeOverrides names a test the suite does not have")
	}
}

func TestIndexSuite_Lists(t *testing.T) {
	s := realSuite(t)

	sonarr, ok := s.test("TestSonarr")
	require.True(t, ok)
	assert.Equal(t, []string{"sonarr", "podman"}, sonarr.Recipes)
	assert.True(t, sonarr.EachSource)
	assert.False(t, sonarr.Catalog)

	podman, ok := s.test("TestPodman")
	require.True(t, ok)
	assert.Equal(t, []string{"podman", "autobrr", "qui", "qbittorrent", "sonarr", "radarr", "prowlarr"}, podman.Recipes,
		"a constant, a variable and an append resolve")

	recipe, ok := s.test("TestRecipe")
	require.True(t, ok)
	assert.True(t, recipe.Catalog, "its subtests list their recipes with usesAbout")
	assert.True(t, recipe.EachSource)
	assert.Empty(t, recipe.Recipes)
	assert.False(t, recipe.engine())

	version, ok := s.test("TestVersion")
	require.True(t, ok)
	assert.True(t, version.engine())

	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	for _, test := range s.sorted() {
		for _, name := range test.Recipes {
			_, err := c.FindByName(name)
			assert.NoError(t, err, "%s lists %s", test.Name, name)
		}
	}
}

func TestIndexSuite_Reach(t *testing.T) {
	s := realSuite(t)

	names := func(tests []*suiteTest) []string {
		out := make([]string, 0, len(tests))
		for _, test := range tests {
			out = append(out, test.Name)
		}

		return out
	}

	assert.Equal(t, []string{"TestRoutePHP", "TestRoutePHPCaddy"}, names(s.reaching("routephp_test.go")))
	assert.Subset(t, names(s.reaching("build_test.go")), []string{"TestDelugeBuild", "TestQbittorrentBuild", "TestRtorrentBuild", "TestTransmissionBuild"},
		"buildMachine is in build_test.go")
	assert.Len(t, s.reaching("e2e_test.go"), len(s.tests), "launch is in e2e_test.go")
	assert.Empty(t, s.reaching("nothing_test.go"))
}

// TestIndexSuite_Code holds the index to what it reads in code of its own.
func TestIndexSuite_Code(t *testing.T) {
	files := fstest.MapFS{
		"a_test.go": {Data: []byte(`package e2e

import (
	"testing"

	"example.com/incus"
)

const app = "app"

var others = []string{"b", "c"}

func only(t *testing.T, runtime string) {}

const (
	runtimeNative    = "native"
	runtimeContainer = "container"
)

func launch(t *testing.T) { only(t, runtimeNative) }

func launchNesting(t *testing.T) { only(t, runtimeContainer) }

func uses(t *testing.T, names ...string) {}

type thing struct{}

func (thing) start(t *testing.T) { launchNesting(t) }

func TestA(t *testing.T) {
	uses(t, app, "a")
	launch(t)
}

func TestB(t *testing.T) {
	uses(t, append([]string{app}, others...)...)
	var x thing
	x.start(t)
	incus.Launch()
}

func TestEngine(t *testing.T) {
	launch(t)
}

func helper(t *testing.T) { uses(t, "dynamic") }

func TestCatalog(t *testing.T) {
	helper(t)
}

func notATest(t *testing.T) {}
`)},
		"b_test.go": {Data: []byte(`package e2e

import "testing"

func Launch() {}

func TestC(t *testing.T) {
	uses(t, "c")
	launch(t)
	Launch()
}
`)},
		"helper.go": {Data: []byte("package e2e\n")},
	}

	s, err := indexSuite(files)
	require.NoError(t, err)

	assert.Equal(t, []string{"TestA", "TestB", "TestC", "TestCatalog", "TestEngine"}, slices.Sorted(maps.Keys(s.tests)))

	a := s.tests["TestA"]
	assert.Equal(t, []string{"app", "a"}, a.Recipes)
	assert.Equal(t, []string{runtimeNative}, a.Runtimes)

	b := s.tests["TestB"]
	assert.Equal(t, []string{"app", "b", "c"}, b.Recipes)
	assert.Equal(t, []string{runtimeContainer}, b.Runtimes, "a method is reached by its name")
	assert.False(t, b.files["b_test.go"], "incus.Launch is the package's, not Launch of b_test.go")

	assert.True(t, s.tests["TestC"].files["b_test.go"])
	assert.True(t, s.tests["TestEngine"].engine())
	assert.True(t, s.tests["TestCatalog"].Catalog)

	unresolved := fstest.MapFS{"a_test.go": {Data: []byte(`package e2e

import "testing"

func uses(t *testing.T, names ...string) {}

func TestA(t *testing.T) {
	uses(t, names()...)
}
`)}}

	_, err = indexSuite(unresolved)
	assert.ErrorContains(t, err, "could not read the recipes TestA lists")
}

func TestOwnTest(t *testing.T) {
	assert.Equal(t, "TestQbittorrent", ownTest("qbittorrent", ""))
	assert.Equal(t, "TestQbittorrentBuild", ownTest("qbittorrent", "Build"))
	assert.Equal(t, "TestFileBrowser", ownTest("file-browser", ""))
}

// TestTables holds the plan's tables to the suite and the recipes.
func TestTables(t *testing.T) {
	s := realSuite(t)

	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	for _, test := range s.sorted() {
		if !test.runsOn(runtimeBuild) {
			continue
		}

		runs, ok := hostBuilds[test.Name]
		if !assert.True(t, ok, "hostBuilds has no row for %s", test.Name) {
			continue
		}

		r, err := c.FindByName(test.Recipes[0])
		require.NoError(t, err)

		assert.ElementsMatch(t, hostBuildReleases(r), slices.Collect(maps.Keys(runs)),
			"%s builds on the releases where recipe %s's host build runs", test.Name, r.Name)
	}

	for name := range hostBuilds {
		test, ok := s.test(name)
		assert.True(t, ok && test.runsOn(runtimeBuild), "hostBuilds names %s, which is no build test", name)
	}

	for name := range containerBuilds {
		test, ok := s.test(name)
		require.True(t, ok, "containerBuilds names %s, which the suite does not have", name)

		r, err := c.FindByName(test.Recipes[0])
		require.NoError(t, err)
		assert.Contains(t, r.Source.Build.Builders, "container", "%s builds on the container builder", r.Name)
	}

	for name := range testMinutes {
		assert.Contains(t, s.tests, name, "testMinutes names a test the suite does not have")
	}

	_, ok := s.test(buildOne)
	assert.True(t, ok)

	assert.Equal(t, "podman", providerOf(recipes.FS))
}
