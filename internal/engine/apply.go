package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	defaultHealthTimeout  = 60 * time.Second
	defaultHealthInterval = 500 * time.Millisecond

	// rollbackTimeout bounds each part of the undo of a failed apply: the
	// stop of the app, and every resource it puts back. The undo runs even
	// when the apply was canceled, so it needs a limit of its own. Putting
	// back the data files has none: a database takes as long as it is large,
	// and an undo that gave up halfway would leave the app down.
	rollbackTimeout = 2 * time.Minute

	// hookTimeout bounds one hook. An apply holds the lock while it runs.
	hookTimeout = 5 * time.Minute
)

// runner is the resource that runs the app. The engine stops and starts it
// around changes to what the app runs on.
type runner interface {
	Restart(ctx context.Context) error
	Stop(ctx context.Context) error
}

// Install makes the machine hold the instance a request describes. For a new
// instance that is an install. For one state already holds, it applies what
// the request changes and puts back what drifted.
//
// One apply runs on a machine at a time. An apply that fails puts back all
// it changed, but for a hook that fails on an instance that was there before
// it: see HookError.
func (e *Engine) Install(ctx context.Context, req Request) (*Plan, error) {
	unlock, err := e.lock("could not start apply")
	if err != nil {
		return nil, err
	}

	defer unlock()

	return e.install(ctx, req)
}

// Repair applies an instance again as state holds it, which puts back what
// was deleted or changed on the machine since.
func (e *Engine) Repair(ctx context.Context, key state.Key) (*Plan, error) {
	unlock, err := e.lock("could not start apply")
	if err != nil {
		return nil, err
	}

	defer unlock()

	// State is read under the lock. Read before it, a remove that ran in
	// between would go unseen, and the repair would install the instance
	// again on the recipe's defaults.
	req, err := e.request(key)
	if err != nil {
		return nil, err
	}

	// The request is state's. A value the plan refuses, such as an owner
	// whose home moved or a recipe that is gone, comes from the machine and
	// not from the user.
	plan, err := e.install(ctx, req)
	if err == nil {
		err = unaltered(plan)
	}

	return plan, errors.MarkFailed(err)
}

// install plans a request and applies the plan. The caller holds the lock.
func (e *Engine) install(ctx context.Context, req Request) (*Plan, error) {
	plan, err := e.Plan(ctx, req)
	if err != nil {
		return nil, err
	}

	if err := e.apply(ctx, plan); err != nil {
		return nil, err
	}

	return plan, nil
}

// Doctor plans an instance as state holds it and applies nothing. Every step
// of the plan that is not a no-op is something wrong on the machine.
//
// It takes the lock, so that it never looks while an apply runs. The journal
// of an apply in progress would read as one that a kill cut short, and an
// instance halfway through a change would read as broken.
func (e *Engine) Doctor(ctx context.Context, key state.Key) (*Plan, error) {
	unlock, err := e.state.Lock()
	if err != nil {
		return nil, errors.Wrap(err, "could not check instance: %s", key)
	}

	defer func() { _ = unlock() }()

	req, err := e.request(key)
	if err != nil {
		return nil, err
	}

	plan, err := e.Plan(ctx, req)
	if err != nil {
		return nil, err
	}

	return plan, alter(plan)
}

// request is the request that leads to an instance exactly as state has it.
func (e *Engine) request(key state.Key) (Request, error) {
	recorded, err := e.state.FindByKey(key)
	if err != nil {
		return Request{}, errors.Wrap(err, "could not read instance: %s", key)
	}

	return Request{
		Recipe: recorded.Recipe,
		Owner:  key.Owner,
		Name:   key.Name,
	}, nil
}

func (e *Engine) journalPath(key state.Key) string {
	return filepath.Join(e.state.InstanceDir(key), journalFile)
}

func (e *Engine) apply(ctx context.Context, plan *Plan) error {
	key := plan.Instance.Key

	if err := e.buildFirst(ctx, plan); err != nil {
		return err
	}

	j, err := openJournal(e.host, e.journalPath(key), plan.recorded)
	if err != nil {
		return err
	}

	err = e.run(ctx, plan, j)
	if err == nil {
		return e.commit(ctx, j)
	}

	if _, ok := errors.AsType[*HookError](err); ok {
		return errors.Join(err, e.commit(ctx, j))
	}

	e.listener(Event{Type: EventRollback, Instance: key, Err: err})

	// A canceled apply still has to put back what it changed.
	if undoErr := e.rollback(context.WithoutCancel(ctx), j, key); undoErr != nil {
		return errors.Join(err, errors.Wrap(undoErr, "could not undo the failed apply of instance: %s", key))
	}

	return err
}

