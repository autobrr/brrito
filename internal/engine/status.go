package engine

import (
	"context"
	"slices"
	"strconv"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

// Status is an instance as state holds it, and what it does right now.
type Status struct {
	Instance state.Instance
	// Unit is the systemd unit the instance runs as, empty when it has none.
	Unit    string
	Enabled bool
	// Active is the unit's state as systemd names it, such as host.UnitActive.
	Active string
	// Health is what one check of the app got. It is nil in a list, which
	// checks none, and for an instance whose recipe names no check.
	Health *Health
}

// Health is the result of asking an app once whether it is up.
type Health struct {
	URL string
	OK  bool
	// Detail says what the check got when the app is not up.
	Detail string
}

// Recipe returns the recipe with a name, as this brrito ships it.
func (e *Engine) Recipe(name string) (*recipe.Recipe, error) {
	return e.recipes.FindByName(name) //nolint:wrapcheck // The catalog names the recipe.
}

// Recipes returns every recipe this brrito ships, sorted by name.
func (e *Engine) Recipes() []*recipe.Recipe {
	return e.recipes.List()
}

// Find returns the key of the instance with a name. A name is used once on
// a machine, so it says which owner the instance belongs to. It also takes
// owner/name, the way brrito prints an instance, so what doctor reports can be
// handed to repair as it is.
func (e *Engine) Find(name string) (state.Key, error) {
	keys, err := e.state.List()
	if err != nil {
		return state.Key{}, errors.Wrap(err, "could not list instances")
	}

	n := slices.IndexFunc(keys, func(key state.Key) bool {
		return key.Name == name || key.String() == name
	})
	if n < 0 {
		return state.Key{}, errors.MarkInvalid(errors.Wrap(state.ErrNotFound, "could not find instance: %s", name))
	}

	return keys[n], nil
}

// List returns every instance and what its unit does, sorted by owner and
// then by name. It asks no app whether it is up.
func (e *Engine) List(ctx context.Context) ([]Status, error) {
	keys, err := e.state.List()
	if err != nil {
		return nil, errors.Wrap(err, "could not list instances")
	}

	statuses := make([]Status, 0, len(keys))

	for _, key := range keys {
		status, err := e.unitStatus(ctx, key)
		if err != nil {
			return nil, err
		}

		statuses = append(statuses, *status)
	}

	return statuses, nil
}

// Status returns one instance, what its unit does and whether the app
// answers.
func (e *Engine) Status(ctx context.Context, key state.Key) (*Status, error) {
	status, err := e.unitStatus(ctx, key)
	if err != nil {
		return nil, err
	}

	if status.Health, err = e.health(ctx, status); err != nil {
		return nil, err
	}

	return status, nil
}

func (e *Engine) unitStatus(ctx context.Context, key state.Key) (*Status, error) {
	instance, err := e.state.FindByKey(key)
	if err != nil {
		return nil, errors.Wrap(err, "could not read instance: %s", key)
	}

	status := &Status{Instance: *instance}

	unit, ok := unitOf(instance)
	if !ok {
		return status, nil
	}

	unitState, err := e.host.UnitState(ctx, unit)
	if err != nil {
		return nil, errors.Wrap(err, "could not check unit of instance: %s", key)
	}

	status.Unit = unit
	status.Enabled = unitState.Enabled
	status.Active = unitState.Active

	return status, nil
}

// unitOf returns the unit state recorded for an instance. It comes from
// state and not from the recipe, so it is there for an instance whose recipe
// left the catalog.
func unitOf(instance *state.Instance) (string, bool) {
	for _, r := range instance.Resources {
		if r.Kind == resource.KindUnit {
			return r.ID, true
		}
	}

	return "", false
}

// health asks the app once. An instance whose recipe is gone or names no
// health check has no answer, which is not an error.
//
// An answer counts only while the instance's unit is active. Another program
// can hold the port while the unit waits to start its own again, and the
// answer is then that program's.
func (e *Engine) health(ctx context.Context, status *Status) (*Health, error) {
	instance := &status.Instance

	if _, err := e.recipes.FindByName(instance.Recipe); err != nil {
		return nil, nil //nolint:nilnil,nilerr // Without the recipe nothing says where the app answers.
	}

	// The request is state's, as Repair's is.
	i, err := e.resolve(ctx, Request{Recipe: instance.Recipe, Owner: instance.Owner, Name: instance.Name})
	if err != nil {
		return nil, errors.MarkFailed(err)
	}

	url, err := i.health()
	if err != nil {
		return nil, err
	}

	if url == "" {
		return nil, nil //nolint:nilnil // The recipe names no health check.
	}

	health := &Health{URL: url}

	code, err := e.host.HTTPStatus(ctx, url)

	switch {
	case err != nil:
		health.Detail = err.Error()
	case code < 200 || code >= 300:
		health.Detail = "answered " + strconv.Itoa(code)
	case status.Unit == "":
		// An apply that was cut short can leave an instance without its unit.
		health.Detail = "answered " + strconv.Itoa(code) + ", but the instance has no unit"
	case status.Active != host.UnitActive:
		health.Detail = "answered " + strconv.Itoa(code) + ", but unit " + status.Unit + " is " + status.Active
	default:
		health.OK = true
	}

	return health, nil
}

// Logs returns the last lines the instance's unit wrote to the journal.
func (e *Engine) Logs(ctx context.Context, key state.Key, lines int) (string, error) {
	instance, err := e.state.FindByKey(key)
	if err != nil {
		return "", errors.Wrap(err, "could not read instance: %s", key)
	}

	unit, ok := unitOf(instance)
	if !ok {
		return "", errors.New("instance %s has no unit, and so no logs", key)
	}

	res, err := e.host.Run(ctx, host.Command{
		Name: "journalctl",
		Args: []string{"--unit=" + unit, "--lines=" + strconv.Itoa(lines), "--no-pager"},
	})
	if err != nil {
		return "", errors.Wrap(err, "could not read logs of instance: %s", key)
	}

	return res.Stdout, nil
}
