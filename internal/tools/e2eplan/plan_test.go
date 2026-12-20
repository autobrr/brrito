package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	everyImage   = []string{"images:debian/12", "images:debian/13", "images:ubuntu/22.04", "images:ubuntu/24.04", "images:ubuntu/26.04"}
	quadletImage = []string{"images:debian/13", "images:ubuntu/24.04", "images:ubuntu/26.04"}
)

func TestPlan_Docs(t *testing.T) {
	p := newFixture(t).touch("README.md", "docs/recipes.md", "LICENSE", "schema/recipe.json", ".github/pull_request_template.md").plan()

	assert.Empty(t, p.jobs)
	assert.Contains(t, p.summary(), "No e2e job runs.")
}

func TestPlan_Engine(t *testing.T) {
	p := newFixture(t).touch("internal/engine/plan.go", "go.sum").plan()

	builds := labelled(p.jobs, "build")
	require.Len(t, builds, 1, "one build keeps the build path tested")
	assert.Equal(t, "debian-13-vm", builds[0].Name)
	assert.Equal(t, "^(TestTransmissionBuild)$", builds[0].Run)
	assert.Equal(t, "TestTransmissionBuild/remove", builds[0].Expect)

	checkWhole(t, engineJobs, p.jobs)
	assert.Len(t, p.jobs, len(engineJobs)+1)
}

func TestPlan_UnknownPathRunsTheEngine(t *testing.T) {
	p := newFixture(t).touch("something/new.txt").plan()

	checkWhole(t, engineJobs, p.jobs)
}

func TestPlan_EngineBuilds(t *testing.T) {
	for _, path := range []string{
		"internal/build/builder.go", "internal/host/build.go", "internal/engine/build.go",
		".github/workflows/ci.yml", "internal/tools/e2eplan/builds.go",
	} {
		t.Run(path, func(t *testing.T) {
			p := newFixture(t).touch(path).plan()

			checkWhole(t, engineJobs, p.jobs)
			checkEveryBuild(t, labelled(p.jobs, "build"))
		})
	}
}

// checkEveryBuild holds packed build jobs to hostBuilds: each test on each
// of its releases once, in a VM, and no job past buildJobCap.
func checkEveryBuild(t *testing.T, jobs []job) {
	t.Helper()

	want := map[string]bool{}

	for test, runs := range hostBuilds {
		for rel, run := range runs {
			want[rel+" "+expectOf(test, run)] = true
		}
	}

	got := map[string]bool{}

	for _, j := range jobs {
		assert.Equal(t, "1", j.VM, j.Name)
		assert.Equal(t, "build", j.Runtimes, j.Name)
		assert.LessOrEqual(t, j.Minutes, buildJobCap, j.Name)

		for image := range strings.FieldsSeq(j.Images) {
			for expect := range strings.FieldsSeq(j.Expect) {
				key := releaseOfImage(image) + " " + expect
				assert.False(t, got[key], "%s runs twice", key)
				got[key] = true

				assert.Contains(t, j.Run, strings.Split(expect, "/")[0])
			}
		}
	}

	assert.Equal(t, want, got)
}

func releaseOfImage(image string) string {
	for _, r := range releases {
		if r.image == image {
			return r.name
		}
	}

	return image
}