// commit ends an apply that stands, or one that is fully undone: it drops
// the journal, and then the copy of the data files the apply kept.
//
// The journal goes first. A brrito that is killed in between leaves a copy
// that no journal names, which the next apply that changes the version
// writes over and a remove takes. The other way round, a journal would name
// a copy that is gone, and an undo that follows it could not finish.
func (e *Engine) commit(ctx context.Context, j *journal) error {
	if err := j.close(); err != nil {
		return err
	}

	for _, recorded := range j.Steps {
		if recorded.Kind != resource.KindData {
			continue
		}

		data, err := e.load(state.Resource{Kind: recorded.Kind, ID: recorded.ID, Attrs: recorded.Attrs})
		if err != nil {
			return err
		}

		if err := data.Delete(ctx, false); err != nil {
			return err //nolint:wrapcheck // The resource's error says what and where.
		}
	}

	return nil
}

// keepData copies the instance's data files before a step changes the build
// it runs, so that an undo can put them back. See resource.Data.
//
// The app stops for the copy, and stays down until the apply restarts it on
// the new build. The download comes before the stop, so the app is not down
// for as long as that takes.
func (e *Engine) keepData(ctx context.Context, plan *Plan, j *journal) error {
	key := plan.Instance.Key

	kept, err := e.keptData(ctx, plan, j)
	if err != nil {
		return err
	}

	if kept {
		return e.returnData(ctx, plan, j)
	}

	if plan.data == nil {
		return nil
	}

	for _, step := range plan.Steps {
		if artifact, ok := step.resource.(*resource.Artifact); ok && step.Action != ActionDelete {
			if err := artifact.Fetch(ctx); err != nil {
				return errors.Wrap(err, "could not apply instance: %s", key)
			}
		}

		// The pull of an image is its whole step, which then finds it there.
		if image, ok := step.resource.(*resource.Image); ok && step.Action == ActionCreate {
			if err := image.Apply(ctx); err != nil {
				return errors.Wrap(err, "could not apply instance: %s", key)
			}
		}
	}

	if err := e.stop(ctx, plan, j); err != nil {
		return err
	}

	attrs, err := plan.data.Attrs()
	if err != nil {
		return errors.Wrap(err, "could not apply instance: %s", key)
	}

	e.listener(Event{Type: EventStep, Instance: key, Action: ActionKeep, Kind: plan.data.Kind(), ID: plan.data.ID()})

	if err := keep(ctx, j, plan.data, attrs); err != nil {
		return errors.Wrap(err, "could not apply instance: %s", key)
	}

	e.listener(Event{Type: EventStepDone, Instance: key, Action: ActionKeep, Kind: plan.data.Kind(), ID: plan.data.ID()})

	return nil
}

// keptData reports whether the journal holds a copy of the data files that
// an undo still has to return to. That is the copy of an apply that was cut
// off after it moved the link: the app may have run the new build since, and
// the copy is from before it ever did.
//
// A copy from an apply that was cut off before the link moved is dropped.
// The app has run the old build alone since then, perhaps for weeks, and an
// undo that put that copy back would take away all it wrote in that time.
// What the files hold now is what to return to.
func (e *Engine) keptData(ctx context.Context, plan *Plan, j *journal) (bool, error) {
	for _, recorded := range slices.Clone(j.Steps) {
		if recorded.Kind != resource.KindData {
			continue
		}

		moved, err := e.linkMoved(ctx, plan, j)
		if err != nil {
			return false, err
		}

		if moved {
			return true, nil
		}

		data, err := e.load(state.Resource{Kind: recorded.Kind, ID: recorded.ID, Attrs: recorded.Attrs})
		if err != nil {
			return false, err
		}

		// The journal forgets the copy before the copy goes, as in commit.
		if err := j.drop(recorded.Kind, recorded.ID); err != nil {
			return false, err
		}

		if err := data.Delete(ctx, false); err != nil {
			return false, err //nolint:wrapcheck // The resource's error says what and where.
		}
	}

	return false, nil
}

// returnData puts the copy the journal holds back before the apply starts
// the app, in the two cases where the app would otherwise start on files
// that are not those of its build.
//
// One is an undo that could not put them back, which may have left some of
// them old and some new. The app then starts on the files from before,
// whichever build the apply starts: the new one migrates them once more.
//
// The other is an apply that goes back to the build the copy is of, as the
// user does who installs the version before after an upgrade went wrong.
// That is the undo by another name, and the old build would not read what
// the new one made of its files.
//
// The copy stays in the journal, for the undo of this apply.
func (e *Engine) returnData(ctx context.Context, plan *Plan, j *journal) error {
	key := plan.Instance.Key

	back, err := e.goesBack(plan, j)
	if err != nil {
		return err
	}

	if !back && !j.DataPending {
		return nil
	}

	if err := e.stop(ctx, plan, j); err != nil {
		return err
	}

	for _, recorded := range j.Steps {
		if recorded.Kind != resource.KindData {
			continue
		}

		data, err := e.load(state.Resource{Kind: recorded.Kind, ID: recorded.ID, Attrs: recorded.Attrs})
		if err != nil {
			return err
		}

		if err := data.Restore(ctx, recorded.Snapshot); err != nil {
			return errors.Wrap(err, "could not apply instance: %s", key)
		}
	}

	return j.pend(false)
}

