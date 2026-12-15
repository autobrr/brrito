package host

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testUnit = "brrito-autobrr.service"

func TestParseUnitState(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   UnitState
	}{
		{
			name:   "running",
			output: "LoadState=loaded\nActiveState=active\nUnitFileState=enabled\nNeedDaemonReload=no\nInvocationID=6f05e2c60cce4d1e8b17cc24a84df251\n",
			want:   UnitState{Exists: true, Enabled: true, Active: UnitActive, InvocationID: "6f05e2c60cce4d1e8b17cc24a84df251"},
		},
		{
			// The file changed and systemd still holds what it said before.
			name:   "file_changed_since_the_reload",
			output: "LoadState=loaded\nActiveState=active\nUnitFileState=enabled\nNeedDaemonReload=yes\n",
			want:   UnitState{Exists: true, Enabled: true, Active: UnitActive, NeedsReload: true},
		},
		{
			// A file systemd cannot make sense of is a file all the same.
			name:   "file_with_a_mistake",
			output: "LoadState=bad-setting\nActiveState=inactive\nUnitFileState=enabled\nNeedDaemonReload=no\n",
			want:   UnitState{Exists: true, Enabled: true, Active: UnitInactive},
		},
		{
			name:   "stopped_and_disabled",
			output: "LoadState=loaded\nActiveState=inactive\nUnitFileState=disabled\nInvocationID=\n",
			want:   UnitState{Exists: true, Active: UnitInactive},
		},
		{
			// A unit that failed keeps the run it failed on.
			name:   "failed",
			output: "LoadState=loaded\nActiveState=failed\nUnitFileState=enabled\nInvocationID=bbc6f98160934be6b02f742825219f2e\n",
			want:   UnitState{Exists: true, Enabled: true, Active: UnitFailed, InvocationID: "bbc6f98160934be6b02f742825219f2e"},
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
			// Quadlet made the unit of a container's file, which names the
			// target that wants it.
			name:   "generated_and_wanted",
			output: "WantedBy=multi-user.target\nLoadState=loaded\nActiveState=active\nUnitFileState=generated\nNeedDaemonReload=no\n",
			want:   UnitState{Exists: true, Enabled: true, Active: UnitActive},
		},
		{
			name:   "generated_and_required",
			output: "RequiredBy=multi-user.target\nWantedBy=\nLoadState=loaded\nActiveState=inactive\nUnitFileState=generated\n",
			want:   UnitState{Exists: true, Enabled: true, Active: UnitInactive},
		},
		{
			name:   "generated_and_started_by_hand",
			output: "WantedBy=\nLoadState=loaded\nActiveState=inactive\nUnitFileState=generated\nNeedDaemonReload=no\n",
			want:   UnitState{Exists: true, Active: UnitInactive},
		},
		{
			// What wants a unit says nothing of one with a file of its own.
			name:   "disabled_and_wanted",
			output: "WantedBy=other.service\nLoadState=loaded\nActiveState=inactive\nUnitFileState=disabled\n",
			want:   UnitState{Exists: true, Active: UnitInactive},
		},
		{
			// The file of a generated unit was deleted under it, and systemd
			// has reloaded since.
			name:   "generated_and_gone",
			output: "WantedBy=\nLoadState=not-found\nActiveState=active\nUnitFileState=\nNeedDaemonReload=no\n",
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

	state, err := NewLocal().UnitState(t.Context(), "brrito-no-such-unit.service")
	if err != nil {
		t.Skipf("systemd does not answer here: %v", err)
	}

	// An enable or disable anywhere on the machine, with no reload after it,
	// makes systemd say NeedDaemonReload=yes for every unit, a missing one
	// included. That is the machine's state and not the unit's, so the test
	// leaves it out.
	state.NeedsReload = false
	assert.Equal(t, UnitState{Active: UnitInactive}, state)
}

// TestLocal_Systemctl pins the commands Local runs, with a systemctl of the
// test's own as the only one in PATH. What systemd makes of them is for the
// e2e to show.
func TestLocal_Systemctl(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	failing := filepath.Join(dir, "failing")

	script := `#!/bin/sh
echo "$*" > ` + calls + `
[ -e ` + failing + ` ] && exit 3
[ "$1" = show ] && printf 'LoadState=loaded\nActiveState=active\nUnitFileState=enabled\nNeedDaemonReload=yes\n'
exit 0
`
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700))
	t.Setenv("PATH", dir)

	l := NewLocal()

	tests := []struct {
		name    string
		call    func(ctx context.Context) error
		want    string
		wantErr string
	}{
		{
			name: "state",
			call: func(ctx context.Context) error {
				state, err := l.UnitState(ctx, testUnit)
				if err == nil {
					assert.Equal(t, UnitState{Exists: true, Enabled: true, Active: UnitActive, NeedsReload: true}, state)
				}

				return err
			},
			want:    "show --property=LoadState,UnitFileState,ActiveState,NeedDaemonReload,InvocationID,WantedBy,RequiredBy " + testUnit,
			wantErr: "could not read state of unit: " + testUnit,
		},
		{
			name:    "reload",
			call:    l.ReloadUnits,
			want:    "daemon-reload",
			wantErr: "could not reload units",
		},
		{
			name:    "enable",
			call:    func(ctx context.Context) error { return l.EnableUnit(ctx, testUnit) },
			want:    "enable " + testUnit,
			wantErr: "could not enable unit: " + testUnit,
		},
		{
			name:    "disable",
			call:    func(ctx context.Context) error { return l.DisableUnit(ctx, testUnit) },
			want:    "disable " + testUnit,
			wantErr: "could not disable unit: " + testUnit,
		},
		{
			name:    "start",
			call:    func(ctx context.Context) error { return l.StartUnit(ctx, testUnit) },
			want:    "start " + testUnit,
			wantErr: "could not start unit: " + testUnit,
		},
		{
			name:    "stop",
			call:    func(ctx context.Context) error { return l.StopUnit(ctx, testUnit) },
			want:    "stop " + testUnit,
			wantErr: "could not stop unit: " + testUnit,
		},
		{
			name:    "restart",
			call:    func(ctx context.Context) error { return l.RestartUnit(ctx, testUnit) },
			want:    "restart " + testUnit,
			wantErr: "could not restart unit: " + testUnit,
		},
		{
			name:    "reload",
			call:    func(ctx context.Context) error { return l.ReloadUnit(ctx, testUnit) },
			want:    "reload " + testUnit,
			wantErr: "could not reload unit: " + testUnit,
		},
		{
			name:    "reset_failed",
			call:    func(ctx context.Context) error { return l.ResetFailedUnit(ctx, testUnit) },
			want:    "reset-failed " + testUnit,
			wantErr: "could not reset failed unit: " + testUnit,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, tt.call(t.Context()))

			got, err := os.ReadFile(calls)
			require.NoError(t, err)
			assert.Equal(t, tt.want+"\n", string(got))

			require.NoError(t, os.WriteFile(failing, nil, 0o600))
			err = tt.call(t.Context())
			require.NoError(t, os.Remove(failing))

			var exitErr *ExitError

			require.ErrorAs(t, err, &exitErr)
			assert.Equal(t, 3, exitErr.Result.ExitCode)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// run is the invocation the fake gives the nth run of a unit.
func run(n int) string {
	return fmt.Sprintf("%032x", n)
}

func fakeUnitState(t *testing.T, f *Fake) UnitState {
	t.Helper()

	state, err := f.UnitState(t.Context(), testUnit)
	require.NoError(t, err)

	return state
}

func TestFake_Units(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	assert.Equal(t, UnitState{Active: UnitInactive}, fakeUnitState(t, f))
	assert.Equal(t, FakeUnit{Active: UnitInactive}, f.Unit(testUnit))

	// Without a unit file there is nothing to enable, disable, start or stop.
	require.ErrorIs(t, f.EnableUnit(ctx, testUnit), ErrUnitNotFound)
	require.ErrorIs(t, f.DisableUnit(ctx, testUnit), ErrUnitNotFound)
	require.ErrorIs(t, f.StartUnit(ctx, testUnit), ErrUnitNotFound)
	require.ErrorIs(t, f.RestartUnit(ctx, testUnit), ErrUnitNotFound)
	require.ErrorIs(t, f.StopUnit(ctx, testUnit), ErrUnitNotFound)

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))

	// A unit file is enough to exist, and to be stopped and disabled without
	// ever having run.
	assert.Equal(t, UnitState{Exists: true, Active: UnitInactive}, fakeUnitState(t, f))
	require.NoError(t, f.StopUnit(ctx, testUnit))
	require.NoError(t, f.DisableUnit(ctx, testUnit))

	// A new unit file needs no reload.
	require.NoError(t, f.EnableUnit(ctx, testUnit))
	require.NoError(t, f.StartUnit(ctx, testUnit))

	assert.Equal(t, UnitState{Exists: true, Enabled: true, Active: UnitActive, InvocationID: run(1)}, fakeUnitState(t, f))
	assert.Equal(t, FakeUnit{Enabled: true, Active: UnitActive, Started: "v1", Starts: 1}, f.Unit(testUnit))

	// Starting a unit that runs does nothing.
	require.NoError(t, f.StartUnit(ctx, testUnit))
	assert.Equal(t, 1, f.Unit(testUnit).Starts)
	assert.Equal(t, run(1), fakeUnitState(t, f).InvocationID)

	// A changed file is not what runs until systemd reloads and the unit
	// restarts, and systemd says so until the reload.
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v2"), 0o644))
	assert.True(t, fakeUnitState(t, f).NeedsReload)

	require.NoError(t, f.RestartUnit(ctx, testUnit))
	assert.Equal(t, "v1", f.Unit(testUnit).Started)

	require.NoError(t, f.ReloadUnits(ctx))
	assert.False(t, fakeUnitState(t, f).NeedsReload)
	assert.Equal(t, "v1", f.Unit(testUnit).Started)

	require.NoError(t, f.RestartUnit(ctx, testUnit))
	assert.Equal(t, FakeUnit{Enabled: true, Active: UnitActive, Started: "v2", Starts: 3}, f.Unit(testUnit))

	// Each start is a run of its own.
	assert.Equal(t, run(3), fakeUnitState(t, f).InvocationID)

	require.NoError(t, f.StopUnit(ctx, testUnit))
	require.NoError(t, f.DisableUnit(ctx, testUnit))

	assert.Equal(t, UnitState{Exists: true, Active: UnitInactive}, fakeUnitState(t, f))

	// A unit at rest is not one that failed.
	require.ErrorIs(t, f.ResetFailedUnit(ctx, testUnit), ErrUnitNotFound)
}