func TestPlan_RecipeBump(t *testing.T) {
	p := newFixture(t).
		edit("recipes/sonarr/versions.lock", sonarrPrebuiltSHA, otherSHA).
		edit("recipes/sonarr/versions.lock", sonarrImageDigest, "sha256:"+otherSHA).
		plan()

	native := labelled(p.jobs, "native")
	container := labelled(p.jobs, "container")
	assert.Len(t, p.jobs, len(native)+len(container), "no engine and no build job")

	assert.Equal(t, everyImage, imagesOfJobs(native))
	assert.Equal(t, quadletImage, imagesOfJobs(container))
	// Two releases a job, about ten minutes each, by #107's minutes of
	// TestRecipe's Sonarr subtest. A runner of the org's 20 per release
	// would be five.
	assert.Len(t, native, 3)
	assert.Len(t, container, 1)

	for _, j := range native {
		assert.Equal(t, "sonarr", j.Recipes)
		assert.Empty(t, j.Run)
		// Every test that lists Sonarr, and none of them skips natively.
		assert.Equal(t, "TestFreshMachine TestFreshMachineCaddy TestRecipe/prebuilt/sonarr TestRouteApps TestRouteAppsCaddy TestSonarr/prebuilt TestSwitchProxy", j.Expect)
		assert.LessOrEqual(t, j.Minutes, recipeJobCap)
		assert.Equal(t, "20m", j.E2ETimeout)
		assert.Greater(t, j.Timeout, strings.Count(j.Images, " ")*recipeE2ETimeout+recipeE2ETimeout)
	}

	for _, j := range container {
		assert.Equal(t, "TestPodman TestRecipe/image/sonarr TestSonarr/image", j.Expect)
		assert.LessOrEqual(t, j.Minutes, recipeJobCap)
	}
}

func TestPlan_RecipeBesideTheEngine(t *testing.T) {
	p := newFixture(t).
		edit("recipes/sonarr/versions.lock", sonarrPrebuiltSHA, otherSHA).
		edit("recipes/sonarr/versions.lock", sonarrImageDigest, "sha256:"+otherSHA).
		touch("internal/engine/plan.go").
		plan()

	native := labelled(p.jobs[len(engineJobs):], "native")
	container := labelled(p.jobs[len(engineJobs):], "container")

	assert.Equal(t, []string{"images:debian/12", "images:ubuntu/24.04", "images:ubuntu/26.04"}, imagesOfJobs(native),
		"the engine matrix runs the whole native suite on Debian 13 and Ubuntu 22.04")
	assert.Equal(t, []string{"images:debian/13", "images:ubuntu/26.04"}, imagesOfJobs(container),
		"the engine matrix runs the whole container suite on Ubuntu 24.04")
}

func TestPlan_HostBuild(t *testing.T) {
	p := newFixture(t).editAll("recipes/qbittorrent/versions.lock", qbittorrentSource, otherSHA).plan()

	require.Len(t, p.jobs, 2, "%+v", p.jobs)

	for _, j := range p.jobs {
		assert.Equal(t, "^(TestQbittorrentBuild)$", j.Run)
		assert.Equal(t, "TestQbittorrentBuild/upgrade", j.Expect)
		assert.Equal(t, "1", j.VM)
		assert.Empty(t, j.Builder)
	}

	assert.Equal(t, "debian-13-vm", p.jobs[0].Name)
	assert.Equal(t, "ubuntu-26.04-vm", p.jobs[1].Name)
}

func TestPlan_BuildsOfOneAppPackAcrossReleases(t *testing.T) {
	p := newFixture(t).edit("recipes/transmission/build/build.sh", "set -eu\n", "set -eux\n").plan()

	require.Len(t, p.jobs, 1, "five Transmission builds take 17 minutes")
	assert.Equal(t, "debian-12-vm, debian-13-vm, ubuntu-22.04-vm, ubuntu-24.04-vm, ubuntu-26.04-vm", p.jobs[0].Name)
	assert.Equal(t, everyImage, imagesOfJobs(p.jobs))
	assert.Equal(t, 5*buildE2ETimeout+10, p.jobs[0].Timeout)
}

func TestPlan_ContainerBuild(t *testing.T) {
	p := newFixture(t).
		editAll("recipes/qbittorrent/versions.lock", qtbaseURL, "qt/6.11/6.11.0/submodules/qtbase-everywhere-src-6.11.0.tar.xz").
		editAll("recipes/qbittorrent/versions.lock", qtbaseSHA, otherSHA).
		plan()

	require.Len(t, p.jobs, 1)

	j := p.jobs[0]
	assert.Equal(t, "debian-13", j.Name)
	assert.Equal(t, "build, container, qbittorrent", j.Label)
	assert.Equal(t, "container", j.Builder)
	assert.Empty(t, j.VM)
	assert.Equal(t, "^TestQbittorrentBuild$", j.Run)
	assert.Equal(t, "TestQbittorrentBuild/upgrade", j.Expect)
	assert.Equal(t, "90m", j.E2ETimeout)
}

