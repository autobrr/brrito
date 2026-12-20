package main

import (
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/recipe"
)

// containerRuntime is what a recipe provides when the container runtime
// needs it: Podman's. Its own test runs on every release, as the refusal on
// a release without Quadlet.
const containerRuntime = "container-runtime"

// recipeChange is what one recipe's diff runs.
type recipeChange struct {
	native, container bool
	// refusal runs the container runtime's refusal, on the releases
	// without Quadlet.
	refusal bool
	// hostBuild and containerBuild run the recipe's build test on that
	// builder.
	hostBuild, containerBuild bool
	// init runs TestInit, for a recipe brrito init now lists.
	init bool
	// engine runs the engine matrix, for a diff the plan cannot follow.
	engine bool
	why    []string
}

func (c *recipeChange) note(why string) {
	c.why = append(c.why, why)
}

// loadRecipe reads one recipe at one end of the diff. It returns no recipe
// and no error when the end has none.
func loadRecipe(fsys fs.FS, app string) (*recipe.Recipe, error) {
	if _, err := fs.Stat(fsys, app+"/recipe.toml"); err != nil {
		return nil, nil //nolint:nilnil // an end without the recipe is no error
	}

	r, err := catalog.Load(fsys, app)
	if err != nil {
		return nil, err //nolint:wrapcheck // catalog.Load names the recipe
	}

	return r, nil
}

// diffRecipe compares a recipe at the merge base and at the head.
func diffRecipe(app string, base, head fs.FS) recipeChange {
	var c recipeChange

	after, err := loadRecipe(head, app)
	if err != nil {
		c.engine = true
		c.note("does not load at the head, so the engine matrix runs: " + err.Error())

		return c
	}

	before, err := loadRecipe(base, app)

	switch {
	case after == nil && before == nil && err == nil:
		c.note("has no recipe.toml at either end, and nothing runs")
	case after == nil:
		c.engine = true
		c.note("is removed, so the engine matrix runs")
	case err != nil:
		// A schema the head's code no longer reads, most likely.
		c.note("does not load at the merge base, so every runtime of it runs")
		c.definition(after, after)
	case before == nil:
		c.note("is new, so every runtime of it runs, and TestInit, whose menu grew")
		c.definition(after, after)
		c.init = true
	default:
		c.compare(before, after)
	}

	return c
}

// definition runs what a change to the recipe beyond its lock runs: native,
// and container when the recipe has an image. A recipe of the container
// runtime runs the container runtime alone, and its refusal.
//
// A recipe with a build runs its build too, whatever changed: the default
// source and a variant's default pick what a build compiles, and are outside
// [source.build].
func (c *recipeChange) definition(before, after *recipe.Recipe) {
	switch {
	case slices.Contains(after.Provides, containerRuntime):
		c.container = true
		c.refusal = true
	default:
		c.native = true
		c.container = c.container || before.Source.Image != nil || after.Source.Image != nil
	}

	if before.Source.Build != nil || after.Source.Build != nil {
		c.build(after)
	}
}

// build runs the recipe's build on the host builder, or on the container
// builder when the recipe has no host build.
func (c *recipeChange) build(r *recipe.Recipe) {
	switch {
	case r.Source.Build == nil:
	case slices.Contains(r.Source.Build.Builders, recipe.BuilderHost):
		c.hostBuild = true
	case slices.Contains(r.Source.Build.Builders, recipe.BuilderContainer):
		c.containerBuild = true
	}
}

func (c *recipeChange) compare(before, after *recipe.Recipe) {
	if !reflect.DeepEqual(withoutBuild(before), withoutBuild(after)) {
		c.note("changed beyond its lock and its build")
		c.definition(before, after)
	}

	c.compareBuild(before, after)
	c.compareLock(before, after)

	if len(c.why) == 0 {
		c.note("parses the same at both ends, and nothing runs")
	}
}

// withoutBuild returns the recipe without its lock and its build, which the
// plan compares on their own. The digest goes too: it hashes every file Parse
// read, the build script, the patches and a comment among them, so it would
// tell a change apart that the fields themselves already show or that renders
// nothing.
func withoutBuild(r *recipe.Recipe) recipe.Recipe {
	out := *r
	out.Lock = nil
	out.Digest = ""
	out.Source.Build = nil
	out.Patches = nil

	out.Scripts = maps.Clone(r.Scripts)
	if r.Source.Build != nil {
		delete(out.Scripts, r.Source.Build.Script)
	}

	return out
}