func TestFake_Units_FileDeleted(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))
	require.NoError(t, f.EnableUnit(ctx, testUnit))
	require.NoError(t, f.StartUnit(ctx, testUnit))

	require.NoError(t, f.Remove(fakeUnitDir+"/"+testUnit))

	// systemd still holds the unit it loaded, and knows the file changed.
	assert.Equal(t, UnitState{Exists: true, Enabled: true, Active: UnitActive, NeedsReload: true, InvocationID: run(1)}, fakeUnitState(t, f))

	// After a reload the file is gone for systemd too, and the unit runs on.
	require.NoError(t, f.ReloadUnits(ctx))

	assert.Equal(t, UnitState{Active: UnitActive, InvocationID: run(1)}, fakeUnitState(t, f))

	// The link that starts the unit at boot is a file of its own. systemd
	// no longer reports it, and a disable without the unit file leaves it.
	assert.True(t, f.Unit(testUnit).Enabled)
	require.ErrorIs(t, f.DisableUnit(ctx, testUnit), ErrUnitNotFound)
	assert.True(t, f.Unit(testUnit).Enabled)

	require.NoError(t, f.StopUnit(ctx, testUnit))
	require.ErrorIs(t, f.StartUnit(ctx, testUnit), ErrUnitNotFound)
	require.ErrorIs(t, f.StopUnit(ctx, testUnit), ErrUnitNotFound)

	// With a file in its place again, whatever it says, the link goes.
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("[Unit]\n"), 0o644))
	assert.True(t, fakeUnitState(t, f).Enabled)
	require.NoError(t, f.DisableUnit(ctx, testUnit))
	assert.False(t, f.Unit(testUnit).Enabled)
}