// goesBack reports whether the apply puts the instance on the build its
// link pointed at before the apply the journal is of.
func (e *Engine) goesBack(plan *Plan, j *journal) (bool, error) {
	if plan.build == "" {
		return false, nil
	}

	before, ok, err := e.ranBefore(plan, j)
	if err != nil || !ok {
		return false, err
	}

	return before == plan.build, nil
}

// ranBefore returns the build the instance ran before the apply the journal
// is of, as what points at it said then: the target of its link, or the
// image its unit's file named. It reports false for a journal that has yet
// to record that.
func (e *Engine) ranBefore(plan *Plan, j *journal) (string, bool, error) {
	key := plan.Instance.Key

	if plan.Instance.Source == recipe.SourceImage {
		before, ok := j.snapshot(resource.KindUnit, plan.unit)
		if !ok {
			return "", false, nil
		}

		image, err := resource.UnitImage(before)
		if err != nil {
			return "", false, errors.Wrap(err, "could not apply instance: %s", key)
		}

		return image, true, nil
	}

	link := e.linkOf(key)

	before, ok := j.snapshot(link.Kind(), link.ID())
	if !ok {
		return "", false, nil
	}

	target, err := resource.ArtifactTarget(before)
	if err != nil {
		return "", false, errors.Wrap(err, "could not apply instance: %s", key)
	}

	return target, true, nil
}

// linkMoved reports whether the instance's link points elsewhere than it did
// before the apply the journal is of. A journal that has yet to record the
// link is of an apply that never came to move it.
func (e *Engine) linkMoved(ctx context.Context, plan *Plan, j *journal) (bool, error) {
	if plan.Instance.Source == recipe.SourceImage {
		return e.imageMoved(plan, j)
	}

	link := e.linkOf(plan.Instance.Key)

	before, ok := j.snapshot(link.Kind(), link.ID())
	if !ok {
		return false, nil
	}

	now, err := link.Snapshot(ctx)
	if err != nil {
		return false, errors.Wrap(err, "could not apply instance: %s", plan.Instance.Key)
	}

	same, err := sameJSON(before, now)
	if err != nil {
		return false, errors.Wrap(err, "could not apply instance: %s", plan.Instance.Key)
	}

	return !same, nil
}

// imageMoved is linkMoved for an instance in a container: whether its
// unit's file names another image than it did before the apply the journal
// is of. The journal holds the unit from the stop that comes before the
// copy of the data files, when the file still named the image the app ran.
func (e *Engine) imageMoved(plan *Plan, j *journal) (bool, error) {
	key := plan.Instance.Key

	before, ok, err := e.ranBefore(plan, j)
	if err != nil || !ok {
		return false, err
	}

	content, err := e.host.ReadFile(resource.QuadletPath(plan.unit))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, errors.Wrap(err, "could not apply instance: %s", key)
	}

	return resource.QuadletImage(content) != before, nil
}

// linkOf is the link of an instance as a resource, for what the journal
// holds of it and where it points now.
func (e *Engine) linkOf(key state.Key) *resource.Artifact {
	return resource.NewArtifact(e.host, e.store, e.link(key), store.Artifact{})
}

// sameJSON reports whether two values are the same JSON. A journal read from
// disk holds its snapshots with the indent it was written with, so their
// bytes differ from those of a snapshot taken now.
func sameJSON(a, b jsontext.Value) (bool, error) {
	a, b = slices.Clone(a), slices.Clone(b)

	if err := a.Canonicalize(); err != nil {
		return false, errors.Wrap(err, "could not read snapshot")
	}

	if err := b.Canonicalize(); err != nil {
		return false, errors.Wrap(err, "could not read snapshot")
	}

	return bytes.Equal(a, b), nil
}

