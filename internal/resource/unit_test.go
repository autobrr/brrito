package resource

import (
	"context"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testUnit     = "brrito-autobrr.service"
	testUnitPath = "/etc/systemd/system/" + testUnit

	testUnitV1 = "[Service]\nExecStart=/current/bin/autobrr --config=/home/ze0s/.config/autobrr\n"
	testUnitV2 = "[Service]\nExecStart=/current/bin/autobrr --config=/srv/autobrr\n"
)

var _ resource = (*Unit)(nil)

func newUnitHost(t *testing.T) *host.Fake {
	t.Helper()

	f := host.NewFake()
	require.NoError(t, f.MkdirAll("/etc/systemd/system", 0o755))

	return f
}

// running returns a machine on which the unit is applied with its first
// definition.
func running(t *testing.T) *host.Fake {
	t.Helper()

	f := newUnitHost(t)
	require.NoError(t, NewUnit(f, f, testUnit, []byte(testUnitV1)).Apply(t.Context()))

	return f
}

func TestUnit_Apply_Create(t *testing.T) {
	f := newUnitHost(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	change, err := u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	require.NoError(t, u.Apply(t.Context()))

	assert.Equal(t, testUnitV1, readFile(t, f, testUnitPath))
	assertPath(t, f, testUnitPath, 0o644, Owner{})
	assert.Equal(t, host.FakeUnit{Enabled: true, Active: host.UnitActive, Started: testUnitV1, Starts: 1}, f.Unit(testUnit))

	change, err = u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// A second apply leaves a running app alone.
	require.NoError(t, u.Apply(t.Context()))
	assert.Equal(t, 1, f.Unit(testUnit).Starts)
}

func TestUnit_Apply_NewDefinition(t *testing.T) {
	f := running(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV2))

	change, err := u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action: ActionUpdate,
		Differences: []Difference{
			{Field: "sha256", Have: NewUnit(f, f, testUnit, []byte(testUnitV1)).SHA256, Want: u.SHA256},
		},
	}, change)

	require.NoError(t, u.Apply(t.Context()))

	// What runs is what the file says now, which takes a reload and a restart.
	assert.Equal(t, host.FakeUnit{Enabled: true, Active: host.UnitActive, Started: testUnitV2, Starts: 2}, f.Unit(testUnit))
}

func TestUnit_Apply_Drift(t *testing.T) {
	tests := []struct {
		name       string
		drift      func(t *testing.T, f *host.Fake)
		wantChange Change
		wantStarts int
	}{
		{
			name: "stopped",
			drift: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.StopUnit(t.Context(), testUnit))
			},
			wantChange: Change{
				Action:      ActionUpdate,
				Differences: []Difference{{Field: "active", Have: "inactive", Want: "active"}},
			},
			wantStarts: 2,
		},
		{
			name: "disabled",
			drift: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.DisableUnit(t.Context(), testUnit))
			},
			wantChange: Change{
				Action:      ActionUpdate,
				Differences: []Difference{{Field: "enabled", Have: "false", Want: "true"}},
			},
			// Enabling a unit is no reason to restart the app.
			wantStarts: 1,
		},
		{
			name: "file_deleted",
			drift: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.Remove(testUnitPath))
			},
			wantChange: Change{Action: ActionCreate},
			// Nothing says the unit that still runs is the one the file
			// describes, so it restarts.
			wantStarts: 2,
		},
		{
			name: "file_deleted_and_reloaded",
			drift: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.Remove(testUnitPath))
				require.NoError(t, f.ReloadUnits(t.Context()))
			},
			wantChange: Change{Action: ActionCreate},
			wantStarts: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := running(t)
			tt.drift(t, f)

			u := NewUnit(f, f, testUnit, []byte(testUnitV1))

			change, err := u.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tt.wantChange, change)

			require.NoError(t, u.Apply(t.Context()))

			assert.Equal(t, testUnitV1, readFile(t, f, testUnitPath))
			assert.Equal(t, host.FakeUnit{Enabled: true, Active: host.UnitActive, Started: testUnitV1, Starts: tt.wantStarts}, f.Unit(testUnit))

			change, err = u.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, Change{Action: ActionNone}, change)
		})
	}
}