func TestPlan_ContainerRuntime(t *testing.T) {
	p := newFixture(t).edit("recipes/podman/recipe.toml", `debian-12      = []`, `debian-12      = ["uidmap"]`).plan()

	assert.Empty(t, labelled(p.jobs, "native"))
	assert.Equal(t, quadletImage, imagesOfJobs(labelled(p.jobs, "container, podman")))

	refusal := labelled(p.jobs, "container, refusal")
	require.Len(t, refusal, 1)
	assert.Equal(t, "images:debian/12 images:ubuntu/22.04", refusal[0].Images)
	assert.Equal(t, "podman", refusal[0].Recipes)
	assert.Equal(t, "^TestPodman$", refusal[0].Run)
	assert.Equal(t, "TestPodman", refusal[0].Expect)

	for _, j := range labelled(p.jobs, "container, podman") {
		assert.Contains(t, j.Expect, "TestPodman")
	}
}

func TestPlan_ContainerRuntimeBesideTheEngine(t *testing.T) {
	p := newFixture(t).
		edit("recipes/podman/recipe.toml", `debian-12      = []`, `debian-12      = ["uidmap"]`).
		touch("internal/engine/plan.go").
		plan()

	refusal := labelled(p.jobs, "container, refusal")
	require.Len(t, refusal, 1)
	assert.Equal(t, "images:debian/12", refusal[0].Images, "the engine matrix runs the refusal on Ubuntu 22.04")
}

func TestPlan_NewRecipe(t *testing.T) {
	p := newFixture(t).copyRecipe("sonarr", "lidarr").plan()

	native := labelled(p.jobs, "native")
	require.NotEmpty(t, native)

	for _, j := range native {
		// TestInit runs held to nginx, which no subtest of TestRecipe is
		// about, and -run keeps nginx's other tests out.
		assert.Equal(t, "lidarr,nginx", j.Recipes)
		assert.Equal(t, "^(TestInit|TestRecipe)$", j.Run)
		assert.Equal(t, "TestInit TestRecipe/prebuilt/lidarr", j.Expect)
	}

	assert.Equal(t, everyImage, imagesOfJobs(native))

	container := labelled(p.jobs, "container")
	assert.Equal(t, quadletImage, imagesOfJobs(container))

	for _, j := range container {
		assert.Equal(t, "lidarr", j.Recipes)
		assert.Empty(t, j.Run)
		assert.Equal(t, "TestRecipe/image/lidarr", j.Expect)
	}

	assert.Empty(t, labelled(p.jobs, "build"))
	assert.NotContains(t, p.summary(), "listed by no test")
}

func TestPlan_NewRecipeOfOneSource(t *testing.T) {
	p := newFixture(t).copyRecipe("caddy", "caddy2").plan()

	assert.Empty(t, labelled(p.jobs, "container"), "caddy has no image")

	for _, j := range labelled(p.jobs, "native") {
		assert.Contains(t, strings.Fields(j.Expect), "TestRecipe/prebuilt/caddy2")
	}
}

// TestPlan_RecipeOthersRequire holds a change of rTorrent to the subtests
// TestRecipe runs held to it: rTorrent's and ruTorrent's, which requires it.
func TestPlan_RecipeOthersRequire(t *testing.T) {
	p := newFixture(t).edit("recipes/rtorrent/versions.lock", rtorrentPrebuiltSHA, otherSHA).plan()

	native := labelled(p.jobs, "native")
	require.NotEmpty(t, native)

	for _, j := range native {
		assert.Equal(t, "rtorrent", j.Recipes)
		assert.Subset(t, strings.Fields(j.Expect), []string{"TestRecipe/prebuilt/rtorrent", "TestRecipe/prebuilt/rutorrent"})
	}

	assert.Empty(t, labelled(p.jobs, "container"), "the lock's image did not change")
}