// stop stops the app of a plan. The journal holds the unit first, so an undo
// starts the app again.
//
// A unit that needs nothing is marked for a restart, which is what starts it
// again. One with a step of its own is started by that step, on the new
// build, and a restart on top would end the app in the middle of its first
// start, where it migrates its data.
func (e *Engine) stop(ctx context.Context, plan *Plan, j *journal) error {
	key := plan.Instance.Key

	for n, step := range plan.Steps {
		unit, ok := step.resource.(runner)
		if !ok {
			continue
		}

		attrs, err := step.resource.Attrs()
		if err != nil {
			return errors.Wrap(err, "could not stop instance: %s", key)
		}

		if err := keep(ctx, j, step.resource, attrs); err != nil {
			return errors.Wrap(err, "could not stop instance: %s", key)
		}

		if err := unit.Stop(ctx); err != nil {
			return errors.Wrap(err, "could not stop instance: %s", key)
		}

		if step.Action == ActionNone {
			plan.Steps[n].restart = true
		}
	}

	return nil
}

// run takes the steps of a plan in order, waits for the app to answer and
// records the instance.
func (e *Engine) run(ctx context.Context, plan *Plan, j *journal) error {
	key := plan.Instance.Key

	instance := plan.Instance
	if plan.recorded != nil {
		instance.Resources = slices.Clone(plan.recorded.Resources)
	}

	// State holds the instance from the first moment, so a half-applied one
	// shows up in a list and can be removed.
	if err := e.state.Store(&instance); err != nil {
		return errors.Wrap(err, "could not record instance: %s", key)
	}

	if err := e.claimUnit(ctx, plan, &instance, j); err != nil {
		return err
	}

	if err := e.keepData(ctx, plan, j); err != nil {
		return err
	}

	for _, step := range plan.Steps {
		if isHook(step) {
			continue
		}

		if err := e.step(ctx, step, &instance, j); err != nil {
			return err
		}
	}

	if err := e.restart(ctx, plan, j); err != nil {
		return err
	}

	if plan.Health != "" {
		watch := &healthWatch{key: key, unit: plan.unit, url: plan.Health, login: plan.HealthLogin}

		if err := e.waitHealthy(ctx, watch, plan.HealthTimeout); err != nil {
			return err
		}
	}

	// A *HookError still records the instance as the apply left it. The
	// journal says whether the instance was there before, as it does for
	// the rollback: state holds a new one from the start of an apply that
	// was killed, and the next apply picks up its journal.
	failed := e.runHooks(ctx, plan, &instance, j.Before != nil)
	if _, ok := errors.AsType[*HookError](failed); failed != nil && !ok {
		return failed
	}

	// A remove takes resources in reverse, so they are kept in the order
	// the plan built them: the unit last, and so the first to go.
	instance.Resources = ordered(plan, instance.Resources)

	if err := e.state.Store(&instance); err != nil {
		return errors.Join(failed, errors.Wrap(err, "could not record instance: %s", key))
	}

	plan.Instance = instance

	return failed
}

// HookError is a hook that failed on an instance that was there before the
// apply, as its journal records it. A first install that a kill cut short is
// still new. The rest of the apply stands, and the hook runs again at the
// next install or repair.
//
// The app answered on what the apply changed before the hook ran. An upgrade
// may then have moved its data on, as the *arr apps do with their database,
// and a rollback would put back a version that does not know that data. A
// rollback of a new instance takes the app away instead, so a hook that fails
// there fails the install.
type HookError struct {
	Instance state.Key
	Err      error
}

func (e *HookError) Error() string {
	return "applied instance " + e.Instance.String() + ", whose hook runs again at the next install or repair: " + e.Err.Error()
}

func (e *HookError) Unwrap() error {
	return e.Err
}

// runHooks runs the hooks of a plan in order. The first that fails on an
// instance that existed before the apply stops the rest, and comes back as a
// *HookError. Any other error fails the apply.
func (e *Engine) runHooks(ctx context.Context, plan *Plan, instance *state.Instance, existed bool) error {
	for _, step := range plan.Steps {
		if !isHook(step) {
			continue
		}

		ran, err := e.hook(ctx, step, instance)

		switch {
		case err == nil:
		case ran:
			return err
		case existed:
			return &HookError{Instance: instance.Key, Err: err}
		default:
			return errors.Wrap(err, "could not apply instance: %s", instance.Key)
		}
	}

	return nil
}

