package engine

import (
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const unsupportedTable = `
[unsupported]
debian-12 = "it ships an nginx too old for the app"

[source]
`

// unsupportedOn gives a recipe a release it does not install on.
func unsupportedOn(t *testing.T, recipeTOML string) string {
	t.Helper()

	require.Contains(t, recipeTOML, "\n[source]\n")

	return strings.Replace(recipeTOML, "\n[source]\n", unsupportedTable, 1)
}

func onRelease(t *testing.T, f *host.Fake, release string) {
	t.Helper()

	require.NoError(t, f.MkdirAll("/etc", 0o755))
	require.NoError(t, f.WriteFile(osRelease, []byte(release), 0o644))
}

func TestInstall_Unsupported(t *testing.T) {
	const wantErr = "recipe web does not install on debian-12: it ships an nginx too old for the app"

	e, f, repo := newWebEngine(t, true)
	e.recipes = webCatalog(t, unsupportedOn(t, webRecipe))
	onRelease(t, f, debian12)

	// brrito's own directory is there, as on a machine it ran on before.
	require.NoError(t, f.MkdirAll(testStateDir, 0o755))

	before := picture(t, f, "/")

	_, err := e.Plan(t.Context(), webRequest)
	require.EqualError(t, err, wantErr)
	assert.True(t, errors.IsInvalid(err))

	_, err = e.Install(t.Context(), webRequest)
	require.EqualError(t, err, wantErr)
	assert.True(t, errors.IsInvalid(err))

	// The refusal comes before the engine changes anything: no package, no
	// state, and no file but the lock every run of the engine takes.
	assert.Equal(t, map[string]string{"nginx": "missing"}, marks(t, f, "nginx"))

	keys, err := repo.List()
	require.NoError(t, err)
	assert.Empty(t, keys)

	after := picture(t, f, "/")
	delete(after, testStateDir+"/lock")
	assert.Equal(t, before, after)

	// An app whose recipe names no release plans there.
	_, err = e.Plan(t.Context(), demoRequest)
	require.NoError(t, err)
}

func TestInstall_Unsupported_AnotherRelease(t *testing.T) {
	tests := []struct {
		name    string
		release string
	}{
		{name: "one_the_recipe_does_not_name", release: ubuntu24},
		// brrito does not know the release, and the recipe says nothing of it.
		{name: "one_brrito_does_not_support", release: "ID=debian\nVERSION_ID=\"11\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newWebEngine(t, true)
			e.recipes = webCatalog(t, unsupportedOn(t, webRecipe))
			onRelease(t, f, tt.release)

			_, err := e.Install(t.Context(), webRequest)
			require.NoError(t, err)
			assert.Equal(t, host.UnitActive, f.Unit(webUnit).Active)
		})
	}
}

// The table names releases. A machine whose release cannot be read is one
// the table does not name, as a release brrito does not know is.
func TestInstall_Unsupported_NoRelease(t *testing.T) {
	tests := []struct {
		name string
		// osRelease is what /etc/os-release holds, and none when empty.
		osRelease string
	}{
		{name: "no_file"},
		// Debian's testing and unstable name no VERSION_ID.
		{name: "no_version", osRelease: "PRETTY_NAME=\"Debian GNU/Linux forky/sid\"\nID=debian\n"},
		{name: "empty", osRelease: "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newWebEngine(t, true)
			e.recipes = webCatalog(t, unsupportedOn(t, webRecipe))

			if tt.osRelease != "" {
				onRelease(t, f, tt.osRelease)
			}

			_, err := e.Install(t.Context(), webRequest)
			require.NoError(t, err)
			assert.Equal(t, host.UnitActive, f.Unit(webUnit).Active)
		})
	}
}

// An instance from before its recipe named the release stays one brrito
// checks, repairs and removes.
func TestInstall_Unsupported_InstanceThatIsThere(t *testing.T) {
	e, f, repo := newWebEngine(t, true)
	onRelease(t, f, debian12)

	_, err := e.Install(t.Context(), webRequest)
	require.NoError(t, err)

	e, _, _ = withEngine(t, f)
	e.recipes = webCatalog(t, unsupportedOn(t, webRecipe))

	plan, err := e.Doctor(t.Context(), webKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))

	status, err := e.Status(t.Context(), webKey)
	require.NoError(t, err)
	assert.Equal(t, host.UnitActive, status.Active)

	_, err = e.Install(t.Context(), webRequest)
	require.NoError(t, err)

	// A repair puts back what went missing behind brrito's back.
	require.NoError(t, f.StopUnit(t.Context(), webUnit))

	_, err = e.Repair(t.Context(), webKey)
	require.NoError(t, err)
	assert.Equal(t, host.UnitActive, f.Unit(webUnit).Active)

	require.NoError(t, e.Remove(t.Context(), webKey, false))

	_, err = repo.FindByKey(webKey)
	require.Error(t, err)

	// Once removed, it is a new install, which the release does not take.
	_, err = e.Plan(t.Context(), webRequest)
	require.EqualError(t, err, "recipe web does not install on debian-12: it ships an nginx too old for the app")
}

// The refusal is the recipe's, whoever the app runs as. An owner's instance
// that is there is exempt in all it does, an upgrade included: the table is
// about the recipe on a release, and has no say on one version of the app.
func TestInstall_Unsupported_OwnedApp(t *testing.T) {
	const wantErr = "recipe demo does not install on debian-12: it ships an nginx too old for the app"

	e, f, repo := newEngine(t)
	healthy(f)
	onRelease(t, f, debian12)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
	require.NoError(t, err)

	e, _, _ = withEngine(t, f)
	e.recipes = demoCatalog(t, unsupportedOn(t, demoRecipe))

	plan, err := e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "latest", Upgrade: true})
	require.NoError(t, err)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version)

	// A second instance is a new one.
	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "second"})
	require.EqualError(t, err, wantErr)
	assert.True(t, errors.IsInvalid(err))

	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	_, err = e.Plan(t.Context(), demoRequest)
	require.EqualError(t, err, wantErr)
}