// A brrito that is killed between the write and the reload leaves the right
// file on disk, and a systemd that holds what the file said before.
func TestUnit_Apply_KilledBeforeReload(t *testing.T) {
	tests := []struct {
		name string
		// stopped has the unit not running when the next apply comes.
		stopped bool
	}{
		// The app runs what the old file said, so it has to restart.
		{name: "running"},
		{name: "stopped", stopped: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := running(t)

			if tt.stopped {
				require.NoError(t, f.StopUnit(t.Context(), testUnit))
			}

			require.NoError(t, f.WriteFile(testUnitPath, []byte(testUnitV2), 0o644))

			u := NewUnit(f, f, testUnit, []byte(testUnitV2))

			wantDifferences := []Difference{{Field: "loaded", Have: "false", Want: "true"}}
			if tt.stopped {
				wantDifferences = append(wantDifferences, Difference{Field: "active", Have: "inactive", Want: "active"})
			}

			change, err := u.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, Change{Action: ActionUpdate, Differences: wantDifferences}, change)

			require.NoError(t, u.Apply(t.Context()))

			assert.Equal(t, host.FakeUnit{Enabled: true, Active: host.UnitActive, Started: testUnitV2, Starts: 2}, f.Unit(testUnit))

			change, err = u.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, Change{Action: ActionNone}, change)
		})
	}
}

func TestUnit_Apply_StartFails(t *testing.T) {
	f := newUnitHost(t)
	f.FailUnit(testUnit)

	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)

	err = u.Apply(t.Context())
	require.ErrorIs(t, err, host.ErrUnitFailed)
	require.ErrorContains(t, err, "could not apply unit: "+testUnit)

	change, err := u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action:      ActionUpdate,
		Differences: []Difference{{Field: "active", Have: "failed", Want: "active"}},
	}, change)

	// Undoing the failed step leaves no trace of the unit, and systemd does
	// not go on listing it as failed.
	require.NoError(t, u.Restore(t.Context(), snapshot))

	assertMissing(t, f, testUnitPath)
	assert.Equal(t, host.UnitState{Active: host.UnitInactive}, unitState(t, f))
	assert.False(t, f.Unit(testUnit).Enabled)
}

func unitState(t *testing.T, f *host.Fake) host.UnitState {
	t.Helper()

	state, err := f.UnitState(t.Context(), testUnit)
	require.NoError(t, err)

	return state
}

func TestUnit_Restart(t *testing.T) {
	f := running(t)

	require.NoError(t, NewUnit(f, f, testUnit, []byte(testUnitV1)).Restart(t.Context()))
	assert.Equal(t, 2, f.Unit(testUnit).Starts)
}

func TestUnit_Stop(t *testing.T) {
	f := running(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	require.NoError(t, u.Stop(t.Context()))

	// The app is down and the unit is still there, to start at boot.
	assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitInactive}, unitState(t, f))
	assert.Equal(t, testUnitV1, readFile(t, f, testUnitPath))

	// Stopping what does not run is fine, and so is a unit that never was.
	require.NoError(t, u.Stop(t.Context()))
	require.NoError(t, NewUnit(f, f, "brrito-other.service", []byte(testUnitV1)).Stop(t.Context()))
}

func TestUnit_Delete(t *testing.T) {
	f := running(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	require.NoError(t, u.Delete(t.Context(), false))

	assertMissing(t, f, testUnitPath)
	assert.Equal(t, host.UnitState{Active: host.UnitInactive}, unitState(t, f))
	assert.False(t, f.Unit(testUnit).Enabled)

	// Nothing there is nothing to do, and nothing is left of the try.
	require.NoError(t, u.Delete(t.Context(), false))
	assertMissing(t, f, testUnitPath)
}

func TestUnit_Delete_FileDeleted(t *testing.T) {
	tests := []struct {
		name   string
		reload bool
	}{
		// systemd still holds the unit, and still reports it as enabled.
		{name: "not_reloaded"},
		// systemd holds no more than a running process, and reports nothing
		// as enabled.
		{name: "reloaded", reload: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := running(t)

			// Someone deleted the unit file and the app runs on.
			require.NoError(t, f.Remove(testUnitPath))

			if tt.reload {
				require.NoError(t, f.ReloadUnits(t.Context()))
			}

			require.NoError(t, NewUnit(f, f, testUnit, []byte(testUnitV1)).Delete(t.Context(), false))

			assert.Equal(t, host.UnitState{Active: host.UnitInactive}, unitState(t, f))
			// The link that started the unit at boot went too. It would
			// lead nowhere, and start the unit of a later install.
			assert.False(t, f.Unit(testUnit).Enabled)
			// The file that stood in for the unit file is gone again.
			assertMissing(t, f, testUnitPath)
		})
	}
}

