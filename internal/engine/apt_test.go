package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	toolUnit = "brrito-tool.service"
	toolLink = testStateDir + "/instances/ze0s/tool/current"

	debian12 = "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\nVERSION=\"12 (bookworm)\"\nID=debian\n"
	ubuntu24 = "PRETTY_NAME=\"Ubuntu 24.04.3 LTS\"\nNAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nID=ubuntu\nID_LIKE=debian\n"
)

var (
	toolKey      = state.Key{Owner: "ze0s", Name: "tool"}
	toolRequest  = Request{Recipe: "tool", Owner: "ze0s"}
	tool2Key     = state.Key{Owner: "ze0s", Name: "tool2"}
	tool2Request = Request{Recipe: "tool", Owner: "ze0s", Name: "tool2"}
)

// toolRecipe needs two apt packages beside its app.
const toolRecipe = `
schema      = 1
name        = "tool"
description = "An app that needs apt packages"

[apt]
packages = ["jq", "tree"]

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["tool"]

[service]
exec = "{{bin}}/tool"
`

// releaseRecipe needs a package that has another name on each release.
const releaseRecipe = `
schema      = 1
name        = "tool"
description = "An app that needs a library named after its version"

[apt]
packages = ["jq"]

[apt.release]
debian-12      = ["libicu72"]
debian-13      = ["libicu76"]
"ubuntu-22.04" = ["libicu70"]
"ubuntu-24.04" = ["libicu74"]
"ubuntu-26.04" = ["libicu76"]

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["tool"]

[service]
exec = "{{bin}}/tool"
`

func toolCatalog(t *testing.T, recipeTOML string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"tool/recipe.toml":   {Data: []byte(recipeTOML)},
		"tool/versions.lock": {Data: []byte(demoLock)},
	})
	require.NoError(t, err)

	return c
}

// newToolEngine returns an engine on a machine whose mirrors offer the tool's
// packages, and on which tree was installed by hand before brrito.
func newToolEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	e.recipes = toolCatalog(t, toolRecipe)

	f.AddMirrorPackage("jq", "libjq1")
	f.AddMirrorPackage("libjq1")
	f.AddMirrorPackage("tree")
	f.PutPackage("tree", false)

	return e, f, repo
}

// marks says how each package is installed: by hand, for another's sake, or
// not at all.
func marks(t *testing.T, f *host.Fake, names ...string) map[string]string {
	t.Helper()

	found, err := f.Packages(t.Context(), names)
	require.NoError(t, err)

	out := make(map[string]string, len(found))

	for _, p := range found {
		switch {
		case !p.Installed:
			out[p.Name] = "missing"
		case p.Auto:
			out[p.Name] = "auto"
		default:
			out[p.Name] = "manual"
		}
	}

	return out
}

// packageAttrs returns what state holds of each package of an instance.
func packageAttrs(t *testing.T, repo *state.Repo, key state.Key) map[string]string {
	t.Helper()

	instance, err := repo.FindByKey(key)
	require.NoError(t, err)

	out := make(map[string]string)

	for _, r := range instance.Resources {
		if r.Kind == resource.KindPackage {
			out[r.ID] = string(r.Attrs)
		}
	}

	return out
}

func TestInstall_Packages(t *testing.T) {
	// No recipe here names a release, so the machine has no os-release.
	e, f, repo := newToolEngine(t)

	plan, err := e.Install(t.Context(), toolRequest)
	require.NoError(t, err)

	// The packages come before the app, so a remove takes them last. The
	// first is brrito's own, for the download.
	assert.Equal(t, []string{
		"none package ca-certificates",
		"create package jq",
		"none package tree",
		"create artifact " + toolLink,
		"create unit " + toolUnit,
	}, summary(plan))

	// apt pulled in what jq depends on, and autoremove takes that with it.
	assert.Equal(t, map[string]string{"jq": "manual", "libjq1": "auto", "tree": "manual"}, marks(t, f, "jq", "libjq1", "tree"))

	// tree was there before brrito, so it is not brrito's to hand back.
	assert.Equal(t, map[string]string{"ca-certificates": `{}`, "jq": `{"installed_by_brrito":true}`, "tree": `{}`}, packageAttrs(t, repo, toolKey))

	// An apply with nothing to install runs no apt at all, so another apt
	// run holding its locks is in nobody's way.
	f.LockApt(true)
	f.LockAptLists(true)

	plan, err = e.Install(t.Context(), toolRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "%v", summary(plan))
	assert.Equal(t, 1, f.Unit(toolUnit).Starts)
}

