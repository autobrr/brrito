package resource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"
	"strconv"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	KindUnit = "unit"

	// unitDir holds the units a machine's admin adds, which is what brrito is
	// here. Packages put theirs elsewhere.
	unitDir = "/etc/systemd/system"

	unitMode fs.FileMode = 0o644

	// unitStandIn is the unit file a remove writes when the unit has none.
	// It must not be empty, which systemd reads as a masked unit.
	unitStandIn = "# Written by brrito for the moment it takes to remove this unit.\n[Unit]\n"
)

type unitFiles interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	Remove(name string) error
}

type systemd interface {
	UnitState(ctx context.Context, name string) (host.UnitState, error)
	ReloadUnits(ctx context.Context) error
	EnableUnit(ctx context.Context, name string) error
	DisableUnit(ctx context.Context, name string) error
	StartUnit(ctx context.Context, name string) error
	StopUnit(ctx context.Context, name string) error
	RestartUnit(ctx context.Context, name string) error
	ResetFailedUnit(ctx context.Context, name string) error
}

// Unit is the systemd service an instance runs as: its unit file, started at
// boot and running now.
type Unit struct {
	// Name is the unit's full name, such as brrito-autobrr.service.
	Name string `json:"-"`
	// SHA256 is the hash of the unit file brrito writes. A packaged unit has
	// none.
	SHA256 string `json:"sha256,omitzero"`
	// Packaged marks a unit that a package ships, such as nginx.service.
	// brrito has it start at boot and keeps it running. Its file is the
	// package's, and brrito never writes, changes or removes it.
	Packaged bool `json:"packaged,omitzero"`
	// Quadlet marks the unit of a container. Its file is a Quadlet file,
	// which Podman's generator makes the unit of when systemd reloads.
	Quadlet bool `json:"quadlet,omitzero"`

	content []byte
	// recorded marks a unit built from state, which keeps the hash and not
	// the content. It can be deleted and restored, and not written.
	recorded bool
	files    unitFiles
	systemd  systemd
	// generator says what Quadlet refuses of a file, and dirs makes the
	// directory of one. A unit built from state has neither: it is never
	// written anew, and a file it puts back was in that directory before.
	generator quadlet
	dirs      quadletDirs
}

func NewUnit(files unitFiles, manager systemd, name string, content []byte) *Unit {
	sum := sha256.Sum256(content)

	return &Unit{
		Name:    name,
		SHA256:  hex.EncodeToString(sum[:]),
		content: content,
		files:   files,
		systemd: manager,
	}
}

// LoadUnit builds a unit from what state keeps of it.
func LoadUnit(files unitFiles, manager systemd, id string, attrs jsontext.Value) (*Unit, error) {
	u := &Unit{Name: id, recorded: true, files: files, systemd: manager}

	if err := json.Unmarshal(attrs, u); err != nil {
		return nil, errors.Wrap(err, "could not read unit from state: %s", id)
	}

	return u, nil
}

func (u *Unit) Kind() string {
	return KindUnit
}

func (u *Unit) ID() string {
	return u.Name
}

// Path is where the unit's file is.
func (u *Unit) Path() string {
	if u.Quadlet {
		return QuadletPath(u.Name)
	}

	return filepath.Join(unitDir, u.Name)
}

func (u *Unit) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(u)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode unit: %s", u.Name)
	}

	return attrs, nil
}

func (u *Unit) Diff(ctx context.Context) (Change, error) {
	if u.Packaged {
		return u.diffPackaged(ctx)
	}

	data, err := u.files.ReadFile(u.Path())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Change{Action: ActionCreate}, nil
		}

		return Change{}, errors.Wrap(err, "could not check unit: %s", u.Name)
	}

	var differences []Difference

	sum := sha256.Sum256(data)
	if have := hex.EncodeToString(sum[:]); have != u.SHA256 {
		differences = append(differences, Difference{Field: "sha256", Have: have, Want: u.SHA256})
	}

	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return Change{}, errors.Wrap(err, "could not check unit: %s", u.Name)
	}

	if !state.Enabled && !u.Quadlet {
		differences = append(differences, Difference{Field: "enabled", Have: strconv.FormatBool(state.Enabled), Want: "true"})
	}

	// The file can be right while systemd holds what an older one said. A
	// brrito that was killed between the write and the reload leaves that.
	// A container's file is no unit at all until the reload.
	if state.NeedsReload || (u.Quadlet && !state.Exists) {
		differences = append(differences, Difference{Field: "loaded", Have: "false", Want: "true"})
	}

	if state.Active != host.UnitActive {
		differences = append(differences, Difference{Field: "active", Have: state.Active, Want: host.UnitActive})
	}

	return update(differences), nil
}

