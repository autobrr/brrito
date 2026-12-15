package host

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"

	"github.com/autobrr/brrito/pkg/errors"
)

// fakeUnitDir is the one place the fake systemd looks for unit files.
const fakeUnitDir = "/etc/systemd/system"

// ErrUnitFailed is what starting a unit fails with after FailUnit.
var ErrUnitFailed = errors.Sentinel("unit failed to start")

// ErrUnitStartLimit is what a start fails with once the unit was started
// fakeStartLimit times since its last reset.
var ErrUnitStartLimit = errors.Sentinel("start of the unit was attempted too often")

// fakeStartLimit is how many starts systemd allows a unit in ten seconds.
// The fake has no clock, and its ten seconds never pass: every start since
// the last reset counts. Code that starts a unit without a reset first then
// fails here on the sixth, as it does on a machine when they come fast.
const fakeStartLimit = 5

// ErrUnitGenerated is what enabling a unit fails with when a generator made
// it.
var ErrUnitGenerated = errors.Sentinel("unit is transient or generated")

// fakeUnit is a unit as the fake systemd holds it in memory.
type fakeUnit struct {
	// loaded is the unit file as systemd read it last, which is not what
	// the file says once it changed and nothing reloaded.
	loaded []byte
	// enabled is the link that starts the unit at boot. It is a file of its
	// own, so it stays when the unit file is deleted.
	enabled bool
	active  string
	// invocation names the unit's current run, or its last one when it
	// failed.
	invocation string
	started    []byte
	starts     int
	// recent counts the starts systemd holds against its limit.
	recent  int
	reloads int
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
	// Reloads counts the times the unit was told to read its config again.
	Reloads int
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
		Reloads: u.reloads,
	}
}

// FailUnit makes every later start of the unit fail and leave it failed, as
// a program does that exits at once.
func (f *Fake) FailUnit(name string) {
	f.m.Lock()
	defer f.m.Unlock()

	f.unit(name).failing = true
}

// SetUnitActive puts a unit into a state the way systemd does by itself, as
// when the program exits or crashes and the unit's Restart= starts it again.
// A unit that becomes active is on a run of its own, and one at rest has
// none.
func (f *Fake) SetUnitActive(name, active string) {
	f.m.Lock()
	defer f.m.Unlock()

	u := f.unit(name)
	u.active = active

	switch active {
	case UnitActive:
		f.run(u)
	case UnitInactive:
		u.invocation = ""
	}
}