func TestUnit_Delete_Failed(t *testing.T) {
	f := newUnitHost(t)
	f.FailUnit(testUnit)

	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	require.ErrorIs(t, u.Apply(t.Context()), host.ErrUnitFailed)
	assert.Equal(t, host.UnitFailed, f.Unit(testUnit).Active)

	require.NoError(t, u.Delete(t.Context(), false))

	// Without a reset systemd lists the unit as failed after its file is gone.
	assertMissing(t, f, testUnitPath)
	assert.Equal(t, host.UnitState{Active: host.UnitInactive}, unitState(t, f))
}

func TestUnit_Delete_UnreadableFile(t *testing.T) {
	f := running(t)

	// What is at the unit's path is no file, and a remove does not write
	// over what it cannot read.
	require.NoError(t, f.Remove(testUnitPath))
	require.NoError(t, f.Mkdir(testUnitPath, 0o755))

	err := NewUnit(f, f, testUnit, []byte(testUnitV1)).Delete(t.Context(), false)
	require.ErrorContains(t, err, "could not remove unit: "+testUnit)

	assert.True(t, f.Unit(testUnit).Enabled)
}

var errSystemd = errors.Sentinel("systemd is not answering")

// deafSystemd is a systemd that takes nothing out of the boot.
type deafSystemd struct {
	*host.Fake
}

func (d deafSystemd) DisableUnit(context.Context, string) error {
	return errSystemd
}

func TestUnit_Delete_DisableFails(t *testing.T) {
	f := running(t)

	// With the unit file there, a disable that fails is a failure.
	err := NewUnit(f, deafSystemd{Fake: f}, testUnit, []byte(testUnitV1)).Delete(t.Context(), false)
	require.ErrorIs(t, err, errSystemd)
	require.ErrorContains(t, err, "could not remove unit: "+testUnit)

	assert.Equal(t, testUnitV1, readFile(t, f, testUnitPath))
}

func TestUnit_Restore_Created(t *testing.T) {
	f := newUnitHost(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":false}`, string(snapshot))

	require.NoError(t, u.Apply(t.Context()))
	require.NoError(t, u.Restore(t.Context(), snapshot))

	assertMissing(t, f, testUnitPath)
	assert.Equal(t, host.UnitState{Active: host.UnitInactive}, unitState(t, f))
}

func TestUnit_Restore_Updated(t *testing.T) {
	f := running(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV2))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, u.Apply(t.Context()))
	require.NoError(t, u.Restore(t.Context(), snapshot))

	// The app runs its old definition again, not only has the old file.
	assert.Equal(t, testUnitV1, readFile(t, f, testUnitPath))
	assert.Equal(t, host.FakeUnit{Enabled: true, Active: host.UnitActive, Started: testUnitV1, Starts: 3}, f.Unit(testUnit))
}

func TestUnit_Restore_EnablesAgain(t *testing.T) {
	f := running(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, f.DisableUnit(t.Context(), testUnit))
	require.NoError(t, u.Restore(t.Context(), snapshot))

	assert.True(t, f.Unit(testUnit).Enabled)
}

func TestUnit_Restore_StartFailed(t *testing.T) {
	f := running(t)
	require.NoError(t, f.StopUnit(t.Context(), testUnit))
	f.FailUnit(testUnit)

	u := NewUnit(f, f, testUnit, []byte(testUnitV2))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)

	require.ErrorIs(t, u.Apply(t.Context()), host.ErrUnitFailed)
	assert.Equal(t, host.UnitFailed, f.Unit(testUnit).Active)

	require.NoError(t, u.Restore(t.Context(), snapshot))

	// The unit was stopped before the apply, and is not left as failed.
	assert.Equal(t, testUnitV1, readFile(t, f, testUnitPath))
	assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitInactive}, unitState(t, f))
}

