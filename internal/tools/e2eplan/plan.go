package main

import (
	"fmt"
	"io/fs"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/recipe"
)

// tree is the repository at one end of the diff, as far as the plan reads
// it: the recipes, rooted at recipes/, and the e2e suite, rooted at
// test/e2e/.
type tree struct {
	recipes fs.FS
	suite   fs.FS
}

// input is what a plan is made from.
type input struct {
	// full runs the whole matrix, as the nightly does.
	full bool
	// diff reports whether there is a diff to plan from. Without one, the
	// engine matrix runs with every build.
	diff bool
	// changed are the paths the diff changed, with both paths of a rename.
	changed []string
	base    tree
	head    tree
}

// plan is the e2e matrix and why it is what it is.
type plan struct {
	jobs []job
	why  []string
}

// buildOne is the build test an engine change runs when no build could have
// changed, so that the build path is never untested. It is the shortest.
const buildOne = "TestTransmissionBuild"

// selection is what the diff runs.
type selection struct {
	engine bool
	// builds runs every build test.
	builds bool
	// recipes holds, by runtime, the recipes whose tests run.
	recipes map[string]map[string]bool
	// tests holds, by runtime, tests that run whatever recipes they list.
	tests map[string]map[string]bool
	// refusal runs the container runtime's refusal.
	refusal                     bool
	hostBuilds, containerBuilds map[string]bool
}

type planner struct {
	in   input
	head *suite
	// base is the suite at the merge base, nil when it does not index.
	base *suite
	// provider is the recipe of the container runtime.
	provider string
	// recipes are the recipes that load at the head, by name.
	recipes recipeList
	sel     selection
	why     []string
}

// makePlan makes the plan of an input.
func makePlan(in input) (*plan, error) {
	head, err := indexSuite(in.head.suite)
	if err != nil && (in.full || !in.diff) {
		return nil, err
	}

	p := &planner{
		in:       in,
		head:     head,
		provider: providerOf(in.head.recipes),
		recipes:  loadAll(in.head.recipes),
		sel: selection{
			recipes:         map[string]map[string]bool{runtimeNative: {}, runtimeContainer: {}},
			tests:           map[string]map[string]bool{runtimeNative: {}, runtimeContainer: {}},
			hostBuilds:      map[string]bool{},
			containerBuilds: map[string]bool{},
		},
	}

	if in.diff && !in.full {
		if base, err := indexSuite(in.base.suite); err == nil {
			p.base = base
		}
	}

	var jobs []job

	switch {
	case err != nil:
		// The test job fails on such a suite too, and says why.
		p.because("the e2e suite does not parse at the head, so the engine matrix runs with every build: %s", err)

		p.head = &suite{tests: map[string]*suiteTest{}}
		p.sel.engine, p.sel.builds = true, true
		jobs = p.jobs()
	case in.full:
		p.because("the whole matrix runs, as the nightly does")

		jobs = append(p.expectCatalog(nightlyJobs), p.packBuilds(p.buildTests(), nil)...)
	case !in.diff:
		p.because("there is no diff to plan from, so the engine matrix runs with every build")

		p.sel.engine, p.sel.builds = true, true
		jobs = p.jobs()
	default:
		p.selectPaths()
		jobs = p.jobs()
	}

	return &plan{jobs: jobs, why: p.why}, nil
}

func (p *planner) because(format string, args ...any) {
	p.why = append(p.why, fmt.Sprintf(format, args...))
}

// providerOf returns the recipe that provides the container runtime, empty
// when none loads.
func providerOf(fsys fs.FS) string {
	names, err := catalog.Names(fsys)
	if err != nil {
		return ""
	}

	for _, name := range names {
		r, err := catalog.Load(fsys, name)
		if err == nil && slices.Contains(r.Provides, containerRuntime) {
			return name
		}
	}

	return ""
}

