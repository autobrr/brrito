package host

import (
	"context"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testUnit = "bale-autobrr.service"

func TestParseUnitState(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   UnitState
	}{
		{
			name:   "running",
			output: "LoadState=loaded\nActiveState=active\nUnitFileState=enabled\n",
			want:   UnitState{Exists: true, Enabled: true, Active: UnitActive},
		},
		{
			name:   "stopped_and_disabled",
			output: "LoadState=loaded\nActiveState=inactive\nUnitFileState=disabled\n",
			want:   UnitState{Exists: true, Active: UnitInactive},
		},
		{
			name:   "failed",
			output: "LoadState=loaded\nActiveState=failed\nUnitFileState=enabled\n",
			want:   UnitState{Exists: true, Enabled: true, Active: UnitFailed},
		},
		{
			name:   "not_found",
			output: "LoadState=not-found\nActiveState=inactive\nUnitFileState=\n",
			want:   UnitState{Active: UnitInactive},
		},
		{
			// The file was deleted under a running unit.
			name:   "not_found_but_running",
			output: "LoadState=not-found\nActiveState=active\nUnitFileState=\n",
			want:   UnitState{Active: UnitActive},
		},
		{
			// A unit only another unit pulls in is not enabled by itself.
			name:   "static",
			output: "LoadState=loaded\nActiveState=inactive\nUnitFileState=static\n",
			want:   UnitState{Exists: true, Active: UnitInactive},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, parseUnitState(tt.output))
		})
	}
}

func TestLocal_UnitState_NotFound(t *testing.T) {
	// Asking needs no root. It needs a systemd, which a build container lacks.
	if _, err := exec.LookPath("systemctl"); err != nil {
		t.Skip("no systemctl here")
	}

	state, err := NewLocal().UnitState(t.Context(), "bale-no-such-unit.service")
	if err != nil {
		t.Skipf("systemd does not answer here: %v", err)
	}

	assert.Equal(t, UnitState{Active: UnitInactive}, state)
}

func TestFake_Units(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	state, err := f.UnitState(ctx, testUnit)
	require.NoError(t, err)
	assert.Equal(t, UnitState{Active: UnitInactive}, state)

	// Without a unit file there is nothing to enable, start or stop.
	require.ErrorIs(t, f.EnableUnit(ctx, testUnit), ErrUnitNotFound)
	require.ErrorIs(t, f.StartUnit(ctx, testUnit), ErrUnitNotFound)
	require.ErrorIs(t, f.RestartUnit(ctx, testUnit), ErrUnitNotFound)
	require.ErrorIs(t, f.StopUnit(ctx, testUnit), ErrUnitNotFound)

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))

	// A new unit file needs no reload.
	require.NoError(t, f.EnableUnit(ctx, testUnit))
	require.NoError(t, f.StartUnit(ctx, testUnit))

	state, err = f.UnitState(ctx, testUnit)
	require.NoError(t, err)
	assert.Equal(t, UnitState{Exists: true, Enabled: true, Active: UnitActive}, state)
	assert.Equal(t, FakeUnit{Enabled: true, Active: UnitActive, Started: "v1", Starts: 1}, f.Unit(testUnit))

	// Starting a unit that runs does nothing.
	require.NoError(t, f.StartUnit(ctx, testUnit))
	assert.Equal(t, 1, f.Unit(testUnit).Starts)

	// A changed file is not what runs until systemd reloads and the unit restarts.
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v2"), 0o644))
	require.NoError(t, f.RestartUnit(ctx, testUnit))
	assert.Equal(t, "v1", f.Unit(testUnit).Started)

	require.NoError(t, f.ReloadUnits(ctx))
	assert.Equal(t, "v1", f.Unit(testUnit).Started)

	require.NoError(t, f.RestartUnit(ctx, testUnit))
	assert.Equal(t, FakeUnit{Enabled: true, Active: UnitActive, Started: "v2", Starts: 3}, f.Unit(testUnit))

	require.NoError(t, f.StopUnit(ctx, testUnit))
	require.NoError(t, f.DisableUnit(ctx, testUnit))

	state, err = f.UnitState(ctx, testUnit)
	require.NoError(t, err)
	assert.Equal(t, UnitState{Exists: true, Active: UnitInactive}, state)
}

func TestFake_Units_FileDeleted(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))
	require.NoError(t, f.EnableUnit(ctx, testUnit))
	require.NoError(t, f.StartUnit(ctx, testUnit))

	require.NoError(t, f.Remove(fakeUnitDir+"/"+testUnit))

	// systemd still holds the unit it loaded.
	state, err := f.UnitState(ctx, testUnit)
	require.NoError(t, err)
	assert.Equal(t, UnitState{Exists: true, Enabled: true, Active: UnitActive}, state)

	// After a reload the file is gone for systemd too, and the unit runs on.
	require.NoError(t, f.ReloadUnits(ctx))

	state, err = f.UnitState(ctx, testUnit)
	require.NoError(t, err)
	assert.Equal(t, UnitState{Active: UnitActive}, state)

	require.ErrorIs(t, f.DisableUnit(ctx, testUnit), ErrUnitNotFound)
	require.NoError(t, f.StopUnit(ctx, testUnit))
	require.ErrorIs(t, f.StartUnit(ctx, testUnit), ErrUnitNotFound)
}

func TestFake_Units_Failing(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))

	f.FailUnit(testUnit)

	require.ErrorIs(t, f.StartUnit(ctx, testUnit), ErrUnitFailed)
	assert.Equal(t, FakeUnit{Active: UnitFailed, Starts: 1}, f.Unit(testUnit))

	// A failed unit can be stopped, which is how it is cleaned up.
	require.NoError(t, f.StopUnit(ctx, testUnit))
	assert.Equal(t, UnitInactive, f.Unit(testUnit).Active)
}

func TestFake_Units_Canceled(t *testing.T) {
	f := NewFake()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := f.UnitState(ctx, testUnit)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, f.ReloadUnits(ctx), context.Canceled)
	require.ErrorIs(t, f.EnableUnit(ctx, testUnit), context.Canceled)
	require.ErrorIs(t, f.DisableUnit(ctx, testUnit), context.Canceled)
	require.ErrorIs(t, f.StartUnit(ctx, testUnit), context.Canceled)
	require.ErrorIs(t, f.RestartUnit(ctx, testUnit), context.Canceled)
	require.ErrorIs(t, f.StopUnit(ctx, testUnit), context.Canceled)
}