func (u *Unit) Apply(ctx context.Context) error {
	if u.Packaged {
		return u.applyPackaged(ctx)
	}

	if u.recorded {
		return errors.New("could not write unit %s: state keeps its hash and not its content", u.Name)
	}

	change, err := u.Diff(ctx)
	if err != nil {
		return err
	}

	if change.Action == ActionNone {
		return nil
	}

	loaded, err := u.load(ctx, change)
	if err != nil {
		return err
	}

	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, "could not check unit: %s", u.Name)
	}

	if u.Quadlet && !state.Exists {
		return u.refused(ctx)
	}

	if !state.Enabled && !u.Quadlet {
		if err := u.systemd.EnableUnit(ctx, u.Name); err != nil {
			return errors.Wrap(err, "could not apply unit: %s", u.Name)
		}
	}

	return u.run(ctx, state.Active == host.UnitActive && loaded)
}

// load puts the unit file in place when it is missing or differs, and has
// systemd read it. It reports whether systemd now holds a new definition.
func (u *Unit) load(ctx context.Context, change Change) (bool, error) {
	write := change.Action == ActionCreate
	reload := false

	for _, difference := range change.Differences {
		switch difference.Field {
		case "sha256":
			write = true
		case "loaded":
			reload = true
		}
	}

	if !write && !reload {
		return false, nil
	}

	if write {
		if err := u.check(ctx); err != nil {
			return false, err
		}
	}

	if u.Quadlet {
		if err := u.blocked(ctx); err != nil {
			return false, err
		}
	}

	if write {
		if err := u.write(u.content); err != nil {
			return false, errors.Wrap(err, "could not write unit: %s", u.Name)
		}
	}

	// Until systemd reads the file again it would start the unit it knew.
	if err := u.systemd.ReloadUnits(ctx); err != nil {
		return false, errors.Wrap(err, "could not load unit: %s", u.Name)
	}

	return true, nil
}

// run leaves the unit running. A unit that runs what an older file said has
// to restart, and starting one that runs does nothing.
func (u *Unit) run(ctx context.Context, restart bool) error {
	if restart {
		return u.Restart(ctx)
	}

	if err := u.start(ctx, false); err != nil {
		return errors.Wrap(err, "could not apply unit: %s", u.Name)
	}

	return nil
}

// Restart makes the app pick up what changed around it, such as its config
// or the artifact it runs.
func (u *Unit) Restart(ctx context.Context) error {
	if err := u.start(ctx, true); err != nil {
		return errors.Wrap(err, "could not restart unit: %s", u.Name)
	}

	return nil
}

// start starts the unit, or restarts it, however often it was started
// before.
//
// systemd counts the starts of a unit, the ones asked for by hand too. It
// refuses the sixth within ten seconds and leaves the unit failed, where no
// Restart= brings it back. A container starts in a fraction of a second, so
// an apply, its undo and the apply after it get there. A reset clears the
// count.
func (u *Unit) start(ctx context.Context, restart bool) error {
	if err := u.systemd.ResetFailedUnit(ctx, u.Name); err != nil {
		// systemd drops a unit at rest from memory, with its count, and
		// then has nothing to reset.
		state, stateErr := u.systemd.UnitState(ctx, u.Name)
		if stateErr != nil || state.Active != host.UnitInactive {
			return err //nolint:wrapcheck // The callers say what the start was for.
		}
	}

	if restart {
		return u.systemd.RestartUnit(ctx, u.Name) //nolint:wrapcheck // As above.
	}

	return u.systemd.StartUnit(ctx, u.Name) //nolint:wrapcheck // As above.
}

// Stop leaves the app not running and the unit as it is otherwise.
func (u *Unit) Stop(ctx context.Context) error {
	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, "could not stop unit: %s", u.Name)
	}

	if state.Active == host.UnitInactive {
		return nil
	}

	if err := u.systemd.StopUnit(ctx, u.Name); err != nil {
		return errors.Wrap(err, "could not stop unit: %s", u.Name)
	}

	return nil
}

// Stays is always false: the unit holds nothing of the user's. A packaged
// unit's file is not brrito's to remove, and its Delete leaves the file.
func (u *Unit) Stays(_ bool) bool {
	return false
}