// selectPaths selects what each changed path runs.
func (p *planner) selectPaths() {
	var engine, builds, none, files []string

	apps := map[string]bool{}

	for _, path := range p.in.changed {
		switch kind, name := classify(path); kind {
		case pathNone:
			none = append(none, path)
		case pathEngine:
			engine = append(engine, path)
		case pathEngineBuilds:
			builds = append(builds, path)
		case pathRecipe:
			apps[name] = true
		case pathSuite:
			if !slices.Contains(files, name) {
				files = append(files, name)
			}
		}
	}

	if len(builds) > 0 {
		p.sel.engine, p.sel.builds = true, true
		p.because("the engine matrix runs with every build, for %s", listed(builds))
	}

	if len(engine) > 0 {
		p.sel.engine = true
		p.because("the engine matrix runs, for %s", listed(engine))
	}

	if len(none) > 0 {
		p.because("no e2e for %s", listed(none))
	}

	for _, app := range slices.Sorted(maps.Keys(apps)) {
		p.selectRecipe(app)
	}

	for _, file := range files {
		p.selectFile(file)
	}
}

// listed names a few paths, and how many more there are.
func listed(paths []string) string {
	const shown = 3
	if len(paths) <= shown {
		return strings.Join(paths, ", ")
	}

	return fmt.Sprintf("%s and %d more", strings.Join(paths[:shown], ", "), len(paths)-shown)
}

func (p *planner) selectRecipe(app string) {
	c := diffRecipe(app, p.in.base.recipes, p.in.head.recipes)
	for _, why := range c.why {
		p.because("recipe %s %s", app, why)
	}

	p.sel.engine = p.sel.engine || c.engine
	p.sel.refusal = p.sel.refusal || c.refusal

	p.selectRuntime(runtimeNative, app, c.native)
	p.selectRuntime(runtimeContainer, app, c.container)

	// A container test installs a recipe without an image from its download
	// or its package, beside the image of another: TestDeluge's nginx, and
	// the ruTorrent of TestRutorrent's image subtest. What runs such a recipe
	// natively runs those too, where there are any.
	if c.native && !c.container && app != p.provider && !p.hasImage(app) && p.listedOn(runtimeContainer, app) {
		p.sel.recipes[runtimeContainer][app] = true
	}

	if c.init {
		p.sel.tests[runtimeNative]["TestInit"] = true
	}

	if c.hostBuild {
		p.selectBuild(app, p.sel.hostBuilds)
	}

	if c.containerBuild {
		p.selectBuild(app, p.sel.containerBuilds)
	}
}

// selectRuntime runs a recipe's tests on a runtime. A run held to a recipe
// no test lists would run nothing and pass, so such a recipe runs nothing
// there. A catalog test's subtest of the recipe counts.
func (p *planner) selectRuntime(runtime, app string, selected bool) {
	switch {
	case !selected:
	case p.listedOn(runtime, app):
		p.sel.recipes[runtime][app] = true
	default:
		p.because("recipe %s is listed by no test of the %s runtime, so nothing of it runs there", app, runtime)
	}
}

// hasImage reports whether a recipe has an image at the head.
func (p *planner) hasImage(app string) bool {
	r, err := loadRecipe(p.in.head.recipes, app)

	return err == nil && r != nil && r.Source.Image != nil
}

// listedOn reports whether a run of a runtime held to a recipe runs a test:
// one that lists the recipe, or a catalog test's subtest about it.
func (p *planner) listedOn(runtime, app string) bool {
	return slices.ContainsFunc(p.head.sorted(), func(t *suiteTest) bool {
		return t.runsOn(runtime) && (slices.Contains(t.Recipes, app) || len(p.subtests(t, runtime, map[string]bool{app: true})) > 0)
	})
}

// selectBuild selects a recipe's build test, Test<Recipe>Build.
func (p *planner) selectBuild(app string, into map[string]bool) {
	name := ownTest(app, "Build")
	if t, ok := p.head.test(name); ok && t.runsOn(runtimeBuild) {
		into[name] = true

		return
	}

	p.because("recipe %s has no build test, %s, so its build does not run", app, name)
}