func TestFake_Units_Failing(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))

	f.FailUnit(testUnit)

	require.ErrorIs(t, f.StartUnit(ctx, testUnit), ErrUnitFailed)
	assert.Equal(t, FakeUnit{Active: UnitFailed, Starts: 1}, f.Unit(testUnit))

	// A stop leaves a failed unit failed.
	require.NoError(t, f.StopUnit(ctx, testUnit))
	assert.Equal(t, UnitFailed, f.Unit(testUnit).Active)

	// It stays failed without its file too, until it is reset.
	require.NoError(t, f.Remove(fakeUnitDir+"/"+testUnit))
	require.NoError(t, f.ReloadUnits(ctx))
	assert.Equal(t, UnitState{Active: UnitFailed, InvocationID: run(1)}, fakeUnitState(t, f))

	require.NoError(t, f.ResetFailedUnit(ctx, testUnit))
	assert.Equal(t, UnitState{Active: UnitInactive}, fakeUnitState(t, f))
}

// A program that crashes over and over, as systemd shows it with the
// unit's Restart= setting: waiting to start again, then running for a moment.
func TestFake_Units_CrashLoop(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))
	require.NoError(t, f.StartUnit(ctx, testUnit))

	// Waiting to start again, the unit still names the run that crashed.
	f.SetUnitActive(testUnit, UnitActivating)
	assert.Equal(t, UnitState{Exists: true, Active: UnitActivating, InvocationID: run(1)}, fakeUnitState(t, f))

	f.SetUnitActive(testUnit, UnitActive)
	assert.Equal(t, UnitState{Exists: true, Active: UnitActive, InvocationID: run(2)}, fakeUnitState(t, f))

	// A stop ends the wait to start again.
	f.SetUnitActive(testUnit, UnitActivating)
	require.NoError(t, f.StopUnit(ctx, testUnit))
	assert.Equal(t, UnitState{Exists: true, Active: UnitInactive}, fakeUnitState(t, f))

	// A program that exits cleanly, under a unit that starts it again only
	// after a crash, leaves the unit at rest.
	f.SetUnitActive(testUnit, UnitActive)
	assert.Equal(t, run(3), fakeUnitState(t, f).InvocationID)

	f.SetUnitActive(testUnit, UnitInactive)
	assert.Equal(t, UnitState{Exists: true, Active: UnitInactive}, fakeUnitState(t, f))

	// None of it was a start of brrito's.
	assert.Equal(t, 1, f.Unit(testUnit).Starts)
}

