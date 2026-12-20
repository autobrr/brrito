//go:build e2e

package e2e

import (
	"cmp"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipetest"
	"github.com/autobrr/brrito/internal/tools/nightly/record"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pins returns the newest version of a recipe and the one before it, for the
// source, the machine the test runs on and the recipe's default variants. ok
// is false for a recipe whose lock has no version before the newest.
func pins(r *recipe.Recipe, src source) (newest, previous string, ok bool) {
	variants := make(map[string]string, len(r.Variants))
	for name, variant := range r.Variants {
		variants[name] = variant.Default
	}

	if len(variants) == 0 {
		variants = nil
	}

	var built []string

	for _, version := range r.Lock.Versions {
		if version.Has(string(src), runtime.GOARCH, variants) {
			built = append(built, version.Version)
		}
	}

	if len(built) < 2 {
		return "", "", false
	}

	return built[0], built[1], true
}

// TestRecipe takes every recipe that has a download or an image through the
// life brrito recipe test runs it through, on a machine of its own per
// recipe and source: installed with what it requires and from its previous
// pin, upgraded, routed behind nginx, restarted, repaired, applied again
// with nothing to change, and removed without a trace. An app's own test
// checks what is the app's, such as its seeded login.
//
// A run held to recipes runs the subtests of those, and of the recipes that
// require one of them. nginx and Podman are tools of the test here, which
// their own tests cover.
func TestRecipe(t *testing.T) {
	// Each recipe's subtest lists what it installs.
	t.Parallel()

	eachSource(t, testRecipes)
}

func testRecipes(t *testing.T, src source) {
	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	for _, r := range c.List() {
		if !slices.Contains(r.Source.Kinds(), string(src)) {
			continue
		}

		t.Run(r.Name, func(t *testing.T) {
			usesAbout(t, recipetest.About(r, c), recipetest.Installs(r, c, string(src))...)
			t.Parallel()

			rec := recordResult(t, r.Name, src)

			var instance *incus.Instance
			if src == image {
				instance = containerMachine(t)
			} else {
				instance = launch(t)
			}

			test := recipetest.New(r, c, instance, recipetest.Options{Source: string(src), Owner: owner})

			result, err := test.Run(t.Context(), stepLog{t: t})
			rec.ran(result, err)

			if result.Skipped != "" {
				t.Skip(result.Skipped)
			}

			require.NoError(t, err)
		})
	}
}

// resultRecord writes the result file of a subtest of TestRecipe, which
// the nightly's report reads into the status table, when BRRITO_E2E_RESULTS
// names a directory.
type resultRecord struct {
	rec record.Record
	// result and err are what the life cycle returned, once it ran.
	result *recipetest.Result
	err    error
}

// recordResult starts the record of a subtest. It writes it as the subtest
// ends, after the cleanups that launch registers, so a check those make,
// such as usesLeft, counts too. A subtest that ends before it launched a
// machine and did not fail, as one held to other recipes does, writes none.
func recordResult(t *testing.T, recipeName string, src source) *resultRecord {
	t.Helper()

	rr := &resultRecord{rec: record.Record{
		Schema:  record.Schema,
		Test:    t.Name(),
		Recipe:  recipeName,
		Source:  string(src),
		Release: releaseOf(cmp.Or(os.Getenv(envImage), defaultImage)),
		Arch:    runtime.GOARCH,
		VM:      os.Getenv(envVM) == "1",
	}}

	dir := os.Getenv(envResults)
	if dir == "" {
		return rr
	}

	t.Cleanup(func() {
		rec, write := rr.final(t.Failed())
		if !write {
			return
		}

		assert.NoError(t, record.Write(dir, rec))
	})

	return rr
}

func (rr *resultRecord) ran(result recipetest.Result, err error) {
	rr.result, rr.err = &result, err
}

// final returns the record as the subtest ended, and whether there is one
// to write.
func (rr *resultRecord) final(failed bool) (record.Record, bool) {
	switch {
	case rr.result == nil && !failed:
		return record.Record{}, false
	case rr.result == nil:
		rec := rr.rec
		rec.Result = record.Fail
		rec.Detail = "the subtest failed before the recipe's first step, such as in the launch of its machine: see the job's log"

		return rec, true
	}

	rec := record.FromResult(rr.rec, *rr.result, rr.err)
	if failed && rec.Result != record.Fail {
		rec.Result = record.Fail
		rec.Step = ""
		rec.Detail = "the subtest failed after its steps, in a check of what the machine was left with: see the job's log"
	}

	return rec, true
}

// releaseOf names the release of an image as a recipe does, debian-13 for
// images:debian/13.
func releaseOf(image string) string {
	_, name, _ := strings.Cut(image, ":")

	return strings.ReplaceAll(name, "/", "-")
}

// stepLog writes each step of a recipe's test to the test's log.
type stepLog struct {
	t *testing.T
}

func (l stepLog) StepStarted(string) {}

func (l stepLog) StepEnded(s recipetest.StepResult) {
	l.t.Logf("%s %s in %s: %s", s.Name, s.Outcome, s.Elapsed.Round(time.Second), s.Detail)
}