// selectFile selects the tests whose code reaches a file of the suite, at
// the head or at the merge base. An engine test or a catalog test among
// them runs the engine matrix.
func (p *planner) selectFile(file string) {
	tests := map[string]*suiteTest{}

	for _, t := range p.head.reaching(file) {
		tests[t.Name] = t
	}

	if p.base != nil {
		for _, t := range p.base.reaching(file) {
			if t, ok := p.head.test(t.Name); ok {
				tests[t.Name] = t
			}
		}
	}

	if len(tests) == 0 {
		// Such as a file of an init or a TestMain, whose side effects the
		// index does not follow.
		p.sel.engine = true
		p.because("test/e2e/%s is reached by no test, so the engine matrix runs", file)

		return
	}

	names := slices.Sorted(maps.Keys(tests))

	var engine []string

	for _, name := range names {
		t := tests[name]
		if t.engine() || t.Catalog {
			engine = append(engine, name)
		}

		p.selectTest(t)
	}

	p.because("test/e2e/%s is reached by %s", file, listed(names))

	if len(engine) > 0 {
		p.sel.engine = true
		p.because("of them %s list no recipe of their own, so the engine matrix runs", listed(engine))
	}
}

func (p *planner) selectTest(t *suiteTest) {
	if t.engine() || t.Catalog {
		return
	}

	for _, runtime := range t.Runtimes {
		switch runtime {
		case runtimeBuild:
			p.sel.hostBuilds[t.Name] = true
		default:
			p.sel.tests[runtime][t.Name] = true
		}
	}

	if p.provider != "" && t.Name == ownTest(p.provider, "") {
		p.sel.refusal = true
	}
}

func (p *planner) jobs() []job {
	var jobs []job

	if p.sel.engine {
		jobs = append(jobs, p.expectCatalog(engineJobs)...)
	}

	jobs = append(jobs, p.runtimeJobs(runtimeNative)...)
	jobs = append(jobs, p.runtimeJobs(runtimeContainer)...)
	jobs = append(jobs, p.refusalJobs()...)
	jobs = append(jobs, p.hostBuildJobs()...)
	jobs = append(jobs, p.containerBuildJobs()...)

	return jobs
}

// releasesFor returns the releases a recipe's jobs of a runtime run on: every
// release natively, and in containers the releases with Quadlet. A release
// the engine matrix runs the whole runtime on is left out.
func (p *planner) releasesFor(runtime string, quadlet bool) []release {
	var out []release

	for _, r := range releases {
		if r.quadlet != quadlet && runtime == runtimeContainer {
			continue
		}

		if p.sel.engine && engineCovers(runtime, r.name) {
			continue
		}

		out = append(out, r)
	}

	return out
}

// held is the run of one runtime's recipe jobs: the tests it runs, the
// recipes it is held to, and the -run that narrows it when a recipe was
// added only to let a selected test run.
type held struct {
	tests   map[string]*suiteTest
	recipes []string
	run     string
}

// hold works out the run of a runtime: the tests that list a selected
// recipe, a catalog test that has a subtest about one, and the selected
// tests. A selected test that lists none of the recipes adds one it lists,
// and -run then keeps the tests of that recipe out.
func (p *planner) hold(runtime string) held {
	recipes := maps.Clone(p.sel.recipes[runtime])
	h := held{tests: map[string]*suiteTest{}}

	for _, t := range p.head.sorted() {
		if t.runsOn(runtime) && (len(p.subtests(t, runtime, recipes)) > 0 || slices.ContainsFunc(t.Recipes, func(r string) bool { return recipes[r] })) {
			h.tests[t.Name] = t
		}
	}

	narrow := false

	for _, name := range slices.Sorted(maps.Keys(p.sel.tests[runtime])) {
		if _, ok := h.tests[name]; ok {
			continue
		}

		t, ok := p.head.test(name)
		if !ok || len(t.Recipes) == 0 {
			continue
		}

		h.tests[name] = t
		narrow = true

		if !slices.ContainsFunc(t.Recipes, func(r string) bool { return recipes[r] }) {
			recipes[p.quietRecipe(runtime, t.Recipes, h)] = true
		}
	}

	h.recipes = slices.Sorted(maps.Keys(recipes))
	if narrow {
		h.run = "^(" + strings.Join(slices.Sorted(maps.Keys(h.tests)), "|") + ")$"
	}

	return h
}

