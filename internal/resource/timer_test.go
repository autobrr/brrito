package resource

import (
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testTimer            = "brrito-renew.timer"
	testTimerPath        = "/etc/systemd/system/brrito-renew.timer"
	testTimerService     = "brrito-renew.service"
	testTimerServicePath = "/etc/systemd/system/brrito-renew.service"
	testTimerStamp       = "/var/lib/systemd/timers/stamp-brrito-renew.timer"

	testTimerUnit      = "[Timer]\nOnCalendar=daily\nPersistent=true\n\n[Install]\nWantedBy=timers.target\n"
	testTimerServiceV1 = "[Service]\nType=oneshot\nExecStart=/usr/local/bin/brrito renew\n"
	testTimerServiceV2 = "[Service]\nType=oneshot\nExecStart=/usr/bin/brrito renew\n"
)

var _ resource = (*Timer)(nil)

func newTimer(f *host.Fake, service string) *Timer {
	return NewTimer(f, f, testTimer, []byte(testTimerUnit), []byte(service))
}

func TestTimer(t *testing.T) {
	f := newUnitHost(t)
	timer := newTimer(f, testTimerServiceV1)

	assert.Equal(t, KindTimer, timer.Kind())
	assert.Equal(t, testTimer, timer.ID())
	assert.False(t, timer.Stays(false))

	change, err := timer.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	// The timer runs and comes back at boot. Its service is there for it
	// to start, and runs at no other time.
	require.NoError(t, timer.Apply(t.Context()))
	assert.Equal(t, testTimerUnit, readFile(t, f, testTimerPath))
	assert.Equal(t, testTimerServiceV1, readFile(t, f, testTimerServicePath))
	assertPath(t, f, testTimerServicePath, 0o644, Owner{})
	assert.Equal(t, host.FakeUnit{Enabled: true, Active: host.UnitActive, Started: testTimerUnit, Starts: 1}, f.Unit(testTimer))
	assert.Equal(t, host.FakeUnit{Active: host.UnitInactive}, f.Unit(testTimerService))

	change, err = timer.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, timer.Apply(t.Context()))
	assert.Equal(t, 1, f.Unit(testTimer).Starts)

	// State keeps both, and a timer built from it finds nothing to do and
	// can be removed.
	attrs, err := timer.Attrs()
	require.NoError(t, err)

	loaded, err := LoadTimer(f, f, testTimer, attrs)
	require.NoError(t, err)

	change, err = loaded.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// systemd noted when the timer last ran, in a file it leaves behind.
	require.NoError(t, f.MkdirAll("/var/lib/systemd/timers", 0o755))
	require.NoError(t, f.WriteFile(testTimerStamp, nil, 0o644))

	require.NoError(t, loaded.Delete(t.Context(), false))
	assertMissing(t, f, testTimerPath)
	assertMissing(t, f, testTimerServicePath)
	assertMissing(t, f, testTimerStamp)
	assert.False(t, f.Unit(testTimer).Enabled)
	assert.Equal(t, host.UnitInactive, f.Unit(testTimer).Active)

	// A timer that never ran has left no such file.
	require.NoError(t, timer.Apply(t.Context()))
	require.NoError(t, timer.Delete(t.Context(), true))
	assertMissing(t, f, testTimerPath)
}

func TestTimer_Diff(t *testing.T) {
	f := newUnitHost(t)

	require.NoError(t, newTimer(f, testTimerServiceV1).Apply(t.Context()))

	// A service that changed is the service's difference, and the timer
	// that starts it keeps running.
	timer := newTimer(f, testTimerServiceV2)

	change, err := timer.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ActionUpdate, change.Action)
	require.Len(t, change.Differences, 1)
	assert.Equal(t, "service sha256", change.Differences[0].Field)

	require.NoError(t, timer.Apply(t.Context()))
	assert.Equal(t, testTimerServiceV2, readFile(t, f, testTimerServicePath))
	assert.Equal(t, 1, f.Unit(testTimer).Starts)

	// systemd has read the service again, so the timer's next start of it
	// runs the new one.
	require.NoError(t, f.StartUnit(t.Context(), testTimerService))
	assert.Equal(t, testTimerServiceV2, f.Unit(testTimerService).Started)
	require.NoError(t, f.StopUnit(t.Context(), testTimerService))

	// Each half that goes missing is named.
	require.NoError(t, f.Remove(testTimerServicePath))

	change, err = timer.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionUpdate, Differences: []Difference{{Field: "service", Have: "missing", Want: "present"}}}, change)

	require.NoError(t, timer.Apply(t.Context()))

	require.NoError(t, f.StopUnit(t.Context(), testTimer))
	require.NoError(t, f.Remove(testTimerPath))

	change, err = timer.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ActionUpdate, change.Action)
	assert.Contains(t, change.Differences, Difference{Field: "timer", Have: "missing", Want: "present"})

	require.NoError(t, timer.Apply(t.Context()))

	change, err = timer.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
}

func TestTimer_Restore(t *testing.T) {
	f := newUnitHost(t)
	timer := newTimer(f, testTimerServiceV1)

	snapshot, err := timer.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, timer.Apply(t.Context()))

	// systemd notes the first start of the timer in a file of its own.
	require.NoError(t, f.MkdirAll("/var/lib/systemd/timers", 0o755))
	require.NoError(t, f.WriteFile(testTimerStamp, nil, 0o644))

	require.NoError(t, timer.Restore(t.Context(), snapshot))

	assertMissing(t, f, testTimerPath)
	assertMissing(t, f, testTimerServicePath)
	assertMissing(t, f, testTimerStamp)
	assert.False(t, f.Unit(testTimer).Enabled)

	// One that changed gets its service back as it was.
	require.NoError(t, timer.Apply(t.Context()))

	next := newTimer(f, testTimerServiceV2)

	snapshot, err = next.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, f.WriteFile(testTimerStamp, nil, 0o644))

	require.NoError(t, next.Apply(t.Context()))
	require.NoError(t, next.Restore(t.Context(), snapshot))
	assert.Equal(t, testTimerServiceV1, readFile(t, f, testTimerServicePath))
	assertPath(t, f, testTimerStamp, 0o644, Owner{})
	assert.True(t, f.Unit(testTimer).Enabled)
	assert.Equal(t, host.UnitActive, f.Unit(testTimer).Active)
}
