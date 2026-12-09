package host

import (
	"bytes"
	"context"
	"maps"
	"path"
	"slices"

	"github.com/autobrr/bale/pkg/errors"
)

// fakeUnitDir is the one place the fake systemd looks for unit files.
const fakeUnitDir = "/etc/systemd/system"

// ErrUnitFailed is what starting a unit fails with after FailUnit.
var ErrUnitFailed = errors.Sentinel("unit failed to start")

// fakeUnit is a unit as the fake systemd holds it in memory.
type fakeUnit struct {
	// loaded is the unit file as systemd read it last, which is not what
	// the file says once it changed and nothing reloaded.
	loaded []byte
	// enabled is the link that starts the unit at boot. It is a file of its
	// own, so it stays when the unit file is deleted.
	enabled bool
	active  string
	started []byte
	starts  int
	failing bool
}

// FakeUnit is what a test can see of a unit.
type FakeUnit struct {
	// Enabled says the link that starts the unit at boot is there. It can be
	// there without the unit file, where UnitState no longer reports it.
	Enabled bool
	Active  string
	// Started is the unit file the unit was last started with. It shows a
	// start that ran a stale definition because nothing reloaded.
	Started string
	// Starts counts the times the unit was started or restarted.
	Starts int
}

// Unit returns what the fake systemd holds of a unit.
func (f *Fake) Unit(name string) FakeUnit {
	f.m.Lock()
	defer f.m.Unlock()

	u := f.units[name]
	if u == nil {
		return FakeUnit{Active: UnitInactive}
	}

	return FakeUnit{
		Enabled: u.enabled,
		Active:  u.active,
		Started: string(u.started),
		Starts:  u.starts,
	}
}

// FailUnit makes every later start of the unit fail and leave it failed, as
// a program does that exits at once.
func (f *Fake) FailUnit(name string) {
	f.m.Lock()
	defer f.m.Unlock()

	f.unit(name).failing = true
}

func (f *Fake) unit(name string) *fakeUnit {
	u := f.units[name]
	if u == nil {
		u = &fakeUnit{active: UnitInactive}
		f.units[name] = u
	}

	return u
}

// unitFile returns the content of a unit's file, and false when it has none.
func (f *Fake) unitFile(name string) ([]byte, bool) {
	at, err := f.existing(path.Join(fakeUnitDir, name), true)
	if err != nil || at.node.isDir() {
		return nil, false
	}

	return at.node.data, true
}

// load returns the unit with a definition, reading its file when systemd
// has none in memory yet. A new unit needs no reload, and a changed one does.
func (f *Fake) load(name string) (*fakeUnit, error) {
	u := f.unit(name)
	if u.loaded != nil {
		return u, nil
	}

	data, ok := f.unitFile(name)
	if !ok {
		return nil, ErrUnitNotFound
	}

	u.loaded = bytes.Clone(data)

	return u, nil
}

func (f *Fake) UnitState(ctx context.Context, name string) (UnitState, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return UnitState{}, errors.Wrap(err, "could not read state of unit: %s", name)
	}

	data, exists := f.unitFile(name)

	u := f.units[name]
	if u == nil {
		return UnitState{Exists: exists, Active: UnitInactive}, nil
	}

	// systemd answers from the definition it holds, for as long as it has one.
	known := exists || u.loaded != nil

	return UnitState{
		Exists:      known,
		Enabled:     u.enabled && known,
		Active:      u.active,
		NeedsReload: u.loaded != nil && (!exists || !bytes.Equal(u.loaded, data)),
	}, nil
}

func (f *Fake) ReloadUnits(ctx context.Context) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not reload units")
	}

	for _, name := range slices.Sorted(maps.Keys(f.units)) {
		u := f.units[name]

		data, ok := f.unitFile(name)
		if !ok {
			// A unit without a file is gone, unless it still runs. The link
			// that starts it at boot stays, and leads nowhere.
			u.loaded = nil

			continue
		}

		u.loaded = bytes.Clone(data)
	}

	return nil
}

func (f *Fake) EnableUnit(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not enable unit: %s", name)
	}

	// systemctl reads the unit file to find what to link, so it needs one.
	if _, ok := f.unitFile(name); !ok {
		return errors.Wrap(ErrUnitNotFound, "could not enable unit: %s", name)
	}

	f.unit(name).enabled = true

	return nil
}

func (f *Fake) DisableUnit(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not disable unit: %s", name)
	}

	u := f.units[name]

	// Without the unit file systemctl takes away the links it finds, and
	// fails when it finds none.
	if _, ok := f.unitFile(name); !ok && (u == nil || !u.enabled) {
		return errors.Wrap(ErrUnitNotFound, "could not disable unit: %s", name)
	}

	if u != nil {
		u.enabled = false
	}

	return nil
}

func (f *Fake) StartUnit(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not start unit: %s", name)
	}

	if u := f.units[name]; u != nil && u.active == UnitActive {
		return nil
	}

	return f.start(name, "could not start unit: %s")
}

func (f *Fake) RestartUnit(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not restart unit: %s", name)
	}

	return f.start(name, "could not restart unit: %s")
}

func (f *Fake) start(name, msg string) error {
	u, err := f.load(name)
	if err != nil {
		return errors.Wrap(err, msg, name)
	}

	u.starts++

	if u.failing {
		u.active = UnitFailed

		return errors.Wrap(ErrUnitFailed, msg, name)
	}

	u.active = UnitActive
	u.started = u.loaded

	return nil
}

func (f *Fake) StopUnit(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not stop unit: %s", name)
	}

	u := f.units[name]

	// systemd stops what it has a file for, and what it still holds of a
	// unit whose file is gone.
	if _, ok := f.unitFile(name); !ok && (u == nil || (u.loaded == nil && u.active == UnitInactive)) {
		return errors.Wrap(ErrUnitNotFound, "could not stop unit: %s", name)
	}

	// A unit that failed stays failed.
	if u != nil && u.active == UnitActive {
		u.active = UnitInactive
	}

	return nil
}

func (f *Fake) ResetFailedUnit(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not reset failed unit: %s", name)
	}

	// systemd drops a unit that is at rest from memory, and then has
	// nothing to reset.
	u := f.units[name]
	if u == nil || u.active == UnitInactive {
		return errors.Wrap(ErrUnitNotFound, "could not reset failed unit: %s", name)
	}

	if u.active == UnitFailed {
		u.active = UnitInactive
	}

	return nil
}