func TestFake_Units_ResetRunning(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))

	// systemd knows a unit by its file, before anything was asked of it.
	assert.Equal(t, UnitState{Exists: true, Active: UnitInactive}, fakeUnitState(t, f))

	require.NoError(t, f.StartUnit(ctx, testUnit))

	// A reset has nothing to clear on a unit that runs, and leaves it running.
	require.NoError(t, f.ResetFailedUnit(ctx, testUnit))
	assert.Equal(t, UnitActive, f.Unit(testUnit).Active)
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
	require.ErrorIs(t, f.ResetFailedUnit(ctx, testUnit), context.Canceled)
}

func TestFake_ShipUnit(t *testing.T) {
	const unit = "nginx.service"

	tests := []struct {
		name    string
		started bool
		want    FakeUnit
	}{
		{name: "started", started: true, want: FakeUnit{Enabled: true, Active: UnitActive, Started: "# Shipped by the package nginx.\n", Starts: 1}},
		// What a policy-rc.d leaves: in the boot and not running.
		{name: "not_started", want: FakeUnit{Enabled: true, Active: UnitInactive}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFake()
			f.AddMirrorPackage("nginx", "nginx-common")
			f.ShipUnit("nginx", unit, tt.started)
			require.NoError(t, f.UpdatePackageLists(t.Context()))

			// Without the package systemd knows no such unit.
			state, err := f.UnitState(t.Context(), unit)
			require.NoError(t, err)
			assert.Equal(t, UnitState{Active: UnitInactive}, state)
			require.ErrorIs(t, f.StartUnit(t.Context(), unit), ErrUnitNotFound)
			require.ErrorIs(t, f.EnableUnit(t.Context(), unit), ErrUnitNotFound)

			require.NoError(t, f.InstallPackages(t.Context(), []string{"nginx"}))
			assert.Equal(t, tt.want, f.Unit(unit))

			state, err = f.UnitState(t.Context(), unit)
			require.NoError(t, err)
			assert.True(t, state.Exists)
			assert.False(t, state.NeedsReload)

			// The unit's file is not among the admin's.
			_, err = f.Stat("/etc/systemd/system/" + unit)
			require.ErrorIs(t, err, fs.ErrNotExist)

			// A second install of the package runs no script again.
			require.NoError(t, f.StopUnit(t.Context(), unit))
			require.NoError(t, f.InstallPackages(t.Context(), []string{"nginx"}))
			assert.Equal(t, UnitInactive, f.Unit(unit).Active)

			require.NoError(t, f.StartUnit(t.Context(), unit))

			// A removed package takes its unit along, and the link that
			// started it at boot stays behind.
			f.RemovePackage("nginx")

			state, err = f.UnitState(t.Context(), unit)
			require.NoError(t, err)
			assert.Equal(t, UnitState{Active: UnitInactive}, state)
			assert.True(t, f.Unit(unit).Enabled)
		})
	}
}

