package main

import (
	"slices"

	"github.com/autobrr/brrito/internal/tools/nightly/record"
)

// Quality levels of a recipe, worked out from the last seven runs and never
// declared by the recipe.
const (
	// levelTested is a recipe whose every supported cell passed in each of
	// the last seven runs.
	levelTested = "Tested"
	// levelUnstable is a recipe some cell of which did not pass in the last
	// seven runs, with its default source green in the two newest.
	levelUnstable = "Unstable"
	// levelFailing is a recipe whose default source failed on some release
	// in one of the two newest runs.
	levelFailing = "Failing"
	// levelNew is a recipe fewer than seven runs have seen.
	levelNew = "New"
)

// levelRuns is how many runs a level is worked out from.
const levelRuns = 7

// level works out a recipe's level from runs, the newest first. def is the
// recipe's default source. When the table has no cell of it, as for a
// recipe whose default is a build, every source counts as the default.
//
// A cell left untested, by a job that died, did not pass, so it keeps a
// recipe from Tested without making it Failing. A failure upstream caused
// counts: a recipe whose download is gone fails for its users, whoever
// broke it.
func level(name, def string, runs []status) string {
	seen := seenBy(name, runs)
	if len(seen) < levelRuns {
		return levelNew
	}

	seen = seen[:levelRuns]

	hasDefault := slices.ContainsFunc(seen[0].Cells, func(c cell) bool { return c.Recipe == name && c.Source == def })

	defaultFailed := func(run status) bool {
		return slices.ContainsFunc(run.Cells, func(c cell) bool {
			return c.Recipe == name && c.Result == record.Fail && (!hasDefault || c.Source == def)
		})
	}

	if defaultFailed(seen[0]) || defaultFailed(seen[1]) {
		return levelFailing
	}

	for _, run := range seen {
		if slices.ContainsFunc(run.Cells, func(c cell) bool {
			return c.Recipe == name && c.Result != record.Pass && c.Result != record.Unsupported
		}) {
			return levelUnstable
		}
	}

	return levelTested
}

// seenBy returns the runs that saw a recipe: one of its cells ran. A run
// whose cells of it were all left untested says nothing of it.
func seenBy(name string, runs []status) []status {
	var seen []status

	for _, run := range runs {
		if slices.ContainsFunc(run.Cells, func(c cell) bool {
			return c.Recipe == name && (c.Result == record.Pass || c.Result == record.Fail)
		}) {
			seen = append(seen, run)
		}
	}

	return seen
}