func TestUnit_Restore_StoppedAndDisabled(t *testing.T) {
	f := running(t)
	require.NoError(t, f.StopUnit(t.Context(), testUnit))
	require.NoError(t, f.DisableUnit(t.Context(), testUnit))

	u := NewUnit(f, f, testUnit, []byte(testUnitV2))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, u.Apply(t.Context()))
	require.NoError(t, u.Restore(t.Context(), snapshot))

	assert.Equal(t, testUnitV1, readFile(t, f, testUnitPath))
	assert.Equal(t, host.UnitState{Exists: true, Active: host.UnitInactive}, unitState(t, f))
}

func TestUnit_Restore_RanWithoutFile(t *testing.T) {
	f := running(t)
	require.NoError(t, f.Remove(testUnitPath))
	require.NoError(t, f.ReloadUnits(t.Context()))

	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":false,"active":true}`, string(snapshot))

	require.NoError(t, u.Apply(t.Context()))
	require.NoError(t, u.Restore(t.Context(), snapshot))

	// It ran before the apply, so undoing the apply does not stop it.
	assertMissing(t, f, testUnitPath)
	assert.Equal(t, host.UnitActive, f.Unit(testUnit).Active)
}

// An undo stops the app before it puts back what the app runs on, so a unit
// that ran without its file is stopped by the time it is restored. It starts
// again, and runs on without the file as it did.
func TestUnit_Restore_RanWithoutFile_Stopped(t *testing.T) {
	tests := []struct {
		name string
		// apply writes the unit's file before the undo, as a failed upgrade
		// does. Without it the apply failed before the unit's step, and
		// systemd still holds the unit it had before the file was deleted.
		apply bool
	}{
		{name: "file_written", apply: true},
		{name: "file_not_written"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := running(t)
			require.NoError(t, f.Remove(testUnitPath))

			u := NewUnit(f, f, testUnit, []byte(testUnitV2))

			snapshot, err := u.Snapshot(t.Context())
			require.NoError(t, err)

			if tt.apply {
				require.NoError(t, u.Apply(t.Context()))
			}

			require.NoError(t, u.Stop(t.Context()))
			require.NoError(t, u.Restore(t.Context(), snapshot))

			assertMissing(t, f, testUnitPath)
			assert.Equal(t, host.UnitActive, f.Unit(testUnit).Active)
		})
	}
}

