package resource

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testPackage      = "nginx"
	testPackagedUnit = "nginx.service"
)

// newPackagedHost returns a machine whose mirrors offer a package that ships
// a unit. started says whether the package's scripts start the unit.
func newPackagedHost(t *testing.T, started bool) *host.Fake {
	t.Helper()

	f := host.NewFake()
	f.AddMirrorPackage(testPackage)
	f.ShipUnit(testPackage, testPackagedUnit, started)
	require.NoError(t, f.UpdatePackageLists(t.Context()))

	return f
}

func installPackage(t *testing.T, f *host.Fake) {
	t.Helper()

	require.NoError(t, f.InstallPackages(t.Context(), []string{testPackage}))
}

func packagedState(t *testing.T, f *host.Fake) host.UnitState {
	t.Helper()

	state, err := f.UnitState(t.Context(), testPackagedUnit)
	require.NoError(t, err)

	// A run's name differs from one start to the next.
	state.InvocationID = ""

	return state
}

func TestPackagedUnit_Diff(t *testing.T) {
	f := newPackagedHost(t, false)
	u := NewPackagedUnit(f, testPackagedUnit)

	// The package is not installed, so systemd knows no such unit.
	change, err := u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	installPackage(t, f)

	change, err = u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action:      ActionUpdate,
		Differences: []Difference{{Field: "active", Have: "inactive", Want: "active"}},
	}, change)

	require.NoError(t, f.DisableUnit(t.Context(), testPackagedUnit))

	change, err = u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action: ActionUpdate,
		Differences: []Difference{
			{Field: "enabled", Have: "false", Want: "true"},
			{Field: "active", Have: "inactive", Want: "active"},
		},
	}, change)
}

func TestPackagedUnit_Apply(t *testing.T) {
	tests := []struct {
		name string
		// started says the package's scripts started the unit.
		started bool
		// disabled takes the unit out of the boot before the apply.
		disabled   bool
		wantStarts int
	}{
		// What a package leaves on most machines: nothing for brrito to do.
		{name: "started_by_the_package", started: true, wantStarts: 1},
		// A policy-rc.d forbade the start.
		{name: "not_started", wantStarts: 1},
		{name: "not_started_and_disabled", disabled: true, wantStarts: 1},
		{name: "disabled_and_running", started: true, disabled: true, wantStarts: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPackagedHost(t, tt.started)
			installPackage(t, f)

			if tt.disabled {
				require.NoError(t, f.DisableUnit(t.Context(), testPackagedUnit))
			}

			u := NewPackagedUnit(f, testPackagedUnit)
			require.NoError(t, u.Apply(t.Context()))

			assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, packagedState(t, f))
			// A unit that runs is not started over.
			assert.Equal(t, tt.wantStarts, f.Unit(testPackagedUnit).Starts)

			change, err := u.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, Change{Action: ActionNone}, change)

			// brrito wrote no unit file of its own.
			assertMissing(t, f, "/etc/systemd/system/"+testPackagedUnit)
		})
	}
}

func TestPackagedUnit_Apply_NoPackage(t *testing.T) {
	f := newPackagedHost(t, true)

	err := NewPackagedUnit(f, testPackagedUnit).Apply(t.Context())
	require.EqualError(t, err, "could not apply unit nginx.service: systemd knows no such unit, so no installed package ships it")

	assert.Equal(t, host.FakeUnit{Active: host.UnitInactive}, f.Unit(testPackagedUnit))
}

func TestPackagedUnit_Apply_StartFails(t *testing.T) {
	f := newPackagedHost(t, true)
	f.FailUnit(testPackagedUnit)

	// The package's install goes through with a unit that does not start.
	installPackage(t, f)
	require.Equal(t, host.UnitFailed, f.Unit(testPackagedUnit).Active)

	err := NewPackagedUnit(f, testPackagedUnit).Apply(t.Context())
	require.ErrorIs(t, err, host.ErrUnitFailed)
	assert.ErrorContains(t, err, "could not apply unit: nginx.service")
}

func TestPackagedUnit_RestartAndStop(t *testing.T) {
	f := newPackagedHost(t, true)
	installPackage(t, f)

	u := NewPackagedUnit(f, testPackagedUnit)

	require.NoError(t, u.Restart(t.Context()))
	assert.Equal(t, 2, f.Unit(testPackagedUnit).Starts)

	require.NoError(t, u.Stop(t.Context()))
	assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitInactive}, packagedState(t, f))

	// Stopping what does not run is fine.
	require.NoError(t, u.Stop(t.Context()))
}

