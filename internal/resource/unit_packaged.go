package resource

import (
	"context"
	"strconv"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

// NewPackagedUnit is the unit a package ships, by its full name, such as
// nginx.service. The package resource that installs it comes before it in an
// instance, so the unit is there by the time it is applied.
//
// The scripts of the package put the unit into the boot and start it. A
// Snapshot that is to say how the unit was before an apply has to be taken
// before the package is installed, and not at the unit's own turn.
func NewPackagedUnit(manager systemd, name string) *Unit {
	return &Unit{Name: name, Packaged: true, systemd: manager}
}

// diffPackaged compares what systemd says of the unit. A unit systemd does
// not know is one whose package is not installed yet.
func (u *Unit) diffPackaged(ctx context.Context) (Change, error) {
	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return Change{}, errors.Wrap(err, "could not check unit: %s", u.Name)
	}

	if !state.Exists {
		return Change{Action: ActionCreate}, nil
	}

	var differences []Difference

	if !state.Enabled {
		differences = append(differences, Difference{Field: "enabled", Have: strconv.FormatBool(state.Enabled), Want: "true"})
	}

	if state.Active != host.UnitActive {
		differences = append(differences, Difference{Field: "active", Have: state.Active, Want: host.UnitActive})
	}

	return update(differences), nil
}

// applyPackaged has the unit start at boot and run now. A package's scripts
// do both on most machines. They leave the unit stopped where a policy-rc.d
// forbids the start, as in a container image, or where the start failed.
func (u *Unit) applyPackaged(ctx context.Context) error {
	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, "could not check unit: %s", u.Name)
	}

	if !state.Exists {
		return errors.New("could not apply unit %s: systemd knows no such unit, so no installed package ships it", u.Name)
	}

	if !state.Enabled {
		if err := u.systemd.EnableUnit(ctx, u.Name); err != nil {
			return errors.Wrap(err, "could not apply unit: %s", u.Name)
		}
	}

	if state.Active == host.UnitActive {
		return nil
	}

	if err := u.systemd.StartUnit(ctx, u.Name); err != nil {
		return errors.Wrap(err, "could not apply unit: %s", u.Name)
	}

	return nil
}

// deletePackaged stops the unit and takes it out of the boot. brrito never
// removes a package, so without this the app would run on after its remove.
// A unit whose package is gone went with it.
func (u *Unit) deletePackaged(ctx context.Context) error {
	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, "could not remove unit: %s", u.Name)
	}

	if !state.Exists {
		return nil
	}

	return u.quiet(ctx, state, "could not remove unit: %s")
}

// quiet leaves the unit stopped and out of the boot.
func (u *Unit) quiet(ctx context.Context, state host.UnitState, msg string) error {
	if state.Active != host.UnitInactive {
		if err := u.rest(ctx, msg); err != nil {
			return err
		}
	}

	if !state.Enabled {
		return nil
	}

	if err := u.systemd.DisableUnit(ctx, u.Name); err != nil {
		return errors.Wrap(err, msg, u.Name)
	}

	return nil
}

// restorePackaged puts the unit back as Snapshot found it: started at boot or
// not, running or not.
//
// A unit that was not there, since its package was not installed, cannot go
// away again, as brrito never removes a package. It is left stopped and out of
// the boot, which is as close to gone as the package's own remove makes it
// short of deleting its files.
func (u *Unit) restorePackaged(ctx context.Context, snapshot unitSnapshot) error {
	state, err := u.systemd.UnitState(ctx, u.Name)
	if err != nil {
		return errors.Wrap(err, "could not restore unit: %s", u.Name)
	}

	if !state.Exists {
		// Its package went away since the snapshot, and brrito installs none
		// to put back a unit.
		if snapshot.Enabled || snapshot.Active {
			return errors.New("could not restore unit %s: systemd knows no such unit, so its package was removed", u.Name)
		}

		return nil
	}

	if err := u.restoreEnabled(ctx, snapshot.Enabled, state.Enabled); err != nil {
		return err
	}

	switch {
	case snapshot.Active && state.Active != host.UnitActive:
		// One that still runs is left alone. An undo stops every unit it
		// changed before it restores anything, so a unit that runs here is
		// one the apply never touched.
		if err := u.systemd.StartUnit(ctx, u.Name); err != nil {
			return errors.Wrap(err, "could not restore unit: %s", u.Name)
		}

	case !snapshot.Active && state.Active != host.UnitInactive:
		if err := u.rest(ctx, "could not restore unit: %s"); err != nil {
			return err
		}
	}

	return nil
}
