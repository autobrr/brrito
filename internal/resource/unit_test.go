package resource

import (
	"testing"

	"github.com/autobrr/bale/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testUnit     = "bale-autobrr.service"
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

	// Undoing the failed step leaves no trace of the unit.
	require.NoError(t, u.Restore(t.Context(), snapshot))

	assertMissing(t, f, testUnitPath)
	assert.Equal(t, host.UnitState{Active: host.UnitInactive}, unitState(t, f))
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

func TestUnit_Delete(t *testing.T) {
	f := running(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	require.NoError(t, u.Delete(t.Context(), false))

	assertMissing(t, f, testUnitPath)
	assert.Equal(t, host.UnitState{Active: host.UnitInactive}, unitState(t, f))

	// Nothing there is nothing to do.
	require.NoError(t, u.Delete(t.Context(), false))
}

func TestUnit_Delete_FileDeleted(t *testing.T) {
	f := running(t)

	// Someone deleted the unit file and the app runs on.
	require.NoError(t, f.Remove(testUnitPath))
	require.NoError(t, f.ReloadUnits(t.Context()))

	require.NoError(t, NewUnit(f, f, testUnit, []byte(testUnitV1)).Delete(t.Context(), false))

	assert.Equal(t, host.UnitState{Active: host.UnitInactive}, unitState(t, f))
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

func TestUnit_State(t *testing.T) {
	f := running(t)
	u := NewUnit(f, f, testUnit, []byte(testUnitV1))

	assert.Equal(t, "unit", u.Kind())
	assert.Equal(t, testUnit, u.ID())
	assert.Equal(t, testUnitPath, u.Path())

	attrs, err := u.Attrs()
	require.NoError(t, err)
	// State files hold this, so the shape is a contract with every later bale.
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