func TestPackagedUnit_Delete(t *testing.T) {
	f := newPackagedHost(t, true)
	installPackage(t, f)

	u := NewPackagedUnit(f, testPackagedUnit)
	assert.False(t, u.Stays(false))

	require.NoError(t, u.Delete(t.Context(), false))

	// The unit is the package's and stays, stopped and out of the boot.
	assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, packagedState(t, f))
	assertMissing(t, f, "/etc/systemd/system/"+testPackagedUnit)

	// Nothing left to do is fine.
	require.NoError(t, u.Delete(t.Context(), false))
}

func TestPackagedUnit_Delete_Failed(t *testing.T) {
	f := newPackagedHost(t, true)
	f.FailUnit(testPackagedUnit)
	installPackage(t, f)
	require.Equal(t, host.UnitFailed, f.Unit(testPackagedUnit).Active)

	require.NoError(t, NewPackagedUnit(f, testPackagedUnit).Delete(t.Context(), false))

	// systemd does not go on listing the unit as failed.
	assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, packagedState(t, f))
}

// An admin removed the package since, and its unit with it.
func TestPackagedUnit_Delete_PackageGone(t *testing.T) {
	f := newPackagedHost(t, true)
	installPackage(t, f)
	f.RemovePackage(testPackage)

	require.NoError(t, NewPackagedUnit(f, testPackagedUnit).Delete(t.Context(), false))

	// No stand-in for a unit file is left behind, as for a unit brrito wrote.
	assertMissing(t, f, "/etc/systemd/system/"+testPackagedUnit)
}

func TestPackagedUnit_Restore(t *testing.T) {
	tests := []struct {
		name string
		// before sets the machine up as the apply found it.
		before func(t *testing.T, f *host.Fake)
		// change is what the apply, or an admin, did since the snapshot.
		change       func(t *testing.T, f *host.Fake, u *Unit)
		wantSnapshot string
		want         host.UnitState
		wantStarts   int
	}{
		{
			// brrito never removes a package, so the unit stays, stopped and
			// out of the boot.
			name:   "package_was_not_installed",
			before: func(*testing.T, *host.Fake) {},
			change: func(t *testing.T, f *host.Fake, u *Unit) {
				t.Helper()
				installPackage(t, f)
				require.NoError(t, u.Apply(t.Context()))
			},
			wantSnapshot: `{"exists":false}`,
			want:         host.UnitState{Exists: true, Active: host.UnitInactive},
			wantStarts:   1,
		},
		{
			name:   "package_was_not_installed_and_is_not_now",
			before: func(*testing.T, *host.Fake) {},
			change: func(*testing.T, *host.Fake, *Unit) {},

			wantSnapshot: `{"exists":false}`,
			want:         host.UnitState{Active: host.UnitInactive},
		},
		{
			name:   "ran_and_runs",
			before: installPackage,
			change: func(t *testing.T, _ *host.Fake, u *Unit) {
				t.Helper()
				require.NoError(t, u.Apply(t.Context()))
			},
			wantSnapshot: `{"exists":true,"enabled":true,"active":true}`,
			want:         host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive},
			// It is not started over.
			wantStarts: 1,
		},
		{
			// The undo of an apply stops every unit before it restores them.
			name:   "ran_and_was_stopped",
			before: installPackage,
			change: func(t *testing.T, _ *host.Fake, u *Unit) {
				t.Helper()
				require.NoError(t, u.Stop(t.Context()))
			},
			wantSnapshot: `{"exists":true,"enabled":true,"active":true}`,
			want:         host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive},
			wantStarts:   2,
		},
		{
			name: "stopped_and_disabled",
			before: func(t *testing.T, f *host.Fake) {
				t.Helper()
				installPackage(t, f)
				require.NoError(t, f.StopUnit(t.Context(), testPackagedUnit))
				require.NoError(t, f.DisableUnit(t.Context(), testPackagedUnit))
			},
			change: func(t *testing.T, _ *host.Fake, u *Unit) {
				t.Helper()
				require.NoError(t, u.Apply(t.Context()))
			},
			wantSnapshot: `{"exists":true}`,
			want:         host.UnitState{Exists: true, Active: host.UnitInactive},
			wantStarts:   2,
		},
		{
			name: "stopped_and_enabled",
			before: func(t *testing.T, f *host.Fake) {
				t.Helper()
				installPackage(t, f)
				require.NoError(t, f.StopUnit(t.Context(), testPackagedUnit))
			},
			change: func(t *testing.T, _ *host.Fake, u *Unit) {
				t.Helper()
				require.NoError(t, u.Apply(t.Context()))
			},
			wantSnapshot: `{"exists":true,"enabled":true}`,
			want:         host.UnitState{Exists: true, Enabled: true, Active: host.UnitInactive},
			wantStarts:   2,
		},
		{
			name: "disabled_and_running",
			before: func(t *testing.T, f *host.Fake) {
				t.Helper()
				installPackage(t, f)
				require.NoError(t, f.DisableUnit(t.Context(), testPackagedUnit))
			},
			change: func(t *testing.T, _ *host.Fake, u *Unit) {
				t.Helper()
				require.NoError(t, u.Apply(t.Context()))
			},
			wantSnapshot: `{"exists":true,"active":true}`,
			want:         host.UnitState{Exists: true, Active: host.UnitActive},
			wantStarts:   1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPackagedHost(t, true)
			tt.before(t, f)

			u := NewPackagedUnit(f, testPackagedUnit)

			snapshot, err := u.Snapshot(t.Context())
			require.NoError(t, err)
			assert.JSONEq(t, tt.wantSnapshot, string(snapshot))

			tt.change(t, f, u)

			require.NoError(t, u.Restore(t.Context(), snapshot))

			assert.Equal(t, tt.want, packagedState(t, f))
			assert.Equal(t, tt.wantStarts, f.Unit(testPackagedUnit).Starts)
			assertMissing(t, f, "/etc/systemd/system/"+testPackagedUnit)
		})
	}
}

