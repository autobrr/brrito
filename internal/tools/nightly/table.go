package main

import (
	"cmp"
	"maps"
	"slices"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/tools/nightly/record"
)

// statusSchema is the version of status.json and of each file under runs/.
const statusSchema = 1

// Results of a cell beyond a record's.
const (
	// untested is a cell the run should have filled and did not: its job
	// died, timed out or was cancelled before the subtest wrote its record.
	untested = "untested"
)

// column is a release on an architecture, a column of the table.
type column struct {
	Release string `json:"release"`
	Arch    string `json:"arch"`
}

// columns are what the nightly runs TestRecipe on: every release on amd64,
// and Debian 13 on arm64, on GitHub's arm64 runner.
func columns() []column {
	out := make([]column, 0, len(recipe.Releases)+1)
	for _, release := range recipe.Releases {
		out = append(out, column{Release: release, Arch: "amd64"})
	}

	return append(out, column{Release: "debian-13", Arch: "arm64"})
}

// tableSources are the sources TestRecipe runs, in the order of a cell.
var tableSources = []string{recipe.SourcePrebuilt, recipe.SourceImage}

// status is status.json, and each run's file under runs/.
type status struct {
	Schema int    `json:"schema"`
	Run    int64  `json:"run"`
	URL    string `json:"url,omitzero"`
	Commit string `json:"commit"`
	Date   string `json:"date"`
	// Recipes are the recipes of the table with their level, and the
	// recipes TestRecipe does not run with why.
	Recipes []recipeRow `json:"recipes,omitzero"`
	Cells   []cell      `json:"cells"`
	// Jobs are the jobs of the run that failed, by name.
	FailedJobs []string `json:"failed_jobs,omitzero"`
}

// recipeRow is a recipe of the table.
type recipeRow struct {
	Name    string `json:"name"`
	Default string `json:"default"`
	// Level is the quality level, from the last seven runs. Empty for a
	// recipe that is not in the table.
	Level string `json:"level,omitzero"`
	// Missing says why the table has no cells of the recipe.
	Missing string `json:"missing,omitzero"`
}

// cell is a recipe from a source on a release and architecture.
type cell struct {
	Recipe  string `json:"recipe"`
	Release string `json:"release"`
	Arch    string `json:"arch"`
	Source  string `json:"source"`
	// Result is pass, fail, unsupported or untested.
	Result string `json:"result"`
	Reason string `json:"reason,omitzero"`
	// Step, Cause and Detail are a failure's.
	Step    string  `json:"step,omitzero"`
	Cause   string  `json:"cause,omitzero"`
	Detail  string  `json:"detail,omitzero"`
	Seconds float64 `json:"seconds,omitzero"`
}

func (c cell) key() string {
	return c.Recipe + " " + c.Source + " " + c.Release + " " + c.Arch
}

// recipeCatalog is what the table reads of the recipes.
type recipeCatalog interface {
	List() []*recipe.Recipe
}

// cells builds the cells of a run from its records. Every recipe TestRecipe
// runs has a cell for each of its sources TestRecipe runs, on each column:
// unsupported where the recipe, or what runs its containers, does not
// install, and otherwise what its records say, or untested without one.
// Records outside the columns are kept, so a job added before the table
// knows its column still shows.
func cells(c recipeCatalog, records []record.Record) []cell {
	byKey := map[string]cell{}

	containers := provider(c, recipe.CapabilityContainerRuntime)

	for _, r := range c.List() {
		for _, src := range tableSources {
			if !slices.Contains(r.Source.Kinds(), src) {
				continue
			}

			for _, col := range columns() {
				cl := cell{Recipe: r.Name, Release: col.Release, Arch: col.Arch, Source: src, Result: untested}

				if reason, ok := unsupported(r, containers, src, col.Release); ok {
					cl.Result, cl.Reason = record.Unsupported, reason
				}

				byKey[cl.key()] = cl
			}
		}
	}

	for _, rec := range records {
		cl := fromRecord(rec)

		prev, ok := byKey[cl.key()]
		if ok && prev.Result != untested && rank(prev) >= rank(cl) {
			continue
		}

		// A record that says unsupported where the catalog does not, or
		// the other way, is kept as the record has it: the suite skipped
		// on what the machine said.
		byKey[cl.key()] = cl
	}

	out := slices.Collect(maps.Values(byKey))
	slices.SortFunc(out, compareCells)

	return out
}

// rank orders the records of one cell, so that the worst wins: a cell the
// Debian 13 VM failed in and a container passed is failed.
func rank(c cell) int {
	switch c.Result {
	case record.Fail:
		return 3
	case record.Pass:
		return 2
	case record.Unsupported:
		return 1
	default:
		return 0
	}
}

func fromRecord(rec record.Record) cell {
	cl := cell{
		Recipe: rec.Recipe, Release: rec.Release, Arch: rec.Arch, Source: rec.Source,
		Result: rec.Result, Reason: rec.Reason, Seconds: rec.Seconds,
	}

	if rec.Result == record.Fail {
		cl.Step, cl.Detail = rec.Step, rec.Detail
		cl.Cause = cause(rec.Step, rec.Detail)
	}

	return cl
}

// unsupported returns why a recipe from a source does not install on a
// release, as the life cycle's machine step skips it.
func unsupported(r, containers *recipe.Recipe, src, release string) (string, bool) {
	if reason, ok := r.Unsupported[release]; ok {
		return reason, true
	}

	if src != recipe.SourceImage || containers == nil {
		return "", false
	}

	reason, ok := containers.Unsupported[release]

	return reason, ok
}

func provider(c recipeCatalog, capability string) *recipe.Recipe {
	for _, r := range c.List() {
		if slices.Contains(r.Provides, capability) {
			return r
		}
	}

	return nil
}

// compareCells orders cells by recipe, then column, then source.
func compareCells(a, b cell) int {
	return cmp.Or(
		cmp.Compare(a.Recipe, b.Recipe),
		cmp.Compare(columnIndex(a.Release, a.Arch), columnIndex(b.Release, b.Arch)),
		cmp.Compare(a.Release, b.Release),
		cmp.Compare(a.Arch, b.Arch),
		cmp.Compare(slices.Index(tableSources, a.Source), slices.Index(tableSources, b.Source)),
	)
}

func columnIndex(release, arch string) int {
	i := slices.Index(columns(), column{Release: release, Arch: arch})
	if i < 0 {
		return len(columns())
	}

	return i
}

// rows lists every recipe of the catalog: those in the table, and those
// TestRecipe does not run, with why.
func rows(c recipeCatalog) []recipeRow {
	out := make([]recipeRow, 0, len(c.List()))

	for _, r := range c.List() {
		row := recipeRow{Name: r.Name, Default: r.Source.Default}

		if !slices.ContainsFunc(tableSources, func(src string) bool { return slices.Contains(r.Source.Kinds(), src) }) {
			row.Missing = "TestRecipe runs the prebuilt and image sources, and " + r.Name + " has neither"
		}

		out = append(out, row)
	}

	slices.SortFunc(out, func(a, b recipeRow) int { return cmp.Compare(a.Name, b.Name) })

	return out
}