// quietRecipe picks the recipe a selected test adds to a run so that it
// runs: the first it lists that brings in no subtest of a catalog test the
// run already has, since -run cannot keep such a subtest out. TestInit adds
// nginx, whose package TestRecipe does not test, and not qui. With none
// such, it is the first.
func (p *planner) quietRecipe(runtime string, listed []string, h held) string {
	for _, name := range listed {
		quiet := true

		for _, t := range h.tests {
			if len(p.subtests(t, runtime, map[string]bool{name: true})) > 0 {
				quiet = false
			}
		}

		if quiet {
			return name
		}
	}

	return listed[0]
}

// expect returns the tests a run of a runtime must pass on each release of
// a group: every test it runs, each of which passes on every release of its
// runtime that a recipe's job runs on. A test of both runtimes is expected
// by its subtest of the runtime, and a catalog test by its subtest of each
// recipe it runs that installs on every release of the group.
func (p *planner) expect(runtime string, h held, group []release) string {
	var names []string

	add := func(t *suiteTest) {
		switch {
		case t == nil || !t.runsOn(runtime):
		case t.Catalog:
			names = append(names, p.subtestNames(t, runtime, h.held(), group)...)
		case t.EachSource:
			names = append(names, t.Name+"/"+sourceOf(runtime))
		default:
			names = append(names, t.Name)
		}
	}

	for _, t := range h.tests {
		add(t)
	}

	slices.Sort(names)

	return strings.Join(names, " ")
}

// held returns the recipes the run is held to, as a set.
func (h held) held() map[string]bool {
	set := make(map[string]bool, len(h.recipes))
	for _, name := range h.recipes {
		set[name] = true
	}

	return set
}

// runtimeJobs packs the run of a runtime into jobs of several releases each.
func (p *planner) runtimeJobs(runtime string) []job {
	if len(p.sel.recipes[runtime]) == 0 && len(p.sel.tests[runtime]) == 0 {
		return nil
	}

	rels := p.releasesFor(runtime, true)
	if len(rels) == 0 {
		return nil
	}

	h := p.hold(runtime)

	var total, longest float64

	for _, t := range h.tests {
		if !t.Catalog {
			m := minutesOf(t, runtime)
			total += m
			longest = max(longest, m)

			continue
		}

		// Each subtest of a catalog test runs beside the others.
		for _, name := range p.subtests(t, runtime, h.held()) {
			m := subtestMinutes(t, runtime, name)
			total += m
			longest = max(longest, m)
		}
	}

	perRelease := releaseMinutes + max(longest, total/parallelTests)

	jobs := make([]job, 0, len(rels))

	for _, group := range splitReleases(rels, perRelease, recipeJobCap-jobMinutes) {
		jobs = append(jobs, job{
			Name:       releaseNames(group, ""),
			Label:      runtime + ", " + shortList(h.recipes),
			Images:     imagesOf(group),
			Runtimes:   runtime,
			Recipes:    strings.Join(h.recipes, ","),
			Run:        h.run,
			Expect:     p.expect(runtime, h, group),
			E2ETimeout: strconv.Itoa(recipeE2ETimeout) + "m",
			Timeout:    len(group)*recipeE2ETimeout + 10,
			Minutes:    roundMinutes(jobMinutes + float64(len(group))*perRelease),
		})
	}

	return jobs
}

// refusalJobs runs the container runtime's own test where it is refused, on
// the releases without Quadlet.
func (p *planner) refusalJobs() []job {
	if !p.sel.refusal || p.provider == "" {
		return nil
	}

	rels := p.releasesFor(runtimeContainer, false)
	if len(rels) == 0 {
		return nil
	}

	test := ownTest(p.provider, "")
	perRelease := releaseMinutes + minutesOf(&suiteTest{Name: test}, runtimeContainer)

	return []job{{
		Name:       releaseNames(rels, ""),
		Label:      runtimeContainer + ", refusal",
		Images:     imagesOf(rels),
		Runtimes:   runtimeContainer,
		Recipes:    p.provider,
		Run:        "^" + test + "$",
		Expect:     test,
		E2ETimeout: strconv.Itoa(recipeE2ETimeout) + "m",
		Timeout:    len(rels)*recipeE2ETimeout + 10,
		Minutes:    roundMinutes(jobMinutes + float64(len(rels))*perRelease),
	}}
}