// A package apt holds for another's sake goes when that one does. brrito
// installs it by name, which marks it as installed by hand, and counts it as
// one it installed.
func TestInstall_Packages_TakenOver(t *testing.T) {
	e, f, repo := newToolEngine(t)
	f.PutPackage("tree", true)

	plan, err := e.Install(t.Context(), toolRequest)
	require.NoError(t, err)

	assert.Equal(t, "update package tree", summary(plan)[2])
	assert.Equal(t, []resource.Difference{{Field: "mark", Have: "auto", Want: "manual"}}, plan.Steps[2].Differences)

	assert.Equal(t, map[string]string{"tree": "manual"}, marks(t, f, "tree"))
	assert.JSONEq(t, `{"installed_by_brrito":true}`, packageAttrs(t, repo, toolKey)["tree"])

	require.NoError(t, e.Remove(t.Context(), toolKey, false))

	assert.Equal(t, map[string]string{"jq": "auto", "tree": "auto"}, marks(t, f, "jq", "tree"))
}

func TestRemove_Packages(t *testing.T) {
	for _, purge := range []bool{false, true} {
		t.Run("purge_"+map[bool]string{false: "no", true: "yes"}[purge], func(t *testing.T) {
			e, f, repo := newToolEngine(t)

			_, err := e.Install(t.Context(), toolRequest)
			require.NoError(t, err)

			events := listen(e)

			require.NoError(t, e.Remove(t.Context(), toolKey, purge))

			// brrito never removes a package, purge or not. The one it
			// installed goes back to apt, and the one that was there
			// before stays as it was.
			assert.Equal(t, map[string]string{"jq": "auto", "libjq1": "auto", "tree": "manual"}, marks(t, f, "jq", "libjq1", "tree"))

			assert.Equal(t, []string{
				"step delete unit " + toolUnit,
				"step_done delete unit " + toolUnit,
				"step delete artifact " + toolLink,
				"step_done delete artifact " + toolLink,
				"step keep package tree",
				"step_done keep package tree",
				"step keep package jq",
				"step_done keep package jq",
				"step keep package ca-certificates",
				"step_done keep package ca-certificates",
			}, *events)

			_, err = repo.FindByKey(toolKey)
			require.ErrorIs(t, err, state.ErrNotFound)
		})
	}
}

// A package stays installed by hand while any instance needs it, whichever
// of them installed it.
func TestRemove_Packages_Shared(t *testing.T) {
	tests := []struct {
		name   string
		first  state.Key
		second state.Key
	}{
		{name: "installer_first", first: toolKey, second: tool2Key},
		{name: "installer_last", first: tool2Key, second: toolKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newToolEngine(t)

			_, err := e.Install(t.Context(), toolRequest)
			require.NoError(t, err)

			plan, err := e.Install(t.Context(), tool2Request)
			require.NoError(t, err)

			assert.Equal(t, []string{"none package jq", "none package tree"}, summary(plan)[1:3])

			// The second instance finds jq installed by hand, and knows
			// from the first that brrito did that.
			assert.Equal(t, packageAttrs(t, repo, toolKey), packageAttrs(t, repo, tool2Key))

			require.NoError(t, e.Remove(t.Context(), tt.first, false))
			assert.Equal(t, map[string]string{"jq": "manual", "tree": "manual"}, marks(t, f, "jq", "tree"))

			require.NoError(t, e.Remove(t.Context(), tt.second, false))
			assert.Equal(t, map[string]string{"jq": "auto", "tree": "manual"}, marks(t, f, "jq", "tree"))
		})
	}
}

// One instance that records brrito as the installer is enough, whatever the
// others record and in whichever order state lists them.
func TestInstall_Packages_OthersDisagree(t *testing.T) {
	e, f, repo := newToolEngine(t)
	f.PutPackage("jq", false)

	for name, attrs := range map[string]string{"a": `{"installed_by_brrito":true}`, "b": `{}`} {
		require.NoError(t, repo.Store(&state.Instance{
			Owner:     "ze0s",
			Name:      name,
			Recipe:    "tool",
			Resources: []state.Resource{{Kind: resource.KindPackage, ID: "jq", Attrs: []byte(attrs)}},
		}))
	}

	plan, err := e.Install(t.Context(), toolRequest)
	require.NoError(t, err)

	assert.Equal(t, "none package jq", summary(plan)[1])
	assert.JSONEq(t, `{"installed_by_brrito":true}`, packageAttrs(t, repo, toolKey)["jq"])

	// The other two still need it.
	require.NoError(t, e.Remove(t.Context(), toolKey, false))
	assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))
}

