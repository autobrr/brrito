package resource

import (
	"context"
	"encoding/json/jsontext"
	"strconv"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ resource = (*Package)(nil)

// newAptHost returns a machine whose distro offers jq, which depends on
// libjq1, and tree. apt has not fetched its lists yet.
func newAptHost() *host.Fake {
	f := host.NewFake()
	f.AddMirrorPackage("jq", "libjq1")
	f.AddMirrorPackage("libjq1")
	f.AddMirrorPackage("tree")

	return f
}

func findPackage(t *testing.T, f *host.Fake, name string) host.Package {
	t.Helper()

	found, err := f.Packages(t.Context(), []string{name})
	require.NoError(t, err)

	return found[0]
}

func TestPackage_Apply_Missing(t *testing.T) {
	f := newAptHost()
	lists := NewPackageLists(f)
	p := NewPackage(f, lists, "jq", false)

	change, err := p.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)
	assert.True(t, p.InstalledByBrrito, "Apply installs it")

	require.NoError(t, p.Apply(t.Context()))

	assert.Equal(t, host.Package{Name: "jq", Installed: true}, findPackage(t, f, "jq"))
	assert.Equal(t, host.Package{Name: "libjq1", Installed: true, Auto: true}, findPackage(t, f, "libjq1"))

	change, err = p.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// The lists are fetched once for the packages of an apply, so what the
	// mirror offers after that is not seen.
	f.AddMirrorPackage("curl")

	err = NewPackage(f, lists, "curl", false).Apply(t.Context())
	assert.ErrorContains(t, err, "could not install package: curl")
	assert.ErrorContains(t, err, "apt has no package named curl")

	require.NoError(t, NewPackage(f, NewPackageLists(f), "curl", false).Apply(t.Context()))
}

func TestPackage_Apply_ListsLocked(t *testing.T) {
	f := newAptHost()
	lists := NewPackageLists(f)
	p := NewPackage(f, lists, "jq", true)

	f.LockAptLists(true)

	err := p.Apply(t.Context())
	assert.ErrorContains(t, err, "could not install package: jq")
	assert.ErrorContains(t, err, "could not update package lists")
	assert.False(t, findPackage(t, f, "jq").Installed)

	// Lists that could not be fetched are fetched on the next try.
	f.LockAptLists(false)

	require.NoError(t, p.Apply(t.Context()))
	assert.True(t, findPackage(t, f, "jq").Installed)
}

func TestPackage_Apply_InstallFails(t *testing.T) {
	f := newAptHost()
	p := NewPackage(f, NewPackageLists(f), "jq", false)

	f.LockApt(true)

	err := p.Apply(t.Context())
	assert.ErrorContains(t, err, "could not install package: jq")
	assert.ErrorContains(t, err, "Unable to acquire the dpkg frontend lock")
}

func TestPackage_Apply_HeldForAnother(t *testing.T) {
	f := newAptHost()
	f.PutPackage("libjq1", true)

	p := NewPackage(f, NewPackageLists(f), "libjq1", false)

	change, err := p.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action:      ActionUpdate,
		Differences: []Difference{{Field: "mark", Have: "auto", Want: "manual"}},
	}, change)
	assert.True(t, p.InstalledByBrrito, "Apply installs it by name")

	// A package that is there needs no lists.
	f.LockAptLists(true)

	require.NoError(t, p.Apply(t.Context()))
	assert.Equal(t, host.Package{Name: "libjq1", Installed: true}, findPackage(t, f, "libjq1"))
}

func TestPackage_Apply_InstalledByHand(t *testing.T) {
	f := newAptHost()
	f.PutPackage("tree", false)

	p := NewPackage(f, NewPackageLists(f), "tree", false)

	change, err := p.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
	assert.False(t, p.InstalledByBrrito, "it was there before brrito")

	// Nothing runs, so a held lock is no matter.
	f.LockApt(true)

	require.NoError(t, p.Apply(t.Context()))
}

// A package that someone installs by hand between Diff and Apply is theirs,
// unless the records say brrito installed it before.
func TestPackage_Apply_InstalledByHandSinceDiff(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run("known_"+strconv.FormatBool(known), func(t *testing.T) {
			f := newAptHost()
			p := NewPackage(f, NewPackageLists(f), "jq", known)

			change, err := p.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, Change{Action: ActionCreate}, change)
			assert.True(t, p.InstalledByBrrito)

			f.PutPackage("jq", false)

			// Nothing runs, so a held lock is no matter.
			f.LockApt(true)

			require.NoError(t, p.Apply(t.Context()))
			assert.Equal(t, known, p.InstalledByBrrito)
			assert.Equal(t, host.Package{Name: "jq", Installed: true}, findPackage(t, f, "jq"))
		})
	}
}

func TestPackage_Apply_Recorded(t *testing.T) {
	f := newAptHost()

	p, err := LoadPackage(f, "jq", jsontext.Value(`{"installed_by_brrito":true}`))
	require.NoError(t, err)

	assert.ErrorContains(t, p.Apply(t.Context()), "could not install package jq: it is one state keeps, and no recipe asks for it")
	assert.False(t, findPackage(t, f, "jq").Installed)
}