func (e *Engine) step(ctx context.Context, step Step, instance *state.Instance, j *journal) error {
	key := instance.Key

	attrs, err := step.resource.Attrs()
	if err != nil {
		return errors.Wrap(err, "could not apply instance: %s", key)
	}

	recorded := state.Resource{Kind: step.Kind, ID: step.ID, Attrs: attrs}

	// A resource that needs nothing is recorded all the same. It may have
	// been there before brrito, and a remove has to know of it.
	if step.Action == ActionNone {
		return e.record(instance, recorded)
	}

	if err := keep(ctx, j, step.resource, attrs); err != nil {
		return errors.Wrap(err, "could not apply instance: %s", key)
	}

	e.listener(Event{Type: EventStep, Instance: key, Action: step.Action, Kind: step.Kind, ID: step.ID})

	if step.Action == ActionDelete || step.Action == ActionKeep {
		err = e.drop(ctx, step, instance, recorded)
	} else {
		err = e.put(ctx, step, instance, recorded)
	}

	if err != nil {
		return err
	}

	e.listener(Event{Type: EventStepDone, Instance: key, Action: step.Action, Kind: step.Kind, ID: step.ID})

	return nil
}

// isHook reports whether a step runs a hook, which waits for the app to
// answer. A hook that state no longer asks for is dropped with the rest.
func isHook(step Step) bool {
	return step.Kind == resource.KindHook && step.Action != ActionDelete
}

// hook runs the hook of a step, and records it once it ran. It says whether
// the script ran, so an error with false is the script's own, unwrapped.
//
// A hook has nothing to undo, so the journal leaves it out. State records it
// after the script and not before, as put does with a resource: a kill in
// between then runs the hook again, and never leaves one that did not run on
// record as run.
func (e *Engine) hook(ctx context.Context, step Step, instance *state.Instance) (bool, error) {
	key := instance.Key

	recorded := state.Resource{Kind: step.Kind, ID: step.ID, Attrs: jsontext.Value("{}")}

	if step.Action == ActionNone {
		return true, e.record(instance, recorded)
	}

	e.listener(Event{Type: EventStep, Instance: key, Action: step.Action, Kind: step.Kind, ID: step.ID})

	if err := step.resource.Apply(ctx); err != nil {
		return false, err //nolint:wrapcheck // runHooks wraps it, as a failed apply or a *HookError.
	}

	if err := e.record(instance, recorded); err != nil {
		return true, err
	}

	e.listener(Event{Type: EventStepDone, Instance: key, Action: step.Action, Kind: step.Kind, ID: step.ID})

	return true, nil
}

// put creates or updates the resource of a step.
func (e *Engine) put(ctx context.Context, step Step, instance *state.Instance, recorded state.Resource) error {
	// State lists a resource before it exists. A brrito that is killed between
	// the two leaves nothing on the machine that state does not know of.
	if err := e.record(instance, recorded); err != nil {
		return err
	}

	if err := step.resource.Apply(ctx); err != nil {
		return errors.Wrap(err, "could not apply instance: %s", instance.Key)
	}

	// Apply can find the machine other than the plan did, such as a package
	// that someone installed by hand since, and state follows what it did.
	attrs, err := step.resource.Attrs()
	if err != nil {
		return errors.Wrap(err, "could not apply instance: %s", instance.Key)
	}

	return e.record(instance, state.Resource{Kind: recorded.Kind, ID: recorded.ID, Attrs: attrs})
}

// drop takes the resource of a step out of the instance, which no longer
// asks for it. As in a remove without a purge, what the user made stays on
// the machine.
func (e *Engine) drop(ctx context.Context, step Step, instance *state.Instance, recorded state.Resource) error {
	if err := step.resource.Delete(ctx, false); err != nil {
		return errors.Wrap(err, "could not apply instance: %s", instance.Key)
	}

	if err := e.handOver(instance.Key, step.resource); err != nil {
		return errors.Wrap(err, "could not apply instance: %s", instance.Key)
	}

	return e.forget(instance, recorded)
}

// claimUnit puts the unit a package ships on record before any step runs.
// The scripts of the package put the unit into the boot and start it, in the
// package's step and not the unit's. With the unit in the journal as it was
// before that, and in state, an apply that fails or is killed between the
// two steps still leaves a unit that an undo or a remove stops.
func (e *Engine) claimUnit(ctx context.Context, plan *Plan, instance *state.Instance, j *journal) error {
	for _, step := range plan.Steps {
		unit, ok := step.resource.(*resource.Unit)
		if !ok || !unit.Packaged || (step.Action != ActionCreate && step.Action != ActionUpdate) {
			continue
		}

		attrs, err := unit.Attrs()
		if err != nil {
			return errors.Wrap(err, "could not apply instance: %s", instance.Key)
		}

		if err := keep(ctx, j, unit, attrs); err != nil {
			return errors.Wrap(err, "could not apply instance: %s", instance.Key)
		}

		if err := e.record(instance, state.Resource{Kind: step.Kind, ID: step.ID, Attrs: attrs}); err != nil {
			return err
		}
	}

	return nil
}