// An instance that records a package as there before brrito keeps it when the
// instance that records it as brrito's goes.
func TestRemove_Packages_SharedWithByHand(t *testing.T) {
	e, f, repo := newToolEngine(t)
	f.PutPackage("jq", false)

	_, err := e.Install(t.Context(), toolRequest)
	require.NoError(t, err)

	f.PutPackage("jq", true)

	_, err = e.Install(t.Context(), tool2Request)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, packageAttrs(t, repo, toolKey)["jq"])
	require.JSONEq(t, `{"installed_by_brrito":true}`, packageAttrs(t, repo, tool2Key)["jq"])

	require.NoError(t, e.Remove(t.Context(), tool2Key, false))
	assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))
}

// A package that both instances found installed by hand stays so after both
// go.
func TestRemove_Packages_ByHandShared(t *testing.T) {
	e, f, repo := newToolEngine(t)
	f.PutPackage("jq", false)

	_, err := e.Install(t.Context(), toolRequest)
	require.NoError(t, err)

	_, err = e.Install(t.Context(), tool2Request)
	require.NoError(t, err)

	require.NoError(t, e.Remove(t.Context(), toolKey, false))
	assert.JSONEq(t, `{}`, packageAttrs(t, repo, tool2Key)["jq"])

	require.NoError(t, e.Remove(t.Context(), tool2Key, false))
	assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))
}

// An instance that records a package as there before brrito learns that brrito
// installed it since, when the instance that did goes first. The last one to
// go then hands it back.
func TestRemove_Packages_HandedOver(t *testing.T) {
	dropped := strings.Replace(toolRecipe, `packages = ["jq", "tree"]`, `packages = ["tree"]`, 1)

	tests := []struct {
		name string
		// since is what becomes of jq after the first instance planned.
		since func(f *host.Fake)
		// goes takes the second instance away from jq.
		goes func(t *testing.T, e *Engine)
	}{
		{
			name:  "removed_and_installed",
			since: func(f *host.Fake) { f.RemovePackage("jq") },
			goes:  func(t *testing.T, e *Engine) { t.Helper(); require.NoError(t, e.Remove(t.Context(), tool2Key, false)) },
		},
		{
			name:  "taken_over",
			since: func(f *host.Fake) { f.PutPackage("jq", true) },
			goes:  func(t *testing.T, e *Engine) { t.Helper(); require.NoError(t, e.Remove(t.Context(), tool2Key, false)) },
		},
		{
			name:  "dropped",
			since: func(f *host.Fake) { f.RemovePackage("jq") },
			goes: func(t *testing.T, e *Engine) {
				t.Helper()

				e.recipes = toolCatalog(t, dropped)

				_, err := e.Install(t.Context(), tool2Request)
				require.NoError(t, err)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newToolEngine(t)
			f.PutPackage("jq", false)

			_, err := e.Install(t.Context(), toolRequest)
			require.NoError(t, err)
			require.JSONEq(t, `{}`, packageAttrs(t, repo, toolKey)["jq"])

			tt.since(f)

			_, err = e.Install(t.Context(), tool2Request)
			require.NoError(t, err)
			require.JSONEq(t, `{"installed_by_brrito":true}`, packageAttrs(t, repo, tool2Key)["jq"])

			tt.goes(t, e)
			assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"), "the first instance needs it")
			assert.JSONEq(t, `{"installed_by_brrito":true}`, packageAttrs(t, repo, toolKey)["jq"])

			require.NoError(t, e.Remove(t.Context(), toolKey, false))
			assert.Equal(t, map[string]string{"jq": "auto"}, marks(t, f, "jq"))
		})
	}
}

// handBetween is a machine on which someone installs jq by hand once brrito
// planned, before it applies.
type handBetween struct {
	*host.Fake

	asked int
}

func (h *handBetween) Packages(ctx context.Context, names []string) ([]host.Package, error) {
	if slices.Contains(names, "jq") {
		h.asked++

		// The plan asked first.
		if h.asked == 2 {
			h.PutPackage("jq", false)
		}
	}

	return h.Fake.Packages(ctx, names)
}