// Delete stops the unit, takes it out of the boot and removes its file. The
// file of a packaged unit stays, with its package.
func (u *Unit) Delete(ctx context.Context, _ bool) error {
	if u.Packaged {
		return u.deletePackaged(ctx)
	}

	return u.remove(ctx, true)
}

func (u *Unit) remove(ctx context.Context, stop bool) error {
	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, "could not remove unit: %s", u.Name)
	}

	if stop && state.Active != host.UnitInactive {
		if err := u.rest(ctx, "could not remove unit: %s"); err != nil {
			return err
		}
	}

	// Before the file goes. systemctl reads it for what else the unit put
	// into the boot, such as an alias. A container's unit is in the boot by
	// its file alone, and goes out of it with the file.
	if !u.Quadlet {
		if err := u.disable(ctx); err != nil {
			return err
		}
	}

	err = u.files.Remove(u.Path())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove unit: %s", u.Name)
	}

	// systemd holds nothing of a unit that had no file and that it does not
	// know, as after an apply that was refused before its write. A reload
	// would only cost: with a Quadlet file in the directory that Podman 5
	// cannot read, it takes the unit of every container on the machine.
	if err != nil && !state.Exists {
		return nil
	}

	if err := u.systemd.ReloadUnits(ctx); err != nil {
		return errors.Wrap(err, "could not remove unit: %s", u.Name)
	}

	return nil
}

// rest stops the unit and clears the failed state a stop can leave. A unit
// that failed, or that did not stop in time, stays listed as failed, also
// after its file is gone, and systemd counts a machine with one as degraded.
func (u *Unit) rest(ctx context.Context, msg string) error {
	if err := u.systemd.StopUnit(ctx, u.Name); err != nil {
		return errors.Wrap(err, msg, u.Name)
	}

	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, msg, u.Name)
	}

	if state.Active != host.UnitFailed {
		return nil
	}

	if err := u.systemd.ResetFailedUnit(ctx, u.Name); err != nil {
		return errors.Wrap(err, msg, u.Name)
	}

	return nil
}

// disable takes the unit out of the boot, whatever systemd says of it. Once
// a unit file is deleted systemd reports the unit as not enabled, and the
// link that starts it at boot is still there.
//
// systemctl finds that link by the unit file. Without one systemd 252 and
// 262 take the link away all the same, and 255 refuses and leaves it. With a
// stand-in for the file every systemd does the same.
func (u *Unit) disable(ctx context.Context) error {
	_, err := u.files.ReadFile(u.Path())

	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		if err := u.files.WriteFile(u.Path(), []byte(unitStandIn), unitMode); err != nil {
			return errors.Wrap(err, "could not remove unit: %s", u.Name)
		}
	default:
		return errors.Wrap(err, "could not remove unit: %s", u.Name)
	}

	if err := u.systemd.DisableUnit(ctx, u.Name); err != nil {
		return errors.Wrap(err, "could not remove unit: %s", u.Name)
	}

	return nil
}

type unitSnapshot struct {
	Exists  bool   `json:"exists"`
	Content []byte `json:"content,omitempty"`
	Enabled bool   `json:"enabled,omitzero"`
	Active  bool   `json:"active,omitzero"`
}

func (u *Unit) Snapshot(ctx context.Context) (jsontext.Value, error) {
	var snapshot unitSnapshot

	if !u.Packaged {
		content, err := u.files.ReadFile(u.Path())

		switch {
		case err == nil:
			snapshot.Exists = true
			snapshot.Content = content
		case errors.Is(err, fs.ErrNotExist):
		default:
			return nil, errors.Wrap(err, "could not keep a copy of unit: %s", u.Name)
		}
	}

	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return nil, errors.Wrap(err, "could not check unit: %s", u.Name)
	}

	// Whether a packaged unit has a file is systemd's to say.
	if u.Packaged {
		snapshot.Exists = state.Exists
	}

	if !snapshot.Exists && u.Packaged {
		return json.Marshal(snapshot) //nolint:wrapcheck // A struct of one bool always encodes.
	}

	// Whether a container's unit starts at boot is in its file.
	snapshot.Enabled = state.Enabled && !u.Quadlet
	snapshot.Active = state.Active == host.UnitActive

	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of unit: %s", u.Name)
	}

	return data, nil
}