// keep writes what a resource is now into the journal, before a step
// changes it.
func keep(ctx context.Context, j *journal, r managed, attrs jsontext.Value) error {
	snapshot, err := r.Snapshot(ctx)
	if err != nil {
		return errors.Wrap(err, "could not keep %s for an undo: %s", r.Kind(), r.ID())
	}

	return j.record(r.Kind(), r.ID(), attrs, snapshot)
}

// record puts a resource into the instance's state, and writes state when
// that changed it.
func (e *Engine) record(instance *state.Instance, r state.Resource) error {
	n := slices.IndexFunc(instance.Resources, func(have state.Resource) bool {
		return have.Kind == r.Kind && have.ID == r.ID
	})

	switch {
	case n < 0:
		instance.Resources = append(instance.Resources, r)
	case bytes.Equal(instance.Resources[n].Attrs, r.Attrs):
		return nil
	default:
		instance.Resources[n] = r
	}

	if err := e.state.Store(instance); err != nil {
		return errors.Wrap(err, "could not record instance: %s", instance.Key)
	}

	return nil
}

// forget takes a resource out of the instance's state.
func (e *Engine) forget(instance *state.Instance, r state.Resource) error {
	instance.Resources = slices.DeleteFunc(instance.Resources, func(have state.Resource) bool {
		return have.Kind == r.Kind && have.ID == r.ID
	})

	if err := e.state.Store(instance); err != nil {
		return errors.Wrap(err, "could not record instance: %s", instance.Key)
	}

	return nil
}

// ordered returns the recorded resources in the order of the plan's steps.
func ordered(plan *Plan, recorded []state.Resource) []state.Resource {
	resources := make([]state.Resource, 0, len(recorded))

	for _, step := range plan.Steps {
		n := slices.IndexFunc(recorded, func(have state.Resource) bool {
			return have.Kind == step.Kind && have.ID == step.ID
		})
		if n >= 0 {
			resources = append(resources, recorded[n])
		}
	}

	return resources
}

// restart makes a running app pick up what changed around it, such as its
// config or the artifact it runs.
func (e *Engine) restart(ctx context.Context, plan *Plan, j *journal) error {
	key := plan.Instance.Key

	for n, step := range plan.Steps {
		unit, ok := step.resource.(runner)
		if !ok || step.Action == ActionDelete || step.Action == ActionKeep {
			continue
		}

		// A unit that was applied started after every step before it.
		since := plan.Steps
		if step.Action != ActionNone {
			since = plan.Steps[n+1:]
		}

		if !step.restart && !changed(since) {
			continue
		}

		attrs, err := step.resource.Attrs()
		if err != nil {
			return errors.Wrap(err, "could not restart instance: %s", key)
		}

		// The journal holds the unit from here on, which is what tells an
		// undo that the app started over on what this apply wrote.
		if err := keep(ctx, j, step.resource, attrs); err != nil {
			return errors.Wrap(err, "could not restart instance: %s", key)
		}

		e.listener(Event{Type: EventRestart, Instance: key, Kind: step.Kind, ID: step.ID})

		if err := unit.Restart(ctx); err != nil {
			return errors.Wrap(err, "could not restart instance: %s", key)
		}
	}

	return nil
}

// changed reports whether any of the steps changes what the app runs on. A
// resource that is kept changes in state alone, and a hook runs against the
// app once it is up.
func changed(steps []Step) bool {
	return slices.ContainsFunc(steps, func(step Step) bool {
		_, runs := step.resource.(runner)

		// A hook changes the app's data and not what it runs on, whether it
		// runs or state forgets it.
		if runs || step.Kind == resource.KindHook || step.Action == ActionNone || step.Action == ActionKeep {
			return false
		}

		// The proxy reads its config again as each file of it changes, and
		// an app reads nothing of its route.
		if step.Kind == resource.KindProxyFile || step.Kind == resource.KindDisabledSite {
			return false
		}

		// The proxy reads a new certificate at a reload, which the
		// certificate asks for itself, and a timer is no part of the app.
		if step.Kind == resource.KindCertificate || step.Kind == resource.KindTimer {
			return false
		}

		// A package that is there and only gets another mark in apt's
		// records is the same files as before.
		return step.Kind != resource.KindPackage || step.Action != ActionUpdate
	})
}