func TestPlan_RecipeUnsupportedOnARelease(t *testing.T) {
	p := newFixture(t).
		edit("recipes/sonarr/versions.lock", sonarrPrebuiltSHA, otherSHA).
		edit("recipes/sonarr/recipe.toml", "\n[route]", "\n[unsupported]\ndebian-12 = \"too old\"\n\n[route]").
		plan()

	native := labelled(p.jobs, "native")
	require.NotEmpty(t, native)

	for _, j := range native {
		hasDebian12 := strings.Contains(j.Images, "images:debian/12")
		assert.Equal(t, !hasDebian12, slices.Contains(strings.Fields(j.Expect), "TestRecipe/prebuilt/sonarr"),
			"%s: the subtest skips where the recipe does not install", j.Name)
	}
}

func TestPlan_RecipeWithoutAnImageInContainerTests(t *testing.T) {
	p := newFixture(t).edit("recipes/nginx/recipe.toml", `"Web server and reverse proxy"`, `"Web server"`).plan()

	container := labelled(p.jobs, "container")
	require.NotEmpty(t, container, "TestDeluge installs nginx beside Deluge's image")
	assert.Equal(t, quadletImage, imagesOfJobs(container))

	for _, j := range container {
		assert.Equal(t, "nginx", j.Recipes)
		assert.Equal(t, "TestDeluge TestRutorrent/image", j.Expect)
	}

	assert.Equal(t, everyImage, imagesOfJobs(labelled(p.jobs, "native")))
}

func TestPlan_RecipeWithoutANativeTest(t *testing.T) {
	p := newFixture(t).edit("recipes/deluge/recipe.toml", `description = "libtorrent line Deluge runs on.`, `description = "The libtorrent line Deluge runs on.`).plan()

	assert.Empty(t, labelled(p.jobs, "native"), "no test of the native runtime lists Deluge")
	assert.NotEmpty(t, labelled(p.jobs, "container"))
	assert.NotEmpty(t, labelled(p.jobs, "build"))
	assert.Contains(t, p.why, "recipe deluge is listed by no test of the native runtime, so nothing of it runs there")
}

func TestPlan_SuiteFile(t *testing.T) {
	p := newFixture(t).edit("test/e2e/routephp_test.go", "func TestRoutePHP(", "// changed\nfunc TestRoutePHP(").plan()

	require.NotEmpty(t, p.jobs)

	for _, j := range p.jobs {
		assert.Equal(t, "native", j.Runtimes)
		assert.Equal(t, "caddy,nginx", j.Recipes)
		assert.Equal(t, "^(TestRoutePHP|TestRoutePHPCaddy)$", j.Run)
		assert.Equal(t, "TestRoutePHP TestRoutePHPCaddy", j.Expect)
	}

	assert.Equal(t, everyImage, imagesOfJobs(p.jobs))
}

func TestPlan_SuiteFileOfABuild(t *testing.T) {
	p := newFixture(t).edit("test/e2e/deluge_test.go", "func TestDelugeBuild(", "// changed\nfunc TestDelugeBuild(").plan()

	builds := labelled(p.jobs, "build")
	require.NotEmpty(t, builds)

	for _, j := range builds {
		assert.Equal(t, "^(TestDelugeBuild)$", j.Run)
	}

	assert.ElementsMatch(t, everyImage, imagesOfJobs(builds))

	container := labelled(p.jobs, "container")
	require.NotEmpty(t, container)
	assert.Equal(t, "TestDeluge", container[0].Expect)
}

func TestPlan_SuiteFileNoTestReaches(t *testing.T) {
	p := newFixture(t).write("test/e2e/zz_test.go", "//go:build e2e\n\npackage e2e\n\nfunc init() {}\n").plan()

	checkWhole(t, engineJobs, p.jobs)
}

func TestPlan_SharedBuildHelpersRunEveryBuild(t *testing.T) {
	p := newFixture(t).edit("test/e2e/build_test.go", "func buildMachine(", "// changed\nfunc buildMachine(").plan()

	checkEveryBuild(t, labelled(p.jobs, "build"))
}

