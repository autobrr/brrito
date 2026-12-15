package host

import (
	"context"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// What systemd calls the states a unit rests in. It has more, for a unit on
// its way from one to another.
const (
	UnitActive   = "active"
	UnitInactive = "inactive"
	UnitFailed   = "failed"
	// UnitActivating is a unit on its way up, which is also where one waits
	// to be started again after its program ended.
	UnitActivating = "activating"
)

// ErrUnitNotFound reports a unit systemd has no file for.
var ErrUnitNotFound = errors.Sentinel("unit not found")

// UnitState is what systemd knows about a unit.
type UnitState struct {
	// Exists is false when systemd finds no unit file for the name. A unit
	// whose file was deleted can still be running.
	Exists bool
	// Enabled says the unit starts at boot. A unit a generator makes, as
	// Quadlet does of a container's file, cannot be enabled: it starts at
	// boot when its source says which target wants or requires it.
	Enabled bool
	// Active is the unit's state in systemd's own word.
	Active string
	// NeedsReload says the unit's files changed since systemd read them. Until
	// a reload, a start runs what systemd read and not what the files say.
	// systemd also says so for every unit, a missing one included, after an
	// enable or disable anywhere on the machine that ran with no reload.
	NeedsReload bool
	// InvocationID names one run of the unit. Every start gets a new one, a
	// restart systemd makes on its own included. A unit that failed keeps the
	// one of its last run, and a unit at rest has none.
	InvocationID string
}

// UnitState asks systemd about a unit. A unit that does not exist is an
// answer and not an error.
func (l *Local) UnitState(ctx context.Context, name string) (UnitState, error) {
	// show answers for any name and in the same form on every systemd,
	// where is-enabled and is-active differ in exit codes and wording.
	res, err := l.Run(ctx, Command{
		Name: "systemctl",
		Args: []string{"show", "--property=LoadState,UnitFileState,ActiveState,NeedDaemonReload,InvocationID,WantedBy,RequiredBy", name},
	})
	if err != nil {
		return UnitState{}, errors.Wrap(err, "could not read state of unit: %s", name)
	}

	return parseUnitState(res.Stdout), nil
}

func parseUnitState(output string) UnitState {
	var (
		state     UnitState
		generated bool
		wanted    bool
	)

	for line := range strings.SplitSeq(output, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")

		switch key {
		case "LoadState":
			state.Exists = value != "not-found"
		case "UnitFileState":
			state.Enabled = value == "enabled"
			generated = value == "generated"
		case "WantedBy", "RequiredBy":
			wanted = wanted || value != ""
		case "ActiveState":
			state.Active = value
		case "NeedDaemonReload":
			state.NeedsReload = value == "yes"
		case "InvocationID":
			state.InvocationID = value
		}
	}

	if generated && wanted {
		state.Enabled = true
	}

	return state
}

// ReloadUnits makes systemd read its unit files again. A unit keeps the
// definition systemd read last until then, whatever its file says.
func (l *Local) ReloadUnits(ctx context.Context) error {
	if _, err := l.Run(ctx, Command{Name: "systemctl", Args: []string{"daemon-reload"}}); err != nil {
		return errors.Wrap(err, "could not reload units")
	}

	return nil
}

// EnableUnit makes the unit start at boot. It does not start it now.
func (l *Local) EnableUnit(ctx context.Context, name string) error {
	if _, err := l.Run(ctx, Command{Name: "systemctl", Args: []string{"enable", name}}); err != nil {
		return errors.Wrap(err, "could not enable unit: %s", name)
	}

	return nil
}

// DisableUnit stops the unit from starting at boot. It does not stop it now.
//
// The links that start a unit at boot are files of their own, and stay when
// its unit file is deleted. What a disable then does depends on the systemd:
// 252 and 262 take the links away, and 255 fails and leaves them.
func (l *Local) DisableUnit(ctx context.Context, name string) error {
	if _, err := l.Run(ctx, Command{Name: "systemctl", Args: []string{"disable", name}}); err != nil {
		return errors.Wrap(err, "could not disable unit: %s", name)
	}

	return nil
}

// StartUnit starts the unit and does nothing to one that runs.
func (l *Local) StartUnit(ctx context.Context, name string) error {
	if _, err := l.Run(ctx, Command{Name: "systemctl", Args: []string{"start", name}}); err != nil {
		return errors.Wrap(err, "could not start unit: %s", name)
	}

	return nil
}

// StopUnit stops the unit. Stopping one that does not run is not an error.
//
// A unit that failed stays failed, and one that does not stop in time
// becomes failed. ResetFailedUnit is what clears that.
func (l *Local) StopUnit(ctx context.Context, name string) error {
	if _, err := l.Run(ctx, Command{Name: "systemctl", Args: []string{"stop", name}}); err != nil {
		return errors.Wrap(err, "could not stop unit: %s", name)
	}

	return nil
}

// RestartUnit stops the unit if it runs and starts it, with the definition
// systemd read last.
func (l *Local) RestartUnit(ctx context.Context, name string) error {
	if _, err := l.Run(ctx, Command{Name: "systemctl", Args: []string{"restart", name}}); err != nil {
		return errors.Wrap(err, "could not restart unit: %s", name)
	}

	return nil
}

// ReloadUnit has a running unit read its config again, the way the unit
// itself names with ExecReload=. It fails for a unit that does not run, or
// that names no way to reload.
func (l *Local) ReloadUnit(ctx context.Context, name string) error {
	if _, err := l.Run(ctx, Command{Name: "systemctl", Args: []string{"reload", name}}); err != nil {
		return errors.Wrap(err, "could not reload unit: %s", name)
	}

	return nil
}

// ResetFailedUnit clears the failed state of a unit. systemd keeps a failed
// unit listed, also after its file is gone, and counts the machine as
// degraded for as long as it does. It fails for a unit systemd does not hold,
// which one that is stopped and never failed soon is.
func (l *Local) ResetFailedUnit(ctx context.Context, name string) error {
	if _, err := l.Run(ctx, Command{Name: "systemctl", Args: []string{"reset-failed", name}}); err != nil {
		return errors.Wrap(err, "could not reset failed unit: %s", name)
	}

	return nil
}