// Restore puts the unit back as Snapshot found it: the file it had, started
// at boot or not, running or not.
func (u *Unit) Restore(ctx context.Context, data jsontext.Value) error {
	var snapshot unitSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of unit: %s", u.Name)
	}

	if u.Packaged {
		return u.restorePackaged(ctx, snapshot)
	}

	// A unit can run without its file, when the file was deleted under it.
	// That one keeps running, and every other goes with its file.
	if !snapshot.Exists && snapshot.Active {
		return u.restoreRunning(ctx)
	}

	if !snapshot.Exists {
		return u.remove(ctx, true)
	}

	wrote, err := u.putBack(snapshot.Content)
	if err != nil {
		return err
	}

	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, "could not restore unit: %s", u.Name)
	}

	// An apply that was refused before its write left the file and what
	// systemd holds of it as they were. A reload then has nothing to bring,
	// and can cost a container its unit, as in remove.
	if wrote || state.NeedsReload || (u.Quadlet && !state.Exists) {
		if err := u.systemd.ReloadUnits(ctx); err != nil {
			return errors.Wrap(err, "could not restore unit: %s", u.Name)
		}

		if state, err = u.systemd.UnitState(ctx, u.Name); err != nil {
			return errors.Wrap(err, "could not restore unit: %s", u.Name)
		}
	}

	return u.restoreState(ctx, snapshot, state)
}

// restoreRunning puts back a unit that ran without its file, and leaves it
// running without one.
//
// An undo stops the app before it puts back what the app runs on, so a unit
// stopped by then starts again. It starts on what systemd holds: the file
// the apply wrote, or with none the unit as it ran. A
// native unit runs its build through the instance's current link, which is
// back by now. A container's file names its image, so the one the apply
// wrote can start an image that never ran here, such as the one an upgrade
// failed on. That container is left stopped, and the undo is not done.
func (u *Unit) restoreRunning(ctx context.Context) error {
	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, "could not restore unit: %s", u.Name)
	}

	if state.Active == host.UnitActive {
		return u.remove(ctx, false)
	}

	if u.Quadlet {
		_, err := u.files.ReadFile(u.Path())

		switch {
		case err == nil:
			if err := u.remove(ctx, true); err != nil {
				return err
			}

			return errors.New("could not restore unit: %s: it ran without its file, and the file in its place may name another image, so it is left stopped", u.Name)
		case !errors.Is(err, fs.ErrNotExist):
			return errors.Wrap(err, "could not restore unit: %s", u.Name)
		}
	}

	if err := u.start(ctx, false); err != nil {
		return errors.Wrap(err, "could not restore unit: %s", u.Name)
	}

	return u.remove(ctx, false)
}

// putBack writes content into the unit's file unless the file holds it, and
// reports whether it wrote.
func (u *Unit) putBack(content []byte) (bool, error) {
	data, err := u.files.ReadFile(u.Path())
	if err == nil && bytes.Equal(data, content) {
		return false, nil
	}

	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, errors.Wrap(err, "could not restore unit: %s", u.Name)
	}

	if err := u.write(content); err != nil {
		return false, errors.Wrap(err, "could not restore unit: %s", u.Name)
	}

	return true, nil
}

func (u *Unit) restoreState(ctx context.Context, snapshot unitSnapshot, state host.UnitState) error {
	// The file that was put back says whether a container's unit starts at
	// boot.
	if !u.Quadlet {
		if err := u.restoreEnabled(ctx, snapshot.Enabled, state.Enabled); err != nil {
			return err
		}
	}

	switch {
	case snapshot.Active:
		// A restart and not a start, so that the file put back is what runs.
		if err := u.start(ctx, true); err != nil {
			return errors.Wrap(err, "could not restore unit: %s", u.Name)
		}

	case state.Active != host.UnitInactive:
		if err := u.rest(ctx, "could not restore unit: %s"); err != nil {
			return err
		}
	}

	return nil
}

// restoreEnabled puts the unit back into the boot, or takes it out again.
func (u *Unit) restoreEnabled(ctx context.Context, was, is bool) error {
	switch {
	case was && !is:
		if err := u.systemd.EnableUnit(ctx, u.Name); err != nil {
			return errors.Wrap(err, "could not restore unit: %s", u.Name)
		}

	case !was && is:
		if err := u.systemd.DisableUnit(ctx, u.Name); err != nil {
			return errors.Wrap(err, "could not restore unit: %s", u.Name)
		}
	}

	return nil
}