// buildTests returns every test of the build runtime, and those of
// hostBuilds when the suite has none, which is when it does not parse.
func (p *planner) buildTests() []string {
	var names []string

	for _, t := range p.head.sorted() {
		if t.runsOn(runtimeBuild) {
			names = append(names, t.Name)
		}
	}

	if len(names) == 0 {
		return slices.Sorted(maps.Keys(hostBuilds))
	}

	return names
}

func (p *planner) hostBuildJobs() []job {
	switch {
	case p.sel.builds:
		return p.packBuilds(p.buildTests(), nil)
	case len(p.sel.hostBuilds) > 0:
		return p.packBuilds(slices.Sorted(maps.Keys(p.sel.hostBuilds)), nil)
	case p.sel.engine:
		if _, ok := p.head.test(buildOne); !ok {
			return nil
		}

		return p.packBuilds([]string{buildOne}, []string{"debian-13"})
	default:
		return nil
	}
}

// hostRuns returns the releases a build test builds on with the host
// builder. A test missing from hostBuilds builds on the releases where its
// recipe's host build runs, for newBuildMinutes each, and is expected to
// pass as a whole.
func (p *planner) hostRuns(name string) map[string]buildRun {
	if runs, ok := hostBuilds[name]; ok {
		return runs
	}

	t, ok := p.head.test(name)
	if !ok || len(t.Recipes) == 0 {
		return nil
	}

	r, err := loadRecipe(p.in.head.recipes, t.Recipes[0])
	if err != nil || r == nil {
		return nil
	}

	runs := map[string]buildRun{}

	for _, rel := range hostBuildReleases(r) {
		runs[rel] = buildRun{minutes: newBuildMinutes}
	}

	return runs
}

// hostBuildReleases returns the releases a recipe's host build runs on, with
// the default of each variant.
func hostBuildReleases(r *recipe.Recipe) []string {
	b := r.Source.Build
	if b == nil || !slices.Contains(b.Builders, recipe.BuilderHost) || b.Host == nil {
		return nil
	}

	defaults := map[string]string{}
	for name, v := range r.Variants {
		defaults[name] = v.Default
	}

	var out []string

	for _, rel := range releases {
		if _, unsupported := r.Unsupported[rel.name]; unsupported {
			continue
		}

		if _, unsupported := b.Host.UnsupportedFor(rel.name, defaults); !unsupported {
			out = append(out, rel.name)
		}
	}

	return out
}

func (p *planner) containerBuildJobs() []job {
	jobs := make([]job, 0, len(p.sel.containerBuilds))

	for _, name := range slices.Sorted(maps.Keys(p.sel.containerBuilds)) {
		run, ok := containerBuilds[name]
		if !ok {
			run = buildRun{minutes: containerBuildTimeout / 2}
		}

		rel := releaseNamed(containerBuildRelease)

		jobs = append(jobs, job{
			Name:       rel.name,
			Label:      "build, container, " + appOf(name),
			Images:     rel.image,
			Runtimes:   runtimeBuild,
			Builder:    recipe.BuilderContainer,
			Run:        "^" + name + "$",
			Expect:     expectOf(name, run),
			E2ETimeout: strconv.Itoa(containerBuildTimeout) + "m",
			Timeout:    containerBuildTimeout + 5,
			Minutes:    roundMinutes(jobMinutes + run.minutes),
		})
	}

	return jobs
}

// appOf returns the recipe a build test is named after.
func appOf(test string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(test, "Test"), "Build"))
}

func expectOf(test string, run buildRun) string {
	if run.last == "" {
		return test
	}

	return test + "/" + run.last
}

func releaseNames(rels []release, suffix string) string {
	names := make([]string, 0, len(rels))
	for _, r := range rels {
		names = append(names, r.name+suffix)
	}

	return strings.Join(names, ", ")
}

func imagesOf(rels []release) string {
	images := make([]string, 0, len(rels))
	for _, r := range rels {
		images = append(images, r.image)
	}

	return strings.Join(images, " ")
}

// shortList names up to three recipes, and how many more there are.
func shortList(names []string) string {
	const shown = 3
	if len(names) <= shown {
		return strings.Join(names, ", ")
	}

	return fmt.Sprintf("%s +%d", strings.Join(names[:shown], ", "), len(names)-shown)
}

func roundMinutes(m float64) float64 {
	return math.Round(m*10) / 10
}