// compareBuild compares [source.build] with its script and its patches.
// What the builders share runs the host build, and the container builder's
// image runs the container build.
func (c *recipeChange) compareBuild(before, after *recipe.Recipe) {
	shared := func(r *recipe.Recipe) any {
		b := r.Source.Build
		if b == nil {
			return nil
		}

		return []any{b.Script, r.Scripts[b.Script], b.Patches, r.Patches, b.Bins, b.Builders, b.Host}
	}

	container := func(r *recipe.Recipe) *recipe.BuildContainer {
		if r.Source.Build == nil {
			return nil
		}

		return r.Source.Build.Container
	}

	if !reflect.DeepEqual(shared(before), shared(after)) {
		c.note("changed its build, its script or a patch")
		c.build(after)
	}

	if !reflect.DeepEqual(container(before), container(after)) && after.Source.Build != nil &&
		slices.Contains(after.Source.Build.Builders, recipe.BuilderContainer) {
		c.note("changed the container builder's image")
		c.containerBuild = true
	}
}

// compareLock compares the lock by kind of entry: a download runs the native
// runtime, an image the container runtime, and a build the host build. A new
// build source only the container builder compiles, such as qBittorrent's
// Qt, runs the container build, which nothing else on a pull request runs.
func (c *recipeChange) compareLock(before, after *recipe.Recipe) {
	if !reflect.DeepEqual(lockView(before, lockPrebuilt), lockView(after, lockPrebuilt)) {
		c.note("changed a [[version.prebuilt]]")
		c.native = true
	}

	if !reflect.DeepEqual(lockView(before, lockImages), lockView(after, lockImages)) {
		c.note("changed a [[version.image]]")
		c.container = true
	}

	if !reflect.DeepEqual(lockView(before, buildsFor(recipe.BuilderHost)), lockView(after, buildsFor(recipe.BuilderHost))) {
		c.note("changed a [[version.build]]")
		c.build(after)
	}

	if added := newContainerSources(before, after); len(added) > 0 && after.Source.Build != nil &&
		slices.Contains(after.Source.Build.Builders, recipe.BuilderContainer) {
		c.note("added a build source only the container builder compiles: " + strings.Join(added, ", "))
		c.containerBuild = true
	}
}

// lockVersion is one version of a lock, with the entries of one kind.
type lockVersion struct {
	version string
	entries any
}

// lockView returns the versions of a lock that have entries of one kind, in
// the lock's order, each with those entries. Two views differ when an entry
// of the kind was added, removed, moved to another version or changed, or
// when the versions that have one were reordered, and are alike when only
// entries of another kind changed.
func lockView(r *recipe.Recipe, entries func(v recipe.LockVersion) any) []lockVersion {
	if r.Lock == nil {
		return nil
	}

	var view []lockVersion

	for _, v := range r.Lock.Versions {
		if e := entries(v); e != nil {
			view = append(view, lockVersion{version: v.Version, entries: e})
		}
	}

	return view
}

func lockPrebuilt(v recipe.LockVersion) any {
	if len(v.Prebuilt) == 0 {
		return nil
	}

	return v.Prebuilt
}

func lockImages(v recipe.LockVersion) any {
	if len(v.Images) == 0 {
		return nil
	}

	return v.Images
}

// buildView is one build entry, with the sources a builder takes.
type buildView struct {
	variants map[string]string
	sources  []recipe.BuildSource
}

func buildsFor(builder string) func(v recipe.LockVersion) any {
	return func(v recipe.LockVersion) any {
		if len(v.Builds) == 0 {
			return nil
		}

		builds := make([]buildView, 0, len(v.Builds))
		for _, b := range v.Builds {
			builds = append(builds, buildView{variants: b.Variants, sources: b.SourcesFor(builder)})
		}

		return builds
	}
}

// newContainerSources returns the build sources only the container builder
// compiles that the head's lock has and the merge base's does not, by name
// and URL. A version bump that keeps qBittorrent's Qt adds none, and one that
// moves Qt adds it.
func newContainerSources(before, after *recipe.Recipe) []string {
	sources := func(r *recipe.Recipe) map[recipe.BuildSource]bool {
		out := map[recipe.BuildSource]bool{}
		if r.Lock == nil {
			return out
		}

		for _, v := range r.Lock.Versions {
			for _, b := range v.Builds {
				for _, s := range b.Sources {
					if s.Builder == recipe.BuilderContainer {
						out[s] = true
					}
				}
			}
		}

		return out
	}

	had := sources(before)

	var added []string

	for s := range sources(after) {
		if !had[s] {
			added = append(added, s.Name+" "+s.URL)
		}
	}

	slices.Sort(added)

	return added
}
