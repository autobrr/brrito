package engine

import (
	"context"
	"io/fs"

	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

// Remove takes an instance off the machine. What the app wrote, its config
// and its data, stays unless purge is set. A remove that fails before its
// first step comes back as an *UntouchedError.
//
// The remove of a proxy applies the apps it serves first, to take their
// routes away. A hook of theirs that fails does not stop it: the instance
// is removed, and the hook comes back as a *HookError.
func (e *Engine) Remove(ctx context.Context, key state.Key, purge bool) (err error) {
	// Set as the first step starts. A step may fail on a read before it
	// changes anything, which counts as touched all the same: brrito cannot
	// tell that from a step that failed halfway.
	touched := false

	defer func() {
		if err != nil && !touched {
			err = &UntouchedError{Err: err}
		}
	}()

	unlock, err := e.state.Lock()
	if err != nil {
		return errors.Wrap(err, "could not start remove")
	}

	// The kernel drops the lock with the process, so a failed unlock costs nothing.
	defer func() { _ = unlock() }()

	instance, others, err := e.removal(key)
	if err != nil {
		return errors.Wrap(err, "could not remove instance: %s", key)
	}

	// A proxy lets go of its routes first. One that fails leaves the proxy
	// as it was, with the routes that are left.
	hooks, err := e.unroute(ctx, key, instance.Recipe)

	// Registered after the one above, so it runs first.
	defer func() { err = withHooks(err, hooks) }()

	if err != nil {
		return errors.Wrap(err, "could not remove instance: %s", key)
	}

	// The last resource created goes first, so the app stops before what it
	// runs on is taken away.
	for len(instance.Resources) > 0 {
		// A canceled remove starts no other step.
		if err := ctx.Err(); err != nil {
			return errors.Wrap(err, "could not remove instance: %s", key)
		}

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

// withHooks adds the hooks that failed on the apps a proxy served to what a
// remove returns. They come back as a *HookError only from a remove that
// finished, which is how a caller tells that the instance is gone.
func withHooks(err error, hooks []error) error {
	switch {
	case len(hooks) == 0:
		return err
	case err == nil:
		return errors.Join(hooks...)
	default:
		return errors.Join(err, errors.New("%s", errors.Join(hooks...).Error()))
	}
}

// removal reads what a remove needs before its first step: the instance, and
// the packages other instances need. Reading them first means a remove that
// cannot read them leaves the app as it was. An instance with no package
// that brrito installed reads none of them.
func (e *Engine) removal(key state.Key) (*state.Instance, map[string]bool, error) {
	instance, err := e.state.FindByKey(key)
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // Remove wraps it.
	}

	if err := e.checkRequired(key, instance.Recipe, nil); err != nil {
		return nil, nil, err
	}

	if !recordsBrritoPackage(instance.Resources) {
		return instance, nil, nil
	}

	others, err := e.otherPackages(key)
	if err != nil {
		return nil, nil, err
	}

	return instance, others, nil
}

// UntouchedError is a remove that failed before its first step, so it left
// the instance as it found it. That is whole unless an earlier remove failed
// partway.
type UntouchedError struct {
	Err error
}

func (e *UntouchedError) Error() string {
	return e.Err.Error()
}

func (e *UntouchedError) Unwrap() error {
	return e.Err
}