// A package someone installs by hand between the plan and the apply is
// theirs, and stays when the instance goes.
func TestInstall_Packages_InstalledByHandSincePlan(t *testing.T) {
	e, f, repo := newToolEngine(t)
	e.host = &handBetween{Fake: f}

	plan, err := e.Install(t.Context(), toolRequest)
	require.NoError(t, err)
	assert.Equal(t, "create package jq", summary(plan)[1])

	assert.JSONEq(t, `{}`, packageAttrs(t, repo, toolKey)["jq"])

	e.host = f

	require.NoError(t, e.Remove(t.Context(), toolKey, false))
	assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))
}

// A package the recipe dropped goes back to apt, as on a remove.
func TestInstall_Packages_Dropped(t *testing.T) {
	dropped := strings.Replace(toolRecipe, `packages = ["jq", "tree"]`, `packages = ["tree"]`, 1)

	t.Run("handed_back", func(t *testing.T) {
		e, f, repo := newToolEngine(t)

		_, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		e.recipes = toolCatalog(t, dropped)

		plan, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		steps := summary(plan)
		assert.Equal(t, "keep package jq", steps[len(steps)-1])

		assert.Equal(t, map[string]string{"jq": "auto", "tree": "manual"}, marks(t, f, "jq", "tree"))
		assert.NotContains(t, recordedOf(t, repo, toolKey), "package jq")

		// Nothing the app runs on changed.
		assert.Equal(t, 1, f.Unit(toolUnit).Starts)
	})

	t.Run("needed_by_another", func(t *testing.T) {
		e, f, repo := newToolEngine(t)

		_, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		_, err = e.Install(t.Context(), tool2Request)
		require.NoError(t, err)

		e.recipes = toolCatalog(t, dropped)

		plan, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		steps := summary(plan)
		assert.Equal(t, "keep package jq", steps[len(steps)-1])

		// tool2 still records jq, so it stays installed by hand.
		assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))
		assert.NotContains(t, recordedOf(t, repo, toolKey), "package jq")
		assert.Contains(t, recordedOf(t, repo, tool2Key), "package jq")
	})

	t.Run("put_back", func(t *testing.T) {
		e, f, repo := newToolEngine(t)

		_, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		e.recipes = toolCatalog(t, dropped)
		e.host = &restartFails{Fake: f}

		// A new version makes the app restart, and the restart fails.
		_, err = e.Install(t.Context(), Request{Recipe: "tool", Owner: "ze0s", Version: "1.0.0"})
		require.ErrorContains(t, err, "unit failed to start")

		// The undo installed jq by name again, and state has it again.
		assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))
		assert.Contains(t, recordedOf(t, repo, toolKey), "package jq")
	})
}

// restartFails is a machine on which the first restart of a unit fails.
type restartFails struct {
	*host.Fake

	failed bool
}

func (h *restartFails) RestartUnit(ctx context.Context, name string) error {
	if !h.failed {
		h.failed = true

		return errors.New("could not restart unit: %s: unit failed to start", name)
	}

	return h.Fake.RestartUnit(ctx, name)
}

func TestInstall_Packages_Release(t *testing.T) {
	tests := []struct {
		name      string
		osRelease string
		want      string
	}{
		{name: "debian", osRelease: debian12, want: "libicu72"},
		{name: "ubuntu", osRelease: ubuntu24, want: "libicu74"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newToolEngine(t)
			e.recipes = toolCatalog(t, releaseRecipe)

			f.AddMirrorPackage(tt.want)
			require.NoError(t, f.WriteFile(osRelease, []byte(tt.osRelease), 0o644))

			plan, err := e.Install(t.Context(), toolRequest)
			require.NoError(t, err)

			assert.Equal(t, []string{"create package jq", "create package " + tt.want}, summary(plan)[1:3])
			assert.Equal(t, map[string]string{tt.want: "manual"}, marks(t, f, tt.want))
		})
	}
}

