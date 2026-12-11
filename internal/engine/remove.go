package engine

import (
	"context"
	"io/fs"

	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/pkg/errors"
)

// Remove takes an instance off the machine. What the app wrote, its config
// and its data, stays unless purge is set. A remove that fails before it
// takes anything away comes back as an *UntouchedError.
func (e *Engine) Remove(ctx context.Context, key state.Key, purge bool) (err error) {
	// Set before the first step that changes the machine. Once one has, the
	// instance is not whole, even when it fails.
	touched := false

	defer func() {
		if err != nil && !touched {
			err = &UntouchedError{Instance: key, Err: err}
		}
	}()

	unlock, err := e.state.Lock()
	if err != nil {
		return errors.Wrap(err, "could not start remove")
	}

	// The kernel drops the lock with the process, so a failed unlock costs nothing.
	defer func() { _ = unlock() }()

	instance, err := e.state.FindByKey(key)
	if err != nil {
		return errors.Wrap(err, "could not remove instance: %s", key)
	}

	// Which packages other instances need is read before anything goes, so
	// a remove that cannot read it leaves the app as it was. An instance with
	// no package reads none of them.
	var others map[string]bool

	if recordsPackage(instance.Resources) {
		if others, err = e.otherPackages(key); err != nil {
			return errors.Wrap(err, "could not remove instance: %s", key)
		}
	}

	// The last resource created goes first, so the app stops before what it
	// runs on is taken away.
	for len(instance.Resources) > 0 {
		last := instance.Resources[len(instance.Resources)-1]

		r, err := e.load(last)
		if err != nil {
			return err
		}

		// A package another instance needs stays as it is.
		share(r, others)

		action := dropAction(r, purge)

		e.listener(Event{Type: EventStep, Instance: key, Action: action, Kind: last.Kind, ID: last.ID})

		touched = true

		if err := r.Delete(ctx, purge); err != nil {
			return errors.Wrap(err, "could not remove instance: %s", key)
		}

		if err := e.handOver(key, r); err != nil {
			return errors.Wrap(err, "could not remove instance: %s", key)
		}

		// State follows each step, so a remove that fails halfway can run again.
		if err := e.forget(instance, last); err != nil {
			return err
		}

		e.listener(Event{Type: EventStepDone, Instance: key, Action: action, Kind: last.Kind, ID: last.ID})
	}

	// An instance with no resources left is gone from the machine already,
	// from a remove that failed before.
	touched = true

	// An apply that was killed may have left its journal, and with the
	// instance gone there is nothing for it to undo.
	if err := e.host.Remove(e.journalPath(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove instance: %s", key)
	}

	if err := e.state.Delete(key); err != nil {
		return errors.Wrap(err, "could not remove instance: %s", key)
	}

	return nil
}

// UntouchedError is a remove that failed before it took anything off the
// machine, so the instance is still whole.
type UntouchedError struct {
	Instance state.Key
	Err      error
}

func (e *UntouchedError) Error() string {
	return e.Err.Error()
}

func (e *UntouchedError) Unwrap() error {
	return e.Err
}