// waitHealthy waits until the app answers at its health URL, for the
// time the recipe gives it or the engine's own. A unit that started says
// little: the app may still be reading its config, or be about to give up on
// it.
func (e *Engine) waitHealthy(ctx context.Context, watch *healthWatch, timeout time.Duration) error {
	key := watch.key

	timeout = cmp.Or(timeout, e.healthTimeout)

	e.listener(Event{Type: EventHealthWait, Instance: key, URL: watch.url, Timeout: timeout})

	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(e.healthInterval)
	defer ticker.Stop()

	last := "it was never asked"

	for {
		up, result, err := e.checkHealth(wait, watch)
		if err != nil {
			return err
		}

		if up {
			e.listener(Event{Type: EventHealthy, Instance: key, URL: watch.url})

			return nil
		}

		if result != "" {
			last = result
		}

		select {
		case <-wait.Done():
			// The caller gave up, which is another thing than an app
			// that never answered.
			if cause := ctx.Err(); cause != nil {
				return errors.Wrap(cause, "could not wait for instance to become healthy: %s", key)
			}

			return errors.New("instance %s did not become healthy within %s: %s", key, timeout, last)

		case <-ticker.C:
		}
	}
}

// healthStarts is how many starts of an app the health wait sees before it
// gives up on one that does not stay up: the first and three restarts. With
// the unit's RestartSec of 5 seconds that takes about 15.
const healthStarts = 4

// healthWatch is what the health wait keeps from one check to the next.
type healthWatch struct {
	key  state.Key
	unit string
	url  string
	// login says the app answers a check, which gives no login, with 401.
	login bool
	// run is the run of the unit the last check found active.
	run string
	// last is the run the last check found, active or not, and starts
	// counts the runs the checks found.
	last   string
	starts int
}

// checkHealth checks the unit and asks the app once. It returns whether the
// app is up, and what the check got when it is not. A check the deadline cut
// off says nothing about the app, and returns no result.
//
// An answer counts only once an earlier check found the same run of the unit
// active, so the run has lasted at least one interval. A program that crashes
// at once is active for a moment after each start, and another program on its
// port answers in that moment. systemd names every run, so a crash and a
// restart between two checks still make a new one.
func (e *Engine) checkHealth(ctx context.Context, watch *healthWatch) (bool, string, error) {
	unit, err := e.host.UnitState(ctx, watch.unit)
	if err != nil {
		if ctx.Err() != nil {
			return false, "", nil
		}

		return false, "", errors.Wrap(err, "could not wait for instance to become healthy: %s", watch.key)
	}

	// Each start of the program is a new run. The unit starts the program
	// again however it ends, so one that crashes, or exits at once, would
	// keep the wait going to its deadline.
	if unit.InvocationID != "" && unit.InvocationID != watch.last {
		watch.last = unit.InvocationID
		watch.starts++

		if watch.starts >= healthStarts {
			return false, "", errors.New("instance %s stopped before it became healthy: unit %s started it %d times", watch.key, watch.unit, watch.starts)
		}
	}

	switch unit.Active {
	case host.UnitActive:
	case host.UnitInactive, host.UnitFailed:
		// The unit starts the program again however it ends, so one at rest
		// was stopped, or systemd gave up on starting it.
		return false, "", errors.New("instance %s stopped before it became healthy: unit %s is %s", watch.key, watch.unit, unit.Active)
	default:
		return false, "unit " + watch.unit + " is " + unit.Active, nil
	}

	before := watch.run
	watch.run = unit.InvocationID

	got := e.ask(ctx, watch.url, watch.login)
	if got.up {
		switch {
		// A systemd that named no runs would get the one check brrito made
		// before. Every systemd brrito supports names them.
		case unit.InvocationID == before:
			return true, "", nil
		case before != "":
			return false, "unit " + watch.unit + " restarted between two checks", nil
		default:
			// The first check that finds the unit active waits for the next.
			return false, "", nil
		}
	}

	if ctx.Err() != nil {
		return false, "", nil
	}

	if !got.reached {
		return false, got.text, nil
	}

	return false, watch.url + " " + got.text, nil
}

// answer is what an app said to one check of its health URL.
type answer struct {
	// reached is whether anything answered at all.
	reached bool
	// up is whether the answer is that of an app that is ready.
	up bool
	// text is the answer in words, such as "answered 503", or why there
	// was none.
	text string
}

// ask asks an app once at its health URL.
//
// An app with a port is asked over HTTP and is up when it answers 2xx, or
// 401 when login says it has every path behind a login of its own. One with
// a socket is up when it takes a connection there: the engine speaks no
// protocol but HTTP, and a program that listens is all a socket tells.
func (e *Engine) ask(ctx context.Context, url string, login bool) answer {
	if socket, ok := strings.CutPrefix(url, socketScheme); ok {
		if err := e.host.DialSocket(ctx, socket); err != nil {
			return answer{text: err.Error()}
		}

		return answer{reached: true, up: true, text: "took a connection"}
	}

	status, err := e.host.HTTPStatus(ctx, url)
	if err != nil {
		return answer{text: err.Error()}
	}

	return answer{reached: true, up: answered(status, login), text: healthAnswer(status, login)}
}

