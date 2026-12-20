package main

import (
	"io/fs"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipetest"
)

// recipeList is the recipes that load at one end of the diff, by name, as
// recipetest reads a catalog.
type recipeList []*recipe.Recipe

func (l recipeList) List() []*recipe.Recipe {
	return l
}

func (l recipeList) named(name string) *recipe.Recipe {
	for _, r := range l {
		if r.Name == name {
			return r
		}
	}

	return nil
}

// loadAll loads every recipe that loads. One that does not runs the engine
// matrix through diffRecipe, so it is left out here.
func loadAll(fsys fs.FS) recipeList {
	names, err := catalog.Names(fsys)
	if err != nil {
		return nil
	}

	var out recipeList

	for _, name := range names {
		if r, err := catalog.Load(fsys, name); err == nil {
			out = append(out, r)
		}
	}

	return out
}

// sourceOf returns the source eachSource runs on a runtime, which names its
// subtest.
func sourceOf(runtime string) string {
	if runtime == runtimeContainer {
		return recipe.SourceImage
	}

	return recipe.SourcePrebuilt
}

// subtests returns the recipes whose subtest of a catalog test runs on a
// runtime in a run held to recipes. TestRecipe has a subtest for each recipe
// with the runtime's source, and holds it to recipetest.About: the recipe
// and what provides what it requires. A catalog test that does not run each
// source runs, as far as the plan can tell, when any recipe is held.
func (p *planner) subtests(t *suiteTest, runtime string, held map[string]bool) []string {
	if !t.Catalog || !t.runsOn(runtime) || len(held) == 0 {
		return nil
	}

	if !t.EachSource {
		var names []string

		for _, r := range p.recipes {
			if held[r.Name] {
				names = append(names, r.Name)
			}
		}

		return names
	}

	var names []string

	for _, r := range p.recipes {
		if !slices.Contains(r.Source.Kinds(), sourceOf(runtime)) {
			continue
		}

		if slices.ContainsFunc(recipetest.About(r, p.recipes), func(name string) bool { return held[name] }) {
			names = append(names, r.Name)
		}
	}

	return names
}

// subtestNames returns the subtests of a catalog test that a run held to
// recipes must pass on every release of a group, nil held being a run held
// to none: <test>/<source>/<recipe> for each recipe it runs that installs on
// all of them.
func (p *planner) subtestNames(t *suiteTest, runtime string, held map[string]bool, group []release) []string {
	if !t.Catalog || !t.EachSource || !t.runsOn(runtime) {
		return nil
	}

	var names []string

	for _, r := range p.recipes {
		runs := slices.Contains(r.Source.Kinds(), sourceOf(runtime))
		if held != nil {
			runs = slices.Contains(p.subtests(t, runtime, held), r.Name)
		}

		if runs && p.installsOn(r, runtime, group) {
			names = append(names, t.Name+"/"+sourceOf(runtime)+"/"+r.Name)
		}
	}

	return names
}

// installsOn reports whether a recipe's subtest of a runtime installs it on
// every release of a group. It skips where the recipe does not install, and
// an image's skips where the container runtime does not.
func (p *planner) installsOn(r *recipe.Recipe, runtime string, group []release) bool {
	containers := p.recipes.named(p.provider)

	return !slices.ContainsFunc(group, func(rel release) bool {
		if _, unsupported := r.Unsupported[rel.name]; unsupported {
			return true
		}

		if runtime != runtimeContainer {
			return false
		}

		if containers == nil {
			return true
		}

		_, unsupported := containers.Unsupported[rel.name]

		return unsupported
	})
}

// expectCatalog gives each job that runs whole runtimes, as the engine
// matrix and the nightly do, the subtests of the catalog tests that it must
// pass: each recipe's on each runtime that installs it on the job's
// releases. A job of two runtimes runs them one after the other with the
// same E2E_EXPECT, so each name carries its runtime there, as
// native:TestRecipe/prebuilt/sonarr.
func (p *planner) expectCatalog(jobs []job) []job {
	out := slices.Clone(jobs)

	for i, j := range out {
		if j.Run != "" || j.Expect != "" {
			continue
		}

		group := releasesOf(j.Images)
		runtimes := strings.Fields(j.Runtimes)

		var names []string

		for _, runtime := range runtimes {
			prefix := ""
			if len(runtimes) > 1 {
				prefix = runtime + ":"
			}

			for _, t := range p.head.sorted() {
				for _, name := range p.subtestNames(t, runtime, nil, group) {
					names = append(names, prefix+name)
				}
			}
		}

		out[i].Expect = strings.Join(names, " ")
	}

	return out
}

// releasesOf returns the releases of a job's images.
func releasesOf(images string) []release {
	var out []release

	for image := range strings.FieldsSeq(images) {
		for _, r := range releases {
			if r.image == image {
				out = append(out, r)
			}
		}
	}

	return out
}