func TestUnit_State(t *testing.T) {
	f := running(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	assert.Equal(t, "unit", u.Kind())
	assert.Equal(t, testUnit, u.ID())
	assert.Equal(t, testUnitPath, u.Path())

	attrs, err := u.Attrs()
	require.NoError(t, err)
	// State files hold this, so the shape is a contract with every later brrito.
	assert.JSONEq(t, `{"sha256":"`+u.SHA256+`"}`, string(attrs))

	loaded, err := LoadUnit(f, f, u.ID(), attrs)
	require.NoError(t, err)
	assert.Equal(t, u.SHA256, loaded.SHA256)

	// State keeps the hash and not the content, so a loaded unit can be
	// removed and never written.
	assert.EqualError(t, loaded.Apply(t.Context()), "could not write unit "+testUnit+": state keeps its hash and not its content")

	require.NoError(t, loaded.Delete(t.Context(), false))
	assertMissing(t, f, testUnitPath)

	_, err = LoadUnit(f, f, u.ID(), []byte(`{"sha256":1}`))
	assert.ErrorContains(t, err, "could not read unit from state: "+testUnit)
}

// resetFails is a systemd that cannot reset a unit.
type resetFails struct {
	*host.Fake
}

func (r resetFails) ResetFailedUnit(context.Context, string) error {
	return errors.New("could not reset failed unit")
}

// Every start comes after a reset, which clears systemd's count of starts.
// A reset that fails for a unit at rest is systemd having dropped the unit
// from memory, count and all. For any other unit it is a failure.
func TestUnit_Start_Reset(t *testing.T) {
	f := running(t)
	u := NewUnit(f, resetFails{f}, testUnit, []byte(testUnitV1))

	require.EqualError(t, u.Restart(t.Context()), "could not restart unit: "+testUnit+": could not reset failed unit")
	assert.Equal(t, 1, f.Unit(testUnit).Starts)

	require.NoError(t, f.StopUnit(t.Context(), testUnit))
	require.NoError(t, u.Apply(t.Context()))
	assert.Equal(t, host.FakeUnit{Enabled: true, Active: host.UnitActive, Started: testUnitV1, Starts: 2}, f.Unit(testUnit))

	// systemd holds a failed unit, so a reset that fails there is no unit
	// it dropped.
	f.SetUnitActive(testUnit, host.UnitFailed)
	require.EqualError(t, u.Restart(t.Context()), "could not restart unit: "+testUnit+": could not reset failed unit")
	assert.Equal(t, 2, f.Unit(testUnit).Starts)
}

// spend uses up the starts systemd allows a unit that runs, as an apply, its
// undo and the apply after it do within seconds.
func spend(t *testing.T, f *host.Fake, unit string) {
	t.Helper()

	require.NoError(t, f.ResetFailedUnit(t.Context(), unit))

	for range 5 {
		require.NoError(t, f.RestartUnit(t.Context(), unit))
	}
}

// systemd refuses the sixth start of a unit within ten seconds and leaves it
// failed. Every place that starts a unit gets past that.
func TestUnit_Start_Limit(t *testing.T) {
	packaged := func(t *testing.T) (*host.Fake, *Unit) {
		t.Helper()

		f := newPackagedHost(t, true)
		installPackage(t, f)

		return f, NewPackagedUnit(f, testPackagedUnit)
	}

	tests := []struct {
		name string
		unit string
		run  func(t *testing.T) (*host.Fake, error)
	}{
		{
			name: "apply_starts",
			unit: testUnit,
			run: func(t *testing.T) (*host.Fake, error) {
				t.Helper()

				f := running(t)
				spend(t, f, testUnit)
				require.NoError(t, f.StopUnit(t.Context(), testUnit))

				return f, NewUnit(f, f, testUnit, []byte(testUnitV1)).Apply(t.Context())
			},
		},
		{
			name: "apply_restarts",
			unit: testUnit,
			run: func(t *testing.T) (*host.Fake, error) {
				t.Helper()

				f := running(t)
				spend(t, f, testUnit)

				return f, NewUnit(f, f, testUnit, []byte(testUnitV2)).Apply(t.Context())
			},
		},
		{
			name: "restart",
			unit: testUnit,
			run: func(t *testing.T) (*host.Fake, error) {
				t.Helper()

				f := running(t)
				spend(t, f, testUnit)

				return f, NewUnit(f, f, testUnit, []byte(testUnitV1)).Restart(t.Context())
			},
		},
		{
			name: "undo",
			unit: testUnit,
			run: func(t *testing.T) (*host.Fake, error) {
				t.Helper()

				f := running(t)
				u := NewUnit(f, f, testUnit, []byte(testUnitV1))

				snapshot, err := u.Snapshot(t.Context())
				require.NoError(t, err)

				spend(t, f, testUnit)

				return f, u.Restore(t.Context(), snapshot)
			},
		},
		{
			name: "packaged_apply",
			unit: testPackagedUnit,
			run: func(t *testing.T) (*host.Fake, error) {
				t.Helper()

				f, u := packaged(t)
				spend(t, f, testPackagedUnit)
				require.NoError(t, f.StopUnit(t.Context(), testPackagedUnit))

				return f, u.Apply(t.Context())
			},
		},
		{
			name: "packaged_undo",
			unit: testPackagedUnit,
			run: func(t *testing.T) (*host.Fake, error) {
				t.Helper()

				f, u := packaged(t)

				snapshot, err := u.Snapshot(t.Context())
				require.NoError(t, err)

				spend(t, f, testPackagedUnit)
				require.NoError(t, f.StopUnit(t.Context(), testPackagedUnit))

				return f, u.Restore(t.Context(), snapshot)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := tt.run(t)
			require.NoError(t, err)
			assert.Equal(t, host.UnitActive, f.Unit(tt.unit).Active)
		})
	}

	// The machine in these tests does refuse a start that has no reset
	// before it.
	t.Run("without_a_reset", func(t *testing.T) {
		f := running(t)
		spend(t, f, testUnit)

		require.ErrorIs(t, f.RestartUnit(t.Context(), testUnit), host.ErrUnitStartLimit)
		assert.Equal(t, host.UnitFailed, f.Unit(testUnit).Active)
	})
}
