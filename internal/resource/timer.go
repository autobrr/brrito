package resource

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"

	"github.com/autobrr/brrito/pkg/errors"
)

const KindTimer = "timer"

// timerStampDir is where systemd keeps when each persistent timer last ran.
const timerStampDir = "/var/lib/systemd/timers"

// Timer is something brrito has systemd run on a schedule: a timer unit that
// is enabled and running, and the service it starts, which runs when the
// timer says and at no other time.
//
// It is one resource and not two, so that an instance still has one unit of
// its own, the one its app runs as.
type Timer struct {
	// Name is the timer's full name, such as brrito-renew.timer. Its service
	// has the same name with .service.
	Name string `json:"-"`
	// Service is the unit file of the service, and Unit the timer.
	Service *File `json:"service"`
	Unit    *Unit `json:"unit"`

	systemd systemd
}

// NewTimer builds the timer name, which ends in .timer, from the content of
// its unit file and of its service's.
func NewTimer(files fileFiles, manager systemd, name string, timer, service []byte) *Timer {
	return &Timer{
		Name:    name,
		Service: NewFile(files, servicePath(name), service, ModeManaged, Perm(unitMode), Owner{}),
		Unit:    NewUnit(files, manager, name, timer),
		systemd: manager,
	}
}

func servicePath(timer string) string {
	return filepath.Join(unitDir, timer[:len(timer)-len(filepath.Ext(timer))]+".service")
}

// LoadTimer builds a timer from what state keeps of it.
func LoadTimer(files fileFiles, manager systemd, id string, attrs jsontext.Value) (*Timer, error) {
	var recorded struct {
		Service jsontext.Value `json:"service"`
		Unit    jsontext.Value `json:"unit"`
	}

	if err := json.Unmarshal(attrs, &recorded); err != nil {
		return nil, errors.Wrap(err, "could not read timer from state: %s", id)
	}

	service, err := LoadFile(files, servicePath(id), recorded.Service)
	if err != nil {
		return nil, err
	}

	unit, err := LoadUnit(files, manager, id, recorded.Unit)
	if err != nil {
		return nil, err
	}

	return &Timer{Name: id, Service: service, Unit: unit, systemd: manager}, nil
}

func (t *Timer) Kind() string {
	return KindTimer
}

func (t *Timer) ID() string {
	return t.Name
}

func (t *Timer) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(t)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode timer: %s", t.Name)
	}

	return attrs, nil
}

// Diff reports what differs of the service's file and of the timer. The
// service's differences carry its name.
func (t *Timer) Diff(ctx context.Context) (Change, error) {
	service, err := t.Service.Diff(ctx)
	if err != nil {
		return Change{}, err
	}

	unit, err := t.Unit.Diff(ctx)
	if err != nil {
		return Change{}, err
	}

	if unit.Action == ActionCreate && service.Action == ActionCreate {
		return Change{Action: ActionCreate}, nil
	}

	var differences []Difference

	if service.Action == ActionCreate {
		differences = append(differences, Difference{Field: "service", Have: "missing", Want: "present"})
	}

	for _, difference := range service.Differences {
		difference.Field = "service " + difference.Field
		differences = append(differences, difference)
	}

	if unit.Action == ActionCreate {
		differences = append(differences, Difference{Field: "timer", Have: "missing", Want: "present"})
	}

	return update(append(differences, unit.Differences...)), nil
}

// Apply writes the service's file, then the timer, which it enables and
// starts. systemd reads a changed service again before the timer next
// starts it.
func (t *Timer) Apply(ctx context.Context) error {
	service, err := t.Service.Diff(ctx)
	if err != nil {
		return err
	}

	if err := t.Service.Apply(ctx); err != nil {
		return err
	}

	if service.Action != ActionNone {
		if err := t.systemd.ReloadUnits(ctx); err != nil {
			return errors.Wrap(err, "could not load the service of timer: %s", t.Name)
		}
	}

	return t.Unit.Apply(ctx)
}

// Stays is always false: a timer holds nothing of the user's.
func (t *Timer) Stays(_ bool) bool {
	return false
}

// Delete stops the timer and takes it out of the boot, then removes both
// files. A run of the service that is under way is left to end.
func (t *Timer) Delete(ctx context.Context, purge bool) error {
	if err := t.Service.Delete(ctx, purge); err != nil {
		return err
	}

	// The timer's remove has systemd read the units again, which takes the
	// service with it.
	if err := t.Unit.Delete(ctx, purge); err != nil {
		return err
	}

	return t.removeStamp()
}

// removeStamp removes the file systemd keeps when a persistent timer last
// ran in, which it writes at the timer's first start and leaves behind when
// the timer is gone.
func (t *Timer) removeStamp() error {
	if err := t.Service.files.Remove(filepath.Join(timerStampDir, "stamp-"+t.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove timer: %s", t.Name)
	}

	return nil
}

type timerSnapshot struct {
	Service jsontext.Value `json:"service"`
	Unit    jsontext.Value `json:"unit"`
}

func (t *Timer) Snapshot(ctx context.Context) (jsontext.Value, error) {
	var (
		snapshot timerSnapshot
		err      error
	)

	if snapshot.Service, err = t.Service.Snapshot(ctx); err != nil {
		return nil, err
	}

	if snapshot.Unit, err = t.Unit.Snapshot(ctx); err != nil {
		return nil, err
	}

	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode the snapshot of timer: %s", t.Name)
	}

	return encoded, nil
}

// Restore puts the service's file and the timer back as Snapshot found
// them.
func (t *Timer) Restore(ctx context.Context, encoded jsontext.Value) error {
	var snapshot timerSnapshot

	if err := json.Unmarshal(encoded, &snapshot); err != nil {
		return errors.Wrap(err, "could not read the snapshot of timer: %s", t.Name)
	}

	if err := t.Service.Restore(ctx, snapshot.Service); err != nil {
		return err
	}

	if err := t.Unit.Restore(ctx, snapshot.Unit); err != nil {
		return err
	}

	// A timer that was not there before left nothing of its runs either.
	change, err := t.Unit.Diff(ctx)
	if err != nil {
		return err
	}

	if change.Action != ActionCreate {
		return nil
	}

	return t.removeStamp()
}