// run starts a new run of the unit.
func (f *Fake) run(u *fakeUnit) {
	f.runs++
	u.invocation = fmt.Sprintf("%032x", f.runs)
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
// A file the admin put in fakeUnitDir wins over the one a generator made or
// a package ships, as /etc does over /run and /usr/lib.
func (f *Fake) unitFile(name string) ([]byte, bool) {
	at, err := f.existing(path.Join(fakeUnitDir, name), true)
	if err == nil && !at.node.isDir() {
		return at.node.data, true
	}

	if data, ok := f.generated[name]; ok {
		return data, true
	}

	if unit, ok := f.shipped[name]; ok && f.packages[unit.pkg] != nil {
		return []byte("# Shipped by the package " + unit.pkg + ".\n"), true
	}

	return nil, false
}

// shippedUnit is a unit that comes with a package.
type shippedUnit struct {
	pkg     string
	started bool
}

// ShipUnit makes a package ship a unit. While the package is installed the
// unit has a file, outside fakeUnitDir, where no file of the fake's shows
// it. An install of the package has the unit start at boot, as the scripts
// of a Debian package do. started says whether they start it as well, which
// a machine's policy-rc.d can forbid, and does in a container image.
func (f *Fake) ShipUnit(pkg, unit string, started bool) {
	f.m.Lock()
	defer f.m.Unlock()

	f.shipped[unit] = shippedUnit{pkg: pkg, started: started}
}

// installUnits does what the scripts of a package do with its units once it
// is installed.
func (f *Fake) installUnits(pkg string) {
	for _, name := range slices.Sorted(maps.Keys(f.shipped)) {
		unit := f.shipped[name]
		if unit.pkg != pkg {
			continue
		}

		f.unit(name).enabled = true

		// A start that fails does not fail the install, as with nginx's
		// package when port 80 is taken. The install of a real package can
		// fail on its start too, as nginx's does on a config it refuses,
		// and the Fake has no such case.
		if unit.started {
			_ = f.start(name, "could not start unit: %s")
		}
	}
}

// removeUnits stops the units of a package that is removed. Their files go
// with the package, and the links that start them at boot stay until a
// purge.
func (f *Fake) removeUnits(pkg string) {
	for name, unit := range f.shipped {
		u := f.units[name]
		if unit.pkg != pkg || u == nil {
			continue
		}

		u.active = UnitInactive
		u.invocation = ""
		u.loaded = nil
	}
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
	enabled := u.enabled

	// A generated unit is as old as the file it was made of. A change to
	// that file, or its removal, shows before the reload that acts on it.
	// The unit starts at boot when the file says which target wants it.
	if f.isGenerated(name) {
		data, exists = f.quadletSource(name)
		enabled = parseQuadlet(name, u.loaded).wanted
	}

	return UnitState{
		Exists:       known,
		Enabled:      enabled && known,
		Active:       u.active,
		NeedsReload:  u.loaded != nil && (!exists || !bytes.Equal(u.loaded, data)),
		InvocationID: u.invocation,
	}, nil
}

// isGenerated reports whether systemd holds a unit a generator made, and no
// file of the admin's in its place.
func (f *Fake) isGenerated(name string) bool {
	if at, err := f.existing(path.Join(fakeUnitDir, name), true); err == nil && !at.node.isDir() {
		return false
	}

	_, ok := f.generated[name]

	return ok
}

func (f *Fake) ReloadUnits(ctx context.Context) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not reload units")
	}

	f.generate()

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

	// And it links no unit a generator made, which the next reload may not
	// make again.
	if f.isGenerated(name) {
		return errors.Wrap(ErrUnitGenerated, "could not enable unit: %s", name)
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

	// systemctl finds the links of a unit by its file. Without one some
	// systemd take them away all the same, and the fake is the kind that
	// refuses.
	if _, ok := f.unitFile(name); !ok {
		return errors.Wrap(ErrUnitNotFound, "could not disable unit: %s", name)
	}

	// A generated unit has no link to take away, which is no error.
	if f.isGenerated(name) {
		return nil
	}

	f.unit(name).enabled = false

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

// ReloadUnit counts a reload of a unit that runs. systemd refuses to reload
// one that does not.
func (f *Fake) ReloadUnit(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not reload unit: %s", name)
	}

	u, err := f.load(name)
	if err != nil {
		return errors.Wrap(err, "could not reload unit: %s", name)
	}

	if u.active != UnitActive {
		return errors.New("could not reload unit: %s: it is not active", name)
	}

	u.reloads++

	return nil
}

func (f *Fake) start(name, msg string) error {
	u, err := f.load(name)
	if err != nil {
		return errors.Wrap(err, msg, name)
	}

	// systemd refuses the start. A unit it stopped for a restart stays down.
	if u.recent >= fakeStartLimit {
		u.active = UnitFailed

		return errors.Wrap(ErrUnitStartLimit, msg, name)
	}

	u.recent++
	u.starts++
	f.run(u)

	failed := u.failing

	if !failed && f.isGenerated(name) {
		failed = f.startContainer(u.loaded) != nil
	}

	if failed {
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

	// A unit that failed stays failed. One that waits to start again after a
	// crash stops waiting.
	if u != nil && u.active != UnitFailed {
		u.active = UnitInactive
		u.invocation = ""

		// A unit at rest that nothing wants goes from systemd's memory,
		// and the count of its starts with it.
		if !f.held(name, u) {
			u.recent = 0
		}
	}

	return nil
}

// held reports whether systemd keeps a unit in memory while it rests, which
// it does for one a target wants at boot, as long as the unit has a file.
func (f *Fake) held(name string, u *fakeUnit) bool {
	if _, ok := f.unitFile(name); !ok {
		return false
	}

	if f.isGenerated(name) {
		return parseQuadlet(name, u.loaded).wanted
	}

	return u.enabled
}

func (f *Fake) ResetFailedUnit(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not reset failed unit: %s", name)
	}

	// systemd drops a unit at rest that nothing wants from memory, and then
	// has nothing to reset.
	u := f.units[name]
	if u == nil || (u.active == UnitInactive && !f.held(name, u)) {
		return errors.Wrap(ErrUnitNotFound, "could not reset failed unit: %s", name)
	}

	u.recent = 0

	if u.active == UnitFailed {
		u.active = UnitInactive
		u.invocation = ""
	}

	return nil
}