func TestPlan_Packages_ReleaseErrors(t *testing.T) {
	tests := []struct {
		name string
		// osRelease is what /etc/os-release holds, and none when empty.
		osRelease string
		wantErr   string
	}{
		{
			name:    "no_os_release",
			wantErr: "could not read the machine's release",
		},
		{
			// Debian's testing names no VERSION_ID.
			name:      "testing",
			osRelease: "PRETTY_NAME=\"Debian GNU/Linux forky/sid\"\nID=debian\n",
			wantErr:   "could not read the machine's release: /etc/os-release names no ID and VERSION_ID that brrito can use",
		},
		{
			name:      "no_id",
			osRelease: "VERSION_ID=\"12\"\n",
			wantErr:   "names no ID and VERSION_ID that brrito can use",
		},
		{
			name:      "id_brrito_cannot_use",
			osRelease: "ID=\"Debian GNU\"\nVERSION_ID=\"12\"\n",
			wantErr:   "names no ID and VERSION_ID that brrito can use",
		},
		{
			name:      "release_brrito_does_not_support",
			osRelease: "ID=debian\nVERSION_ID=\"11\"\n",
			wantErr:   "could not use recipe tool: apt packages are listed for debian-12, debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, and not for this machine's release debian-11",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newToolEngine(t)
			e.recipes = toolCatalog(t, releaseRecipe)

			if tt.osRelease != "" {
				require.NoError(t, f.WriteFile(osRelease, []byte(tt.osRelease), 0o644))
			}

			_, err := e.Plan(t.Context(), toolRequest)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestRelease(t *testing.T) {
	tests := []struct {
		name      string
		osRelease string
		want      string
	}{
		{name: "debian", osRelease: debian12, want: "debian-12"},
		{name: "ubuntu", osRelease: ubuntu24, want: "ubuntu-24.04"},
		{name: "single_quotes", osRelease: "ID='debian'\nVERSION_ID='13'\n", want: "debian-13"},
		{name: "spaces_and_comments", osRelease: "# made by hand\n  ID=ubuntu  \n\nVERSION_ID=26.04\n", want: "ubuntu-26.04"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newEngine(t)
			require.NoError(t, f.WriteFile(osRelease, []byte(tt.osRelease), 0o644))

			got, err := e.release()
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestInstall_Packages_Fails(t *testing.T) {
	tests := []struct {
		name    string
		fail    func(f *host.Fake)
		wantErr string
		// want is how jq is left after the undo.
		want string
	}{
		{
			name:    "lists_locked",
			fail:    func(f *host.Fake) { f.LockAptLists(true) },
			wantErr: "could not apply instance: ze0s/tool: could not install package: jq: could not update package lists",
			want:    "missing",
		},
		{
			name:    "dpkg_locked",
			fail:    func(f *host.Fake) { f.LockApt(true) },
			wantErr: "Unable to acquire the dpkg frontend lock",
			want:    "missing",
		},
		{
			name: "unit_fails",
			fail: func(f *host.Fake) {
				f.FailUnit(toolUnit)
			},
			wantErr: "could not apply unit: " + toolUnit,
			// brrito never removes a package, so the one it installed goes
			// back to apt.
			want: "auto",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newToolEngine(t)
			tt.fail(f)

			_, err := e.Install(t.Context(), toolRequest)
			require.ErrorContains(t, err, tt.wantErr)

			assert.Equal(t, tt.want, marks(t, f, "jq")["jq"])

			_, err = repo.FindByKey(toolKey)
			require.ErrorIs(t, err, state.ErrNotFound)
		})
	}
}

// A package the mirrors do not offer fails the apply, and the one installed
// before it goes back to apt.
func TestInstall_Packages_NotOnTheMirrors(t *testing.T) {
	e, f, repo := newToolEngine(t)
	e.recipes = toolCatalog(t, strings.Replace(toolRecipe, `"tree"]`, `"nope"]`, 1))

	_, err := e.Install(t.Context(), toolRequest)
	require.ErrorContains(t, err, "could not apply instance: ze0s/tool: could not install package: nope: could not install packages: nope")
	require.ErrorContains(t, err, "apt has no package named nope")

	assert.Equal(t, map[string]string{"jq": "auto", "nope": "missing"}, marks(t, f, "jq", "nope"))

	_, err = repo.FindByKey(toolKey)
	require.ErrorIs(t, err, state.ErrNotFound)
}

// A package that was held for another's sake goes back to that mark when the
// apply that took it over fails.
func TestInstall_Packages_RolledBack_TakenOver(t *testing.T) {
	e, f, _ := newToolEngine(t)
	f.PutPackage("tree", true)
	f.FailUnit(toolUnit)

	_, err := e.Install(t.Context(), toolRequest)
	require.ErrorContains(t, err, "could not apply unit: "+toolUnit)

	assert.Equal(t, map[string]string{"jq": "auto", "libjq1": "auto", "tree": "auto"}, marks(t, f, "jq", "libjq1", "tree"))
}

// lockOnStart is a machine on which another apt run takes dpkg's lock just
// as the unit fails to start, so the undo cannot mark jq as installed for
// another's sake.
type lockOnStart struct {
	*host.Fake
}

func (h *lockOnStart) StartUnit(_ context.Context, name string) error {
	h.LockApt(true)

	return errors.New("could not start unit: %s: unit failed to start", name)
}

// A journal that outlives its apply, after a kill or an undo that failed,
// undoes what it did to a package. Another instance that installed since
// and needs the package keeps it.
func TestInstall_Packages_RolledBack_Shared(t *testing.T) {
	tests := []struct {
		name string
		// before puts tree on the machine before the first apply.
		before func(f *host.Fake)
		// fails cuts the first apply off and leaves its journal.
		fails func(t *testing.T, e *Engine, f *host.Fake)
		want  map[string]string
	}{
		{
			name:   "killed",
			before: func(*host.Fake) {},
			fails: func(t *testing.T, e *Engine, f *host.Fake) {
				t.Helper()

				e.host = &installDies{Fake: f}

				assert.PanicsWithValue(t, "killed", func() { _, _ = e.Install(t.Context(), toolRequest) })
			},
			want: map[string]string{"jq": "manual", "tree": "manual"},
		},
		{
			name:   "undo_locked",
			before: func(*host.Fake) {},
			fails: func(t *testing.T, e *Engine, f *host.Fake) {
				t.Helper()

				e.host = &lockOnStart{Fake: f}

				_, err := e.Install(t.Context(), toolRequest)
				require.ErrorContains(t, err, "could not undo the failed apply")

				f.LockApt(false)
			},
			want: map[string]string{"jq": "manual", "tree": "manual"},
		},
		{
			name:   "taken_over",
			before: func(f *host.Fake) { f.PutPackage("tree", true) },
			fails: func(t *testing.T, e *Engine, f *host.Fake) {
				t.Helper()

				e.host = &installDies{Fake: f}

				assert.PanicsWithValue(t, "killed", func() { _, _ = e.Install(t.Context(), toolRequest) })
			},
			want: map[string]string{"jq": "manual", "tree": "manual"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newToolEngine(t)
			tt.before(f)
			tt.fails(t, e, f)

			e, _, _ = withEngine(t, f)
			e.recipes = toolCatalog(t, toolRecipe)

			_, err := e.Install(t.Context(), tool2Request)
			require.NoError(t, err)
			assert.Contains(t, recordedOf(t, repo, tool2Key), "package jq")

			f.FailUnit(toolUnit)

			_, err = e.Install(t.Context(), toolRequest)
			require.ErrorContains(t, err, "could not apply unit: "+toolUnit)

			assert.Equal(t, tt.want, marks(t, f, "jq", "tree"))

			// The second instance is as it was installed.
			plan, err := e.Doctor(t.Context(), tool2Key)
			require.NoError(t, err)
			assert.False(t, plan.Changes(), "doctor: %v", summary(plan))
		})
	}
}

// breakOnStart is a machine on which another instance's state goes bad just
// as the unit fails to start.
type breakOnStart struct {
	*host.Fake
}

func (h *breakOnStart) StartUnit(_ context.Context, name string) error {
	if err := h.MkdirAll(testStateDir+"/instances/ze0s/broken", 0o755); err != nil {
		return err
	}

	if err := h.WriteFile(testStateDir+"/instances/ze0s/broken/state.json", []byte("{"), 0o600); err != nil {
		return err
	}

	return errors.New("could not start unit: %s: unit failed to start", name)
}

// installDies is a machine on which brrito dies once apt installed what it was
// asked to.
type installDies struct {
	*host.Fake
}

func (h *installDies) InstallPackages(ctx context.Context, names []string) error {
	if err := h.Fake.InstallPackages(ctx, names); err != nil {
		return err
	}

	panic("killed")
}

func TestInstall_Packages_Killed(t *testing.T) {
	// killed leaves a machine on which an install died right after apt
	// installed jq.
	killed := func(t *testing.T) (*host.Fake, *state.Repo) {
		t.Helper()

		e, f, repo := newToolEngine(t)
		e.host = &installDies{Fake: f}

		assert.PanicsWithValue(t, "killed", func() {
			_, _ = e.Install(t.Context(), toolRequest)
		})

		// State knew of jq before apt ran, and that brrito installed it.
		assert.Equal(t, map[string]string{"ca-certificates": `{}`, "jq": `{"installed_by_brrito":true}`}, packageAttrs(t, repo, toolKey))
		assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))

		return f, repo
	}

	t.Run("next_install_finishes", func(t *testing.T) {
		f, repo := killed(t)

		e, _, _ := withEngine(t, f)
		e.recipes = toolCatalog(t, toolRecipe)

		plan, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		assert.Equal(t, []string{"none package jq", "none package tree"}, summary(plan)[1:3])

		// jq looks as if it were there before brrito, and state still knows
		// better.
		assert.JSONEq(t, `{"installed_by_brrito":true}`, packageAttrs(t, repo, toolKey)["jq"])

		require.NoError(t, e.Remove(t.Context(), toolKey, false))
		assert.Equal(t, map[string]string{"jq": "auto"}, marks(t, f, "jq"))
	})

	t.Run("next_install_fails", func(t *testing.T) {
		f, repo := killed(t)

		e, _, _ := withEngine(t, f)
		e.recipes = toolCatalog(t, toolRecipe)
		f.FailUnit(toolUnit)

		_, err := e.Install(t.Context(), toolRequest)
		require.ErrorContains(t, err, "could not apply unit: "+toolUnit)

		// The journal of the first try is what the undo goes by.
		assert.Equal(t, map[string]string{"jq": "auto"}, marks(t, f, "jq"))

		_, err = repo.FindByKey(toolKey)
		require.ErrorIs(t, err, state.ErrNotFound)
	})

	t.Run("remove", func(t *testing.T) {
		f, repo := killed(t)

		e, _, _ := withEngine(t, f)

		require.NoError(t, e.Remove(t.Context(), toolKey, false))
		assert.Equal(t, map[string]string{"jq": "auto"}, marks(t, f, "jq"))

		_, err := repo.FindByKey(toolKey)
		require.ErrorIs(t, err, state.ErrNotFound)
	})
}

func TestRepair_Packages(t *testing.T) {
	tests := []struct {
		name     string
		drift    func(f *host.Fake)
		wantStep string
	}{
		{
			name:     "removed",
			drift:    func(f *host.Fake) { f.RemovePackage("jq") },
			wantStep: "create package jq",
		},
		{
			name:     "marked_auto",
			drift:    func(f *host.Fake) { f.PutPackage("jq", true) },
			wantStep: "update package jq",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newToolEngine(t)

			_, err := e.Install(t.Context(), toolRequest)
			require.NoError(t, err)

			tt.drift(f)

			plan, err := e.Doctor(t.Context(), toolKey)
			require.NoError(t, err)
			assert.Equal(t, tt.wantStep, summary(plan)[1])

			_, err = e.Repair(t.Context(), toolKey)
			require.NoError(t, err)
			assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))

			plan, err = e.Doctor(t.Context(), toolKey)
			require.NoError(t, err)
			assert.False(t, plan.Changes(), "%v", summary(plan))
		})
	}
}

