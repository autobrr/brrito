//go:build e2e

package e2e

import (
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipetest"
	"github.com/autobrr/brrito/recipes"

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

			var instance *incus.Instance
			if src == image {
				instance = containerMachine(t)
			} else {
				instance = launch(t)
			}

			test := recipetest.New(r, c, instance, recipetest.Options{Source: string(src), Owner: owner})

			result, err := test.Run(t.Context(), stepLog{t: t})
			if result.Skipped != "" {
				t.Skip(result.Skipped)
			}

			require.NoError(t, err)
		})
	}
}

// stepLog writes each step of a recipe's test to the test's log.
type stepLog struct {
	t *testing.T
}

func (l stepLog) StepStarted(string) {}

func (l stepLog) StepEnded(s recipetest.StepResult) {
	l.t.Logf("%s %s in %s: %s", s.Name, s.Outcome, s.Elapsed.Round(time.Second), s.Detail)
}
