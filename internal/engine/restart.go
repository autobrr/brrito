package engine

import (
	"context"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

// Restart restarts the unit of an instance and waits for the app to answer,
// as an apply does after it changed what the app runs on. It starts an app
// that is stopped. State stays as it is.
//
// It takes the lock and keeps it for the wait, as an apply does. A restart
// in the middle of an apply would start the app on files the apply has half
// written.
func (e *Engine) Restart(ctx context.Context, key state.Key) error {
	unlock, err := e.state.Lock()
	if err != nil {
		return errors.Wrap(err, "could not start restart")
	}

	defer func() { _ = unlock() }()

	// State is read under the lock, as Repair reads it.
	instance, err := e.state.FindByKey(key)
	if err != nil {
		return errors.Wrap(err, "could not read instance: %s", key)
	}

	// An apply that was cut off can leave the app stopped on purpose: with
	// the data of a newer version that the older one would run on, or with
	// half of its files. A repair knows what to do with the journal.
	cutOff, err := e.cutOff(key)
	if err != nil {
		return err
	}

	if cutOff {
		return errors.New("an apply of instance %s did not finish, and a restart would run the app on what it left: brrito repair %s finishes it", key, key.Name)
	}

	unit, ok := unitOf(instance)
	if !ok {
		return errors.Invalid("instance %s has no unit, and so nothing to restart", key)
	}

	// Where the app answers is worked out first. An instance that no longer
	// resolves, such as one whose owner is gone, is then refused before its
	// app is stopped.
	check, err := e.answers(ctx, instance)
	if err != nil {
		return err
	}

	// A proxy that stops with a config it refuses does not start again, and
	// takes every route down with it.
	if err := e.proxyCheck(unit).Test(ctx, e.host, "what is there now, so brrito does not restart it"); err != nil {
		return errors.Wrap(err, "could not restart instance: %s", key)
	}

	e.listener(Event{Type: EventRestart, Instance: key, Kind: resource.KindUnit, ID: unit})

	if err := e.restartUnit(ctx, key, unit); err != nil {
		return err
	}

	if check.url == "" {
		return nil
	}

	return e.waitHealthy(ctx, &healthWatch{key: key, unit: unit, url: check.url, login: check.login}, check.timeout)
}

// restartUnit restarts a unit however often it was started before.
//
// systemd counts the starts of a unit, the ones asked for by hand too, and
// refuses the sixth within ten seconds. The unit is then failed, and stays
// down. A reset clears the count, and the failed state of a unit systemd
// gave up on.
func (e *Engine) restartUnit(ctx context.Context, key state.Key, unit string) error {
	if err := e.host.ResetFailedUnit(ctx, unit); err != nil {
		// systemd drops a unit at rest from memory, with its count, and
		// then has nothing to reset.
		unitState, stateErr := e.host.UnitState(ctx, unit)
		if stateErr != nil || unitState.Active != host.UnitInactive {
			return errors.Wrap(err, "could not restart instance: %s", key)
		}
	}

	if err := e.host.RestartUnit(ctx, unit); err != nil {
		return errors.Wrap(err, "could not restart instance: %s", key)
	}

	return nil
}

// healthCheck is where an instance answers once it is up, how long its
// recipe gives it to, and whether a 401 there counts as an answer.
type healthCheck struct {
	url     string
	timeout time.Duration
	login   bool
}

// answers returns the health check of an instance. An instance whose recipe
// is gone or names no health check has no URL, which is not an error.
func (e *Engine) answers(ctx context.Context, instance *state.Instance) (healthCheck, error) {
	if _, err := e.recipes.FindByName(instance.Recipe); err != nil {
		return healthCheck{}, nil //nolint:nilerr // Without the recipe nothing says where the app answers.
	}

	// The request is state's, as Repair's is. Where an app answers does not
	// depend on what it would be built from now, so a file that is no patch
	// among its patches does not keep it from a restart.
	i, err := e.resolve(ctx, Request{Recipe: instance.Recipe, Owner: instance.Owner, Name: instance.Name, asRuns: true})
	if err != nil {
		return healthCheck{}, errors.MarkFailed(err)
	}

	url, err := i.health()
	if err != nil || url == "" {
		return healthCheck{}, err
	}

	return healthCheck{url: url, timeout: i.recipe.Health.Timeout.Or(0), login: i.recipe.Health.Login}, nil
}