// listRepo is state that fails to list its instances.
type listRepo struct {
	*state.Repo
}

func (r *listRepo) List() ([]state.Key, error) {
	return nil, errors.New("disk on fire")
}

// Every plan reads the other instances for their ports first, so a remove is
// where reading them for packages is the first to fail.
func TestPackages_StateErrors(t *testing.T) {
	t.Run("list_fails", func(t *testing.T) {
		e, f, repo := newToolEngine(t)

		_, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		e.state = &listRepo{Repo: repo}

		err = e.Remove(t.Context(), toolKey, false)
		require.ErrorContains(t, err, "could not remove instance: ze0s/tool: could not list instances: disk on fire")

		// The remove stopped before it took anything away.
		assert.Equal(t, []string{"package ca-certificates", "package jq", "package tree", "artifact " + toolLink, "unit " + toolUnit}, recordedOf(t, repo, toolKey))
		assert.Equal(t, host.UnitActive, f.Unit(toolUnit).Active)
		assert.Equal(t, map[string]string{"jq": "manual"}, marks(t, f, "jq"))
	})

	t.Run("unreadable", func(t *testing.T) {
		e, f, repo := newToolEngine(t)

		_, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		require.NoError(t, f.MkdirAll(testStateDir+"/instances/ze0s/broken", 0o755))
		require.NoError(t, f.WriteFile(testStateDir+"/instances/ze0s/broken/state.json", []byte("{"), 0o600))

		err = e.Remove(t.Context(), toolKey, false)
		require.ErrorContains(t, err, "could not remove instance: ze0s/tool: could not read instance: ze0s/broken")
		assert.Equal(t, []string{"package ca-certificates", "package jq", "package tree", "artifact " + toolLink, "unit " + toolUnit}, recordedOf(t, repo, toolKey))
		assert.Equal(t, host.UnitActive, f.Unit(toolUnit).Active)
	})

	// An instance with no package needs no other instance to go. Its
	// recipe lists none, and its build is a file on the machine, so brrito
	// fetches nothing for it either.
	local := Request{Recipe: "tool", Owner: "ze0s", URL: "/srv/tool.tar.gz", SHA256: testSHA256}

	t.Run("remove_without_packages", func(t *testing.T) {
		e, f, repo := newToolEngine(t)
		e.recipes = toolCatalog(t, strings.Replace(toolRecipe, "[apt]\npackages = [\"jq\", \"tree\"]\n", "", 1))

		_, err := e.Install(t.Context(), local)
		require.NoError(t, err)
		assert.Empty(t, packageAttrs(t, repo, toolKey))

		e.state = &listRepo{Repo: repo}

		require.NoError(t, e.Remove(t.Context(), toolKey, false))
		assert.False(t, f.Unit(toolUnit).Enabled)

		_, err = repo.FindByKey(toolKey)
		require.ErrorIs(t, err, state.ErrNotFound)
	})

	// A downloaded build records the CA certificates, which the machine had
	// before brrito. brrito hands back none of its packages, so the remove needs
	// no other instance either.
	t.Run("remove_with_packages_from_before", func(t *testing.T) {
		e, f, repo := newToolEngine(t)
		e.recipes = toolCatalog(t, strings.Replace(toolRecipe, "[apt]\npackages = [\"jq\", \"tree\"]\n", "", 1))
		f.PutPackage("ca-certificates", false)

		_, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"ca-certificates": "{}"}, packageAttrs(t, repo, toolKey))

		e.state = &listRepo{Repo: repo}

		require.NoError(t, e.Remove(t.Context(), toolKey, false))
		assert.Equal(t, map[string]string{"ca-certificates": "manual"}, marks(t, f, "ca-certificates"))

		_, err = repo.FindByKey(toolKey)
		require.ErrorIs(t, err, state.ErrNotFound)
	})

	// An undo with no package needs no other instance either.
	t.Run("undo_without_packages", func(t *testing.T) {
		e, f, repo := newToolEngine(t)
		e.recipes = toolCatalog(t, strings.Replace(toolRecipe, "[apt]\npackages = [\"jq\", \"tree\"]\n", "", 1))
		e.host = &breakOnStart{Fake: f}

		_, err := e.Install(t.Context(), local)
		require.ErrorContains(t, err, "unit failed to start")
		assert.NotContains(t, err.Error(), "could not undo")

		_, err = repo.FindByKey(toolKey)
		require.ErrorIs(t, err, state.ErrNotFound)
	})

	// An undo that cannot read the other instances leaves every package as
	// it is, and the journal for the next try.
	t.Run("undo_unreadable", func(t *testing.T) {
		e, f, repo := newToolEngine(t)
		e.host = &breakOnStart{Fake: f}

		_, err := e.Install(t.Context(), toolRequest)
		require.ErrorContains(t, err, "could not undo the failed apply")
		require.ErrorContains(t, err, "could not read instance: ze0s/broken")

		assert.Equal(t, map[string]string{"jq": "manual", "tree": "manual"}, marks(t, f, "jq", "tree"))
		assert.Equal(t, []string{"package ca-certificates", "package jq", "package tree", "artifact " + toolLink, "unit " + toolUnit}, recordedOf(t, repo, toolKey))
	})

	// badPackage is a package as no brrito records it.
	badPackage := state.Resource{Kind: resource.KindPackage, ID: "jq", Attrs: []byte(`{"installed_by_brrito":"yes"}`)}

	t.Run("bad_package", func(t *testing.T) {
		e, _, repo := newToolEngine(t)

		require.NoError(t, repo.Store(&state.Instance{
			Owner:     "ze0s",
			Name:      "other",
			Recipe:    "tool",
			Resources: []state.Resource{badPackage},
		}))

		_, err := e.Plan(t.Context(), toolRequest)
		require.ErrorContains(t, err, "could not read state of instance: ze0s/other: could not read package from state: jq")
	})

	t.Run("bad_own_package", func(t *testing.T) {
		e, _, repo := newToolEngine(t)

		_, err := e.Install(t.Context(), toolRequest)
		require.NoError(t, err)

		instance, err := repo.FindByKey(toolKey)
		require.NoError(t, err)

		instance.Resources[0] = badPackage
		require.NoError(t, repo.Store(instance))

		_, err = e.Plan(t.Context(), toolRequest)
		require.ErrorContains(t, err, "could not read state of instance: ze0s/tool: could not read package from state: jq")
	})
}