// A start that failed during the apply does not leave the unit listed as
// failed once the apply is undone.
func TestPackagedUnit_Restore_StartFailed(t *testing.T) {
	f := newPackagedHost(t, false)
	installPackage(t, f)
	f.FailUnit(testPackagedUnit)

	u := NewPackagedUnit(f, testPackagedUnit)

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)

	require.ErrorIs(t, u.Apply(t.Context()), host.ErrUnitFailed)
	require.Equal(t, host.UnitFailed, f.Unit(testPackagedUnit).Active)

	require.NoError(t, u.Restore(t.Context(), snapshot))

	assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitInactive}, packagedState(t, f))
}

func TestPackagedUnit_State(t *testing.T) {
	f := newPackagedHost(t, true)
	installPackage(t, f)

	u := NewPackagedUnit(f, testPackagedUnit)

	assert.Equal(t, "unit", u.Kind())
	assert.Equal(t, testPackagedUnit, u.ID())

	attrs, err := u.Attrs()
	require.NoError(t, err)
	// State files hold this, so the shape is a contract with every later brrito.
	assert.JSONEq(t, `{"packaged":true}`, string(attrs))

	loaded, err := LoadUnit(f, f, u.ID(), attrs)
	require.NoError(t, err)
	assert.True(t, loaded.Packaged)

	// A unit from state runs and stops like one from a recipe: there is no
	// content it would lack.
	require.NoError(t, loaded.Delete(t.Context(), false))
	assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, packagedState(t, f))

	require.NoError(t, loaded.Apply(t.Context()))
	assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, packagedState(t, f))
}

// The scripts of a package put its unit into the boot and start it. A
// snapshot from before the package says the unit was not there, and a
// restore from it survives a brrito that was killed and built the unit again
// from state.
func TestPackagedUnit_Restore_SnapshotBeforePackage(t *testing.T) {
	f := newPackagedHost(t, true)
	u := NewPackagedUnit(f, testPackagedUnit)

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":false}`, string(snapshot))

	installPackage(t, f)
	require.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive}, packagedState(t, f))

	attrs, err := u.Attrs()
	require.NoError(t, err)

	loaded, err := LoadUnit(f, f, testPackagedUnit, attrs)
	require.NoError(t, err)
	require.NoError(t, loaded.Restore(t.Context(), snapshot))

	assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, packagedState(t, f))

	// A snapshot taken once the package is there reads the unit as it is.
	require.NoError(t, u.Apply(t.Context()))

	snapshot, err = u.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":true,"enabled":true,"active":true}`, string(snapshot))
}

// A unit that ran and whose package is gone cannot be put back, and the
// restore says so.
func TestPackagedUnit_Restore_PackageGone(t *testing.T) {
	tests := []struct {
		name     string
		snapshot string
		wantErr  string
	}{
		{name: "ran", snapshot: `{"exists":true,"enabled":true,"active":true}`, wantErr: "could not restore unit nginx.service: systemd knows no such unit, so its package was removed"},
		{name: "in_the_boot", snapshot: `{"exists":true,"enabled":true}`, wantErr: "could not restore unit nginx.service"},
		{name: "stopped", snapshot: `{"exists":true}`},
		{name: "not_there", snapshot: `{"exists":false}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPackagedHost(t, true)

			err := NewPackagedUnit(f, testPackagedUnit).Restore(t.Context(), jsontext.Value(tt.snapshot))
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)

				return
			}

			assert.NoError(t, err)
		})
	}
}