// answered reports whether a status is that of an app that is up: any 2xx,
// or a 401 from an app that has every path behind a login of its own. Such
// an app's route has no login but that one, so one that answers a check
// with anything else, a 2xx too, is not up as brrito set it up.
func answered(status int, login bool) bool {
	if login {
		return status == http.StatusUnauthorized
	}

	return status >= 200 && status < 300
}

// healthAnswer says what status an app answered a check with. An app that
// has to ask for its login and answers without it gets that said: its login
// is all that is in front of its route.
func healthAnswer(status int, login bool) string {
	answer := "answered " + strconv.Itoa(status)
	if login && status >= 200 && status < 300 {
		answer += " without the login it has to ask for"
	}

	return answer
}

// rollback puts back what a failed apply changed, and then the instance's
// state.
func (e *Engine) rollback(ctx context.Context, j *journal, key state.Key) error {
	// The journal and state stay when the undo is not complete. They are the
	// account of what is on the machine, for the next apply or a remove.
	if err := errors.Join(e.undo(ctx, j, key)...); err != nil {
		return err
	}

	// State goes back before the journal goes. A brrito that is killed in
	// between leaves state as it was and the journal for the next apply,
	// which then carries on from there. In the other order state would keep
	// what the failed apply asked for, and a repair would ask for it again.
	if j.Before != nil {
		if err := e.state.Store(j.Before); err != nil {
			return errors.Wrap(err, "could not restore state of instance: %s", key)
		}

		return e.commit(ctx, j)
	}

	// Forgetting the instance removes its directory, and the journal with it.
	if err := e.state.Delete(key); err != nil && !errors.Is(err, state.ErrNotFound) {
		return errors.Wrap(err, "could not forget instance: %s", key)
	}

	return e.commit(ctx, j)
}

type undoStep struct {
	resource managed
	snapshot jsontext.Value
}

// undone returns the resources of steps.
func undone(steps []undoStep) []managed {
	resources := make([]managed, 0, len(steps))

	for _, step := range steps {
		resources = append(resources, step.resource)
	}

	return resources
}

// undo restores every resource in the journal and returns what went wrong.
//
// The app stops first and its unit comes back last. The app then never runs
// while what it runs on moves under it, and it starts once, on what was put
// back. The data files go next, and all else in reverse, the last step
// first.
//
// When the data files cannot be put back, nothing else is. The app stays
// stopped, on the new build: started on the build from before, it would run
// on data the newer one changed, which is what the copy is there to prevent.
// The journal and the copy stay, and the journal says the files are still
// to go back, which the next apply or repair does before it starts the app.
func (e *Engine) undo(ctx context.Context, j *journal, key state.Key) []error {
	var (
		failures []error
		data     []undoStep
		steps    []undoStep
		units    []undoStep
		lost     bool
	)

	stop, cancel := context.WithTimeout(ctx, rollbackTimeout)
	defer cancel()

	for _, recorded := range slices.Backward(j.Steps) {
		r, err := e.load(state.Resource{Kind: recorded.Kind, ID: recorded.ID, Attrs: recorded.Attrs})
		if err != nil {
			failures = append(failures, err)
			lost = lost || recorded.Kind == resource.KindData

			continue
		}

		step := undoStep{resource: r, snapshot: recorded.Snapshot}

		unit, ok := r.(runner)

		switch {
		case ok:
			units = append(units, step)

			if err := unit.Stop(stop); err != nil {
				failures = append(failures, err)
			}
		case r.Kind() == resource.KindData:
			data = append(data, step)
		default:
			steps = append(steps, step)
		}
	}

	for _, step := range data {
		if err := restore(ctx, step); err != nil {
			failures = append(failures, err)
			lost = true
		}
	}

	if lost {
		if err := j.pend(true); err != nil {
			failures = append(failures, err)
		}

		return append(failures, errors.New("left instance %s stopped: its data could not be put back, and the version before would run on what the newer one made of it", key))
	}

	if err := e.sharePackages(key, undone(steps)); err != nil {
		failures = append(failures, err)
	}

	// One step that cannot be undone is no reason to leave the others.
	for _, step := range slices.Concat(steps, units) {
		if err := restore(ctx, step); err != nil {
			failures = append(failures, err)
		}
	}

	return failures
}

// restore puts one resource back, within the undo's limit. The data files
// take as long as they are large, and get no limit.
func restore(ctx context.Context, step undoStep) error {
	if step.resource.Kind() != resource.KindData {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, rollbackTimeout)
		defer cancel()
	}

	return step.resource.Restore(ctx, step.snapshot) //nolint:wrapcheck // The resource's error says what and where.
}