func TestPackage_Attrs(t *testing.T) {
	f := newAptHost()

	attrs, err := NewPackage(f, nil, "jq", true).Attrs()
	require.NoError(t, err)
	assert.JSONEq(t, `{"installed_by_brrito":true}`, string(attrs))

	// One that was there before brrito says nothing.
	attrs, err = NewPackage(f, nil, "jq", false).Attrs()
	require.NoError(t, err)
	assert.Equal(t, `{}`, string(attrs))

	p, err := LoadPackage(f, "jq", jsontext.Value(`{"installed_by_brrito":true}`))
	require.NoError(t, err)
	assert.Equal(t, "jq", p.ID())
	assert.Equal(t, KindPackage, p.Kind())
	assert.True(t, p.InstalledByBrrito)

	_, err = LoadPackage(f, "jq", jsontext.Value(`{"installed_by_brrito":"yes"}`))
	assert.ErrorContains(t, err, "could not read package from state: jq")
}

func TestPackage_Delete(t *testing.T) {
	tests := []struct {
		name string
		// put installs the package before the test, held for another's sake
		// when auto is set.
		put               bool
		auto              bool
		installedByBrrito bool
		shared            bool
		want              host.Package
	}{
		{
			name:              "installed_by_brrito",
			put:               true,
			installedByBrrito: true,
			want:              host.Package{Name: "jq", Installed: true, Auto: true},
		},
		{
			name: "installed_before_brrito",
			put:  true,
			want: host.Package{Name: "jq", Installed: true},
		},
		{
			name:              "another_instance_needs_it",
			put:               true,
			installedByBrrito: true,
			shared:            true,
			want:              host.Package{Name: "jq", Installed: true},
		},
		{
			name:              "marked_already",
			put:               true,
			auto:              true,
			installedByBrrito: true,
			want:              host.Package{Name: "jq", Installed: true, Auto: true},
		},
		{
			name:              "gone",
			installedByBrrito: true,
			want:              host.Package{Name: "jq"},
		},
	}
	for _, tt := range tests {
		for _, purge := range []bool{false, true} {
			t.Run(tt.name+"/purge_"+strconv.FormatBool(purge), func(t *testing.T) {
				f := newAptHost()
				if tt.put {
					f.PutPackage("jq", tt.auto)
				}

				p := NewPackage(f, nil, "jq", tt.installedByBrrito)
				p.Share(tt.shared)

				// brrito never removes a package.
				assert.True(t, p.Stays(purge))

				require.NoError(t, p.Delete(t.Context(), purge))
				assert.Equal(t, tt.want, findPackage(t, f, "jq"))

				// A second delete has nothing left to do, so it runs nothing.
				f.LockApt(true)
				require.NoError(t, p.Delete(t.Context(), purge))
			})
		}
	}
}

func TestPackage_Delete_MarkFails(t *testing.T) {
	f := newAptHost()
	f.PutPackage("jq", false)
	f.LockApt(true)

	err := NewPackage(f, nil, "jq", true).Delete(t.Context(), false)
	assert.ErrorContains(t, err, "could not hand back package: jq")
	assert.Equal(t, host.Package{Name: "jq", Installed: true}, findPackage(t, f, "jq"))
}

func TestPackage_Restore(t *testing.T) {
	tests := []struct {
		name string
		// before is how the package was when the snapshot was taken, and
		// change what the apply did to it after.
		before func(f *host.Fake)
		change func(t *testing.T, p *Package)
		// shared says another instance needs the package by the time of
		// the undo.
		shared bool
		want   host.Package
	}{
		{
			// brrito cannot take away what it installed, and hands it back.
			name:   "installed",
			before: func(*host.Fake) {},
			change: func(t *testing.T, p *Package) { require.NoError(t, p.Apply(t.Context())) },
			want:   host.Package{Name: "jq", Installed: true, Auto: true},
		},
		{
			// Handing it back would leave it to apt autoremove under the
			// other instance.
			name:   "installed_shared",
			before: func(*host.Fake) {},
			change: func(t *testing.T, p *Package) { require.NoError(t, p.Apply(t.Context())) },
			shared: true,
			want:   host.Package{Name: "jq", Installed: true},
		},
		{
			name:   "marked_by_hand",
			before: func(f *host.Fake) { f.PutPackage("jq", true) },
			change: func(t *testing.T, p *Package) { require.NoError(t, p.Apply(t.Context())) },
			want:   host.Package{Name: "jq", Installed: true, Auto: true},
		},
		{
			name:   "marked_by_hand_shared",
			before: func(f *host.Fake) { f.PutPackage("jq", true) },
			change: func(t *testing.T, p *Package) { require.NoError(t, p.Apply(t.Context())) },
			shared: true,
			want:   host.Package{Name: "jq", Installed: true},
		},
		{
			name:   "handed_back",
			before: func(f *host.Fake) { f.PutPackage("jq", false) },
			change: func(t *testing.T, p *Package) { require.NoError(t, p.Delete(t.Context(), false)) },
			want:   host.Package{Name: "jq", Installed: true},
		},
		{
			name:   "unchanged",
			before: func(f *host.Fake) { f.PutPackage("jq", false) },
			change: func(*testing.T, *Package) {},
			want:   host.Package{Name: "jq", Installed: true},
		},
		{
			name:   "unchanged_auto",
			before: func(f *host.Fake) { f.PutPackage("jq", true) },
			change: func(*testing.T, *Package) {},
			want:   host.Package{Name: "jq", Installed: true, Auto: true},
		},
		{
			// Someone removed it since. There is nothing to put a mark on.
			name:   "removed_since",
			before: func(f *host.Fake) { f.PutPackage("jq", true) },
			change: func(t *testing.T, p *Package) {
				require.NoError(t, p.Apply(t.Context()))
				p.apt.(*host.Fake).RemovePackage("jq")
			},
			want: host.Package{Name: "jq"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAptHost()
			tt.before(f)

			p := NewPackage(f, NewPackageLists(f), "jq", true)

			snapshot, err := p.Snapshot(t.Context())
			require.NoError(t, err)

			tt.change(t, p)
			p.Share(tt.shared)

			require.NoError(t, p.Restore(t.Context(), snapshot))
			assert.Equal(t, tt.want, findPackage(t, f, "jq"))

			// Restored, it has nothing left to do, so it runs nothing.
			f.LockApt(true)
			require.NoError(t, p.Restore(t.Context(), snapshot))
		})
	}
}