func TestPlan_SharedHelpersRunTheEngine(t *testing.T) {
	for _, file := range []string{"helpers_test.go", "e2e_test.go", "source_test.go", "recipe_test.go", "version_test.go"} {
		t.Run(file, func(t *testing.T) {
			p := newFixture(t).write("test/e2e/"+file, mustRead(t, "../../../test/e2e/"+file)+"\n// changed\n").plan()

			checkWhole(t, engineJobs, p.jobs)
		})
	}
}

// checkWhole holds the jobs that run whole runtimes, at the start of jobs,
// to want: the same jobs, each expecting the subtest of TestRecipe of each
// recipe that has the runtime's source and installs on its releases.
func checkWhole(t *testing.T, want, jobs []job) {
	t.Helper()

	require.GreaterOrEqual(t, len(jobs), len(want))

	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	podman, err := c.FindByName("podman")
	require.NoError(t, err)

	for i, w := range want {
		got := jobs[i]

		if w.Run == "" {
			runtimes := strings.Fields(w.Runtimes)

			var names []string

			for _, runtime := range runtimes {
				for _, r := range c.List() {
					source := map[string]string{runtimeNative: "prebuilt", runtimeContainer: "image"}[runtime]
					if !slices.Contains(r.Source.Kinds(), source) {
						continue
					}

					installs := true

					for image := range strings.FieldsSeq(w.Images) {
						rel := releaseOfImage(image)
						_, unsupported := r.Unsupported[rel]
						_, noRuntime := podman.Unsupported[rel]
						installs = installs && !unsupported && (runtime == runtimeNative || !noRuntime)
					}

					if installs {
						name := "TestRecipe/" + source + "/" + r.Name
						if len(runtimes) > 1 {
							name = runtime + ":" + name
						}

						names = append(names, name)
					}
				}
			}

			w.Expect = strings.Join(names, " ")
			assert.NotEmpty(t, w.Expect, "%s expects every subtest of TestRecipe", w.Name)
		}

		assert.Equal(t, w, got)
	}
}

func TestPlan_FullExpectsEveryRecipe(t *testing.T) {
	f := newFixture(t)

	p, err := makePlan(input{full: true, head: f.head})
	require.NoError(t, err)

	byName := map[string]string{}
	for _, j := range p.jobs[:len(nightlyJobs)] {
		byName[j.Name+" "+j.Label] = j.Expect
	}

	debian12 := strings.Fields(byName["debian-12 native, container"])
	assert.Contains(t, debian12, "native:TestRecipe/prebuilt/sonarr")
	assert.NotContains(t, byName["debian-12 native, container"], "container:", "no image runs without Quadlet")
	assert.Contains(t, strings.Fields(byName["ubuntu-24.04 container"]), "TestRecipe/image/deluge")
	assert.Contains(t, strings.Fields(byName["debian-13-vm container"]), "TestRecipe/image/sonarr")
	assert.NotContains(t, byName["debian-13 native"], "nginx", "a packaged recipe has no subtest")
}