// A package that another tool installed sets its units up as well, and a
// start that fails does not fail the install.
func TestFake_ShipUnit_PutPackage(t *testing.T) {
	f := NewFake()
	f.ShipUnit("nginx", "nginx.service", true)
	f.FailUnit("nginx.service")

	f.PutPackage("nginx", false)
	assert.Equal(t, FakeUnit{Enabled: true, Active: UnitFailed, Starts: 1}, f.Unit("nginx.service"))

	// A change of its mark is no install.
	f.PutPackage("nginx", true)
	assert.Equal(t, 1, f.Unit("nginx.service").Starts)
}

// An admin's unit file wins over the package's, as /etc does over /usr/lib.
func TestFake_ShipUnit_Overridden(t *testing.T) {
	f := NewFake()
	f.ShipUnit("nginx", "nginx.service", false)
	f.PutPackage("nginx", false)

	require.NoError(t, f.MkdirAll("/etc/systemd/system", 0o755))
	require.NoError(t, f.WriteFile("/etc/systemd/system/nginx.service", []byte("[Service]\nExecStart=/opt/nginx\n"), 0o644))
	require.NoError(t, f.ReloadUnits(t.Context()))
	require.NoError(t, f.StartUnit(t.Context(), "nginx.service"))

	assert.Equal(t, "[Service]\nExecStart=/opt/nginx\n", f.Unit("nginx.service").Started)
}

// A reload is for a unit that runs, as systemctl has it.
func TestFake_ReloadUnit(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	require.ErrorIs(t, f.ReloadUnit(ctx, testUnit), ErrUnitNotFound)

	require.NoError(t, f.MkdirAll(fakeUnitDir, 0o755))
	require.NoError(t, f.WriteFile(fakeUnitDir+"/"+testUnit, []byte("v1"), 0o644))
	require.NoError(t, f.ReloadUnits(ctx))

	require.ErrorContains(t, f.ReloadUnit(ctx, testUnit), "could not reload unit: "+testUnit+": it is not active")
	assert.Zero(t, f.Unit(testUnit).Reloads)

	require.NoError(t, f.StartUnit(ctx, testUnit))
	require.NoError(t, f.ReloadUnit(ctx, testUnit))
	require.NoError(t, f.ReloadUnit(ctx, testUnit))

	// It is the same run, with its config read again.
	assert.Equal(t, FakeUnit{Active: UnitActive, Started: "v1", Starts: 1, Reloads: 2}, f.Unit(testUnit))

	canceled, cancel := context.WithCancel(ctx)
	cancel()

	require.ErrorIs(t, f.ReloadUnit(canceled, testUnit), context.Canceled)
}