func TestPackage_Restore_Fails(t *testing.T) {
	tests := []struct {
		name     string
		snapshot string
		auto     bool
	}{
		{name: "mark_by_hand", snapshot: `{"installed":true}`, auto: true},
		{name: "mark_auto", snapshot: `{"installed":false}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAptHost()
			f.PutPackage("jq", tt.auto)
			f.LockApt(true)

			err := NewPackage(f, nil, "jq", true).Restore(t.Context(), jsontext.Value(tt.snapshot))
			assert.ErrorContains(t, err, "could not restore package: jq")
			assert.Equal(t, tt.auto, findPackage(t, f, "jq").Auto)
		})
	}

	f := newAptHost()
	err := NewPackage(f, nil, "jq", true).Restore(t.Context(), jsontext.Value(`[]`))
	assert.ErrorContains(t, err, "could not read snapshot of package: jq")
}

// TestPackage_Unanswered covers every call when dpkg and apt can't be asked.
func TestPackage_Unanswered(t *testing.T) {
	f := newAptHost()
	f.PutPackage("jq", false)

	p := NewPackage(f, NewPackageLists(f), "jq", true)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	calls := map[string]func() error{
		"diff":     func() error { _, err := p.Diff(ctx); return err },
		"apply":    func() error { return p.Apply(ctx) },
		"delete":   func() error { return p.Delete(ctx, false) },
		"snapshot": func() error { _, err := p.Snapshot(ctx); return err },
		"restore":  func() error { return p.Restore(ctx, jsontext.Value(`{"installed":false}`)) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			assert.ErrorIs(t, err, context.Canceled)
			assert.ErrorContains(t, err, "could not check package: jq")
		})
	}

	assert.Equal(t, host.Package{Name: "jq", Installed: true}, findPackage(t, f, "jq"))
}

// A package that starts a service the instance has no use for has it
// stopped, by the one apply that installs the package.
func TestPackage_Apply_Stops(t *testing.T) {
	const unit = "jq.service"

	f := newAptHost()
	f.ShipUnit("jq", unit, true)

	p := NewPackage(f, NewPackageLists(f), "jq", false)
	p.Stops(f, unit)

	require.NoError(t, p.Apply(t.Context()))
	assert.True(t, findPackage(t, f, "jq").Installed)
	assert.Equal(t, host.UnitInactive, f.Unit(unit).Active)
	assert.False(t, f.Unit(unit).Enabled)

	// The admin starts it, and it is theirs from then on.
	require.NoError(t, f.EnableUnit(t.Context(), unit))
	require.NoError(t, f.StartUnit(t.Context(), unit))

	change, err := p.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, p.Apply(t.Context()))
	assert.Equal(t, host.UnitActive, f.Unit(unit).Active)
	assert.True(t, f.Unit(unit).Enabled)
}

// A package the machine had before brrito keeps its service as it is.
func TestPackage_Apply_Stops_NotItsOwn(t *testing.T) {
	const unit = "jq.service"

	f := newAptHost()
	f.ShipUnit("jq", unit, true)
	require.NoError(t, f.UpdatePackageLists(t.Context()))
	require.NoError(t, f.InstallPackages(t.Context(), []string{"jq"}))
	require.Equal(t, host.UnitActive, f.Unit(unit).Active)

	p := NewPackage(f, NewPackageLists(f), "jq", false)
	p.Stops(f, unit)

	require.NoError(t, p.Apply(t.Context()))
	assert.Equal(t, host.UnitActive, f.Unit(unit).Active)
	assert.True(t, f.Unit(unit).Enabled)
}