func TestPlan_FullRunsArm64(t *testing.T) {
	f := newFixture(t)

	p, err := makePlan(input{full: true, head: f.head})
	require.NoError(t, err)

	var arm []job

	for _, j := range p.jobs {
		if j.Runner != "" {
			arm = append(arm, j)
		}
	}

	require.Len(t, arm, 2, "native and container on Debian 13")

	for _, j := range arm {
		assert.Equal(t, armRunner, j.Runner)
		assert.Equal(t, "images:debian/13", j.Images)
		assert.Empty(t, j.VM, "no VM on arm64")
		assert.Contains(t, j.Expect, "TestRecipe/", "the arm64 column of the table")
	}

	assert.Equal(t, "native", arm[0].Runtimes)
	assert.Equal(t, "container", arm[1].Runtimes)

	for _, j := range p.jobs {
		if j.Runtimes == runtimeBuild {
			assert.Empty(t, j.Runner, "builds run on amd64")
		}
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	return string(data)
}

func TestPlan_SuiteThatDoesNotParse(t *testing.T) {
	p := newFixture(t).write("test/e2e/broken_test.go", "package e2e\nfunc {").plan()

	// Without an index there is no TestRecipe to expect.
	assert.Equal(t, engineJobs, p.jobs[:len(engineJobs)])
	checkEveryBuild(t, labelled(p.jobs, "build"))
	assert.Contains(t, p.summary(), "does not parse")
}

func TestPlan_Full(t *testing.T) {
	f := newFixture(t)

	p, err := makePlan(input{full: true, head: f.head})
	require.NoError(t, err)
	checkJobs(t, p.jobs)

	checkWhole(t, nightlyJobs, p.jobs)
	checkEveryBuild(t, p.jobs[len(nightlyJobs):])
	assert.Empty(t, labelled(p.jobs, "build, container"), "the container builder stays in its weekly workflow")
}

func TestPlan_NoDiff(t *testing.T) {
	f := newFixture(t)

	p, err := makePlan(input{head: f.head})
	require.NoError(t, err)
	checkJobs(t, p.jobs)

	checkWhole(t, engineJobs, p.jobs)
	checkEveryBuild(t, p.jobs[len(engineJobs):])
}

func TestSplitReleases(t *testing.T) {
	sizes := func(groups [][]release) []int {
		out := make([]int, 0, len(groups))
		for _, g := range groups {
			out = append(out, len(g))
		}

		return out
	}

	assert.Equal(t, []int{5}, sizes(splitReleases(releases, 1.5, 8.5)))
	assert.Equal(t, []int{2, 2, 1}, sizes(splitReleases(releases, 4.2, 8.5)))
	assert.Equal(t, []int{3, 2}, sizes(splitReleases(releases, 2.8, 8.5)))
	assert.Equal(t, []int{1, 1, 1, 1, 1}, sizes(splitReleases(releases, 9, 8.5)), "a release past the cap gets a job of its own")
	var flat []release
	for _, g := range splitReleases(releases, 4.2, 8.5) {
		flat = append(flat, g...)
	}

	assert.Equal(t, releases, flat, "the order is kept")
}

func TestClassify(t *testing.T) {
	tests := []struct {
		path string
		kind pathKind
		name string
	}{
		{"README.md", pathNone, ""},
		{"recipes/sonarr/README.md", pathNone, ""},
		{"docs/usage.md", pathNone, ""},
		{"docs/images/x.png", pathNone, ""},
		{"LICENSE", pathNone, ""},
		{"schema/recipe.schema.json", pathNone, ""},
		{".github/dependabot.yml", pathNone, ""},
		{".github/pull_request_template.md", pathNone, ""},
		{"recipes/sonarr/versions.lock", pathRecipe, "sonarr"},
		{"recipes/qbittorrent/build/patches/qbittorrent/x.patch", pathRecipe, "qbittorrent"},
		{"recipes/embed.go", pathEngine, ""},
		{"test/e2e/arr_test.go", pathSuite, "arr_test.go"},
		{"test/e2e/testdata/x", pathEngine, ""},
		{"test/install/install_test.go", pathEngine, ""},
		{"internal/engine/plan.go", pathEngine, ""},
		{"internal/engine/build.go", pathEngineBuilds, ""},
		{"internal/build/builder.go", pathEngineBuilds, ""},
		{"internal/host/local.go", pathEngineBuilds, ""},
		{".github/workflows/ci.yml", pathEngineBuilds, ""},
		{".github/workflows/nightly.yml", pathEngine, ""},
		{"internal/tools/e2eplan/builds.go", pathEngineBuilds, ""},
		{"internal/tools/e2eplan/plan.go", pathEngine, ""},
		{"go.mod", pathEngine, ""},
		{"Makefile", pathEngine, ""},
		{"install.sh", pathEngine, ""},
	}

	for _, tt := range tests {
		kind, name := classify(tt.path)
		assert.Equal(t, tt.kind, kind, tt.path)
		assert.Equal(t, tt.name, name, tt.path)
	}
}
