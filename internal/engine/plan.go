package engine

import (
	"context"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

// What a directory or a file gets when its recipe names no permission.
const (
	defaultDirPerm  fs.FileMode = 0o755
	defaultFilePerm fs.FileMode = 0o644
)

type Action string

const (
	ActionNone   Action = "none"
	ActionCreate Action = "create"
	ActionUpdate Action = "update"
	ActionDelete Action = "delete"
	// ActionKeep is a delete that leaves the resource on the machine. It
	// holds what the user made, such as a config file that started as a
	// seed, so brrito forgets it and takes nothing away.
	ActionKeep Action = "keep"
	// ActionRun runs a hook, which runs once the app answers.
	ActionRun Action = "run"
)

func (a Action) String() string {
	return string(a)
}

// Step is one resource of an instance and what an apply does to it.
type Step struct {
	Action Action
	Kind   string
	ID     string
	// Differences say why a resource that exists needs an update.
	Differences []resource.Difference

	resource managed
	// restart is set on the step of a unit whose app has to start over, even
	// when the unit itself is as it should be.
	restart bool
}

// Plan is everything an apply would do for one instance.
type Plan struct {
	// Instance is the instance as an apply records it. Its resources are
	// filled in once the plan is applied.
	Instance state.Instance
	// Steps list every resource in the order an apply takes them, the ones
	// that need nothing included.
	Steps []Step
	// Health is the URL that answers once the app is up, empty when the
	// recipe names none.
	Health string
	// HealthLogin says a 401 there is the answer that counts, and no 2xx:
	// the app has every path behind a login of its own, and a check has
	// none to give.
	HealthLogin bool
	// HealthTimeout is how long the app gets to answer after its unit
	// started. It is zero when the recipe leaves it to the engine.
	HealthTimeout time.Duration
	// Running is the version the instance ran when the plan was made, empty
	// for a new one.
	Running string
	// HeldFrom is the newest version the instance could run, when its
	// version constraint keeps it on an older one.
	HeldFrom string
	// Secrets names the secrets the instance keeps, which `brrito secret`
	// prints. The plan holds no value of one.
	Secrets []string
	// Route is the path a proxy serves the app under, such as /autobrr/. It
	// is empty for an app with no route and on a machine with no proxy.
	Route string
	// Build is the build the instance is to run, nil for an app brrito does
	// not compile.
	Build *Build

	// recorded is the instance as state held it when the plan was made, nil
	// for a new one.
	recorded *state.Instance
	// unit is the systemd unit the instance runs as, which the health wait
	// watches.
	unit string
	// data is set when the apply changes the build an instance runs and the
	// recipe names data files: the apply copies them first.
	data *resource.Data
	// build names the build the apply puts the instance on: its directory
	// in the store, or the image of an instance in a container. It is empty
	// for an instance with no data files to copy.
	build string
	// server is where the server that reads the routes goes, for a plan of
	// a proxy.
	server string
}

// Changes reports whether an apply of the plan would change the machine.
func (p *Plan) Changes() bool {
	for _, step := range p.Steps {
		if step.Action != ActionNone {
			return true
		}
	}

	return false
}

// Plan resolves the request and compares the result with the machine. It
// changes nothing, so it is also what a dry run and a health report show.
func (e *Engine) Plan(ctx context.Context, req Request) (*Plan, error) {
	i, err := e.resolve(ctx, req)
	if err != nil {
		return nil, err
	}

	desired, err := e.desired(i)
	if err != nil {
		return nil, err
	}

	plan := &Plan{
		Instance: state.Instance{
			Key:          i.key,
			Recipe:       i.recipe.Name,
			RecipeDigest: i.recipe.Digest,
			Source:       i.source,
			Version:      i.version,
			Inputs:       i.inputs,
			Variants:     i.variants,
		},
		HeldFrom: i.heldFrom,
		Secrets:  slices.Sorted(maps.Keys(i.secrets)),
		recorded: i.recorded,
		unit:     i.unit(),
		Route:    i.routePath(),
	}

	// A custom build comes from the user and not from a lock. A recipe of a
	// package has a lock with no origin.
	if i.custom {
		plan.Instance.URL, plan.Instance.SHA256 = i.artifact.URL, i.artifact.SHA256
	} else {
		plan.Instance.LockOrigin = i.recipe.Lock.Origin
	}

	if i.built() {
		plan.Build = shown(&i.program.Build)
	}

	if i.recorded != nil {
		plan.Running = i.recorded.Version
	}

	if plan.Health, err = i.health(); err != nil {
		return nil, err
	}

	if plan.server, err = i.server(); err != nil {
		return nil, err
	}

	if i.recipe.Health != nil {
		plan.HealthTimeout = i.recipe.Health.Timeout.Or(0)
		plan.HealthLogin = i.recipe.Health.Login
	}

	if plan.Steps, err = e.steps(ctx, i, desired); err != nil {
		return nil, err
	}

	if err := e.resume(plan); err != nil {
		return nil, err
	}

	if plan.data, err = e.data(i); err != nil {
		return nil, err
	}

	// Only a recipe with data files has a copy that asks where the apply
	// is headed, and such a recipe has an artifact or an image.
	if i.recipe.Data != nil {
		plan.build = e.build(i)
	}

	return plan, nil
}

// steps compares each resource the instance needs with the machine, and adds
// a step for each one state recorded that it no longer asks for.
func (e *Engine) steps(ctx context.Context, i *instance, desired []managed) ([]Step, error) {
	steps := make([]Step, 0, len(desired))

	wanted := make(map[string]struct{}, len(desired))

	for _, r := range desired {
		change, err := r.Diff(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "could not plan instance: %s", i.key)
		}

		wanted[r.Kind()+" "+r.ID()] = struct{}{}

		// The artifact's difference names two store directories, and nothing
		// in them says which variant each one is.
		if _, ok := r.(*resource.Artifact); ok && change.Action == resource.ActionUpdate {
			built, err := e.buildChanges(i)
			if err != nil {
				return nil, err
			}

			change.Differences = slices.Concat(variantChanges(i), built, change.Differences)
		}

		steps = append(steps, Step{
			Action:      Action(change.Action),
			Kind:        r.Kind(),
			ID:          r.ID(),
			Differences: change.Differences,
			resource:    r,
		})
	}

	stale, err := e.stale(i, wanted)
	if err != nil {
		return nil, err
	}

	return append(steps, stale...), nil
}

// dataDir is where an apply keeps the copy of an instance's data files.
const dataDir = "data"

// data returns the data files to copy before the apply, or nil when it has
// none to copy: the instance is new, it keeps the build it runs, or its
// recipe names no data.
func (e *Engine) data(i *instance) (*resource.Data, error) {
	if i.recorded == nil || i.recipe.Data == nil {
		return nil, nil //nolint:nilnil // No data to copy is an answer, not an error.
	}

	changes, err := e.changesBuild(i)
	if err != nil || !changes {
		return nil, err
	}

	var (
		files = make([]string, 0, len(i.recipe.Data.Files))
		paths = make(map[string]string, len(i.recipe.Data.Files))
	)

	for _, file := range i.recipe.Data.Files {
		path, err := i.path(file, paths)
		if err != nil {
			return nil, err
		}

		files = append(files, path)
	}

	dir := filepath.Join(e.state.InstanceDir(i.key), dataDir)

	return resource.NewData(e.host, dir, files, resource.Owner{UID: i.owner.UID, GID: i.owner.GID}), nil
}

// variantChanges returns a difference for each variant whose value the
// instance changes from what state recorded. A variant that state has no
// value for is new to the recipe, and the instance ran its default.
func variantChanges(i *instance) []resource.Difference {
	if i.recorded == nil {
		return nil
	}

	var changes []resource.Difference

	for _, name := range slices.Sorted(maps.Keys(i.variants)) {
		have, ok := i.recorded.Variants[name]
		if !ok || have == i.variants[name] {
			continue
		}

		changes = append(changes, resource.Difference{Field: recipe.VarVariant(name), Have: have, Want: i.variants[name]})
	}

	return changes
}

// rereadField names the difference of a step that only tells the proxy of
// what is there.
const rereadField = "proxy"

// rereader is a file the proxy reads, or its certificate: the proxy can be
// told of one that is as it should be.
type rereader interface {
	Reread()
}

// resume marks the app for a restart when an apply of the instance was cut
// off and left its journal.
//
// The kill can come after a step wrote what the app reads and before the
// restart that would have made it read it. Every resource then looks right,
// and the app runs on what was there before. The journal is the one thing
// that knows, so a unit that needs nothing restarts all the same.
//
// A file of the proxy's, or its certificate, is the same: the kill can come
// between the write and the reload, and the proxy is another instance's unit
// as often as not. The proxy is told of each again.
func (e *Engine) resume(plan *Plan) error {
	cutOff, err := e.cutOff(plan.Instance.Key)
	if err != nil || !cutOff {
		return err
	}

	for n, step := range plan.Steps {
		if step.Action != ActionNone {
			continue
		}

		if file, ok := step.resource.(rereader); ok {
			file.Reread()

			plan.Steps[n].Action = ActionUpdate
			plan.Steps[n].Differences = append(plan.Steps[n].Differences, resource.Difference{
				Field: rereadField,
				Have:  "may not have read it in an apply that did not finish",
				Want:  "read",
			})

			continue
		}

		if _, runs := step.resource.(runner); !runs {
			continue
		}

		plan.Steps[n].Action = ActionUpdate
		plan.Steps[n].restart = true
		plan.Steps[n].Differences = append(plan.Steps[n].Differences, resource.Difference{
			Field: "process",
			Have:  "started before an apply that did not finish",
			Want:  "restarted",
		})
	}

	return nil
}

// cutOff reports whether an apply of the instance was cut off and left its
// journal.
func (e *Engine) cutOff(key state.Key) (bool, error) {
	_, err := e.host.Stat(e.journalPath(key))

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, errors.Wrap(err, "could not plan instance: %s", key)
	}

	return true, nil
}

// desired builds the resources the instance needs, in the order they have to
// exist: its secrets, the apt packages the app needs, the user it runs as
// when brrito makes one, the program, then where it keeps its data, then its
// config, the unit that starts it, its route, and last its hooks, which run
// once the app answers. An app that comes as a package has that package for
// a program, and the package's unit.
//
// The route follows the unit, so a remove takes it first: the proxy stops
// sending requests before the app stops answering them.
func (e *Engine) desired(i *instance) ([]managed, error) {
	var desired []managed

	// The secrets come first, so a remove takes them last: one that fails
	// halfway still has them on record.
	if len(i.secrets) > 0 {
		r, err := e.secretsFile(i)
		if err != nil {
			return nil, err
		}

		desired = append(desired, r)
	}

	packages, err := e.packages(i)
	if err != nil {
		return nil, err
	}

	desired = append(desired, packages...)
	desired = append(desired, e.user(i)...)
	desired = append(desired, e.program(i)...)

	config, err := e.proxyConfig(i)
	if err != nil {
		return nil, err
	}

	desired = append(desired, config...)

	owner := resource.Owner{UID: i.owner.UID, GID: i.owner.GID}
	paths := make(map[string]string, len(i.recipe.Dirs)+len(i.recipe.Files))

	for _, dir := range i.recipe.Dirs {
		path, err := i.path(dir.Path, paths)
		if err != nil {
			return nil, err
		}

		perm := resource.Perm(dir.Perm.Or(defaultDirPerm))

		desired = append(desired, resource.NewDir(e.host, path, perm, owner))
	}

	for _, file := range i.recipe.Files {
		r, err := e.file(i, file, owner, paths)
		if err != nil {
			return nil, err
		}

		desired = append(desired, r)
	}

	service, err := e.service(i)
	if err != nil {
		return nil, err
	}

	desired = append(desired, service...)

	tls, err := e.tlsConfig(i)
	if err != nil {
		return nil, err
	}

	desired = append(desired, tls...)

	route, err := e.route(i)
	if err != nil {
		return nil, err
	}

	desired = append(desired, route...)

	hooks, err := e.hooks(i)
	if err != nil {
		return nil, err
	}

	return append(desired, hooks...), nil
}

// userHomePerm keeps the home of an app's own user to that user and its
// group. A proxy keeps the keys of its certificates there.
const userHomePerm resource.Perm = 0o750

// user builds the user an app with no owner runs as, and its home, for a
// recipe that has brrito make one. The user comes first, and goes last: on a
// purge the home goes while its owner still has a name.
//
// The home is the user's, whose numbers no plan of a first install knows,
// so it finds its owner as it is made. It holds what the app got from
// others and cannot ask for twice, such as a certificate, so it outlives
// an apply that failed after the app started, and a remove. A purge takes
// it.
func (e *Engine) user(i *instance) []managed {
	u := i.recipe.User
	if u == nil {
		return nil
	}

	home := resource.NewLastingDir(e.host, u.Home, userHomePerm, resource.Owner{}).OwnedLater(func() (resource.Owner, error) {
		found, err := e.host.LookupUser(u.Name)

		return resource.Owner{UID: found.UID, GID: found.GID}, err //nolint:wrapcheck // The directory says whose owner it could not find.
	})

	return []managed{resource.NewUser(e.host, e.host, u.Name, u.Home), home}
}

// program builds what holds the app's program: the image of an instance in
// a container, or the build in the store with the link to it. An app from a
// package has its package for one.
func (e *Engine) program(i *instance) []managed {
	switch {
	case i.contained():
		return []managed{resource.NewImage(e.pulls, i.version, i.image.Image, i.image.Digest)}
	case i.recipe.Packaged():
		return nil
	}

	if i.built() {
		return []managed{resource.NewBuiltArtifact(e.host, e.link(i.key), *i.program, e.compile(i))}
	}

	return []managed{resource.NewArtifact(e.host, e.store, e.link(i.key), i.storeArtifact())}
}

// dir is the directory in the store of what a native instance runs.
func (e *Engine) dir(i *instance) string {
	if i.built() {
		return i.program.Dir
	}

	return e.store.Dir(i.storeArtifact())
}

// service builds the unit the instance runs as: the one its package ships,
// or one brrito writes. A recipe without a service has none.
func (e *Engine) service(i *instance) ([]managed, error) {
	if i.contained() {
		unit, err := e.containerUnit(i)
		if err != nil {
			return nil, err
		}

		return []managed{unit}, nil
	}

	switch {
	case i.recipe.Service == nil:
		return nil, nil
	case i.recipe.Service.Unit != "":
		return []managed{resource.NewPackagedUnit(e.host, i.unit())}, nil
	}

	text, err := i.unitText()
	if err != nil {
		return nil, err
	}

	return []managed{resource.NewUnit(e.host, e.host, i.unit(), []byte(text))}, nil
}

// hooks builds the recipe's hooks, each of which runs as the instance's
// owner with the environment the recipe declares.
func (e *Engine) hooks(i *instance) ([]managed, error) {
	hooks := i.recipe.Hooks.Each()
	resources := make([]managed, 0, len(hooks))

	for _, name := range slices.Sorted(maps.Keys(hooks)) {
		hook := hooks[name]
		env := make([]string, 0, len(hook.Env))

		for _, key := range slices.Sorted(maps.Keys(hook.Env)) {
			value, err := recipe.Render(hook.Env[key], i.values)
			if err != nil {
				return nil, errors.Wrap(err, "could not render env %s of hook %s of recipe: %s", key, name, i.recipe.Name)
			}

			env = append(env, key+"="+value)
		}

		ran := i.recorded != nil && slices.ContainsFunc(i.recorded.Resources, func(r state.Resource) bool {
			return r.Kind == resource.KindHook && r.ID == name
		})

		resources = append(resources, resource.NewHook(e.host, name, resource.HookScript{
			Script:  i.recipe.Scripts[hook.Script],
			User:    i.owner,
			Env:     env,
			Timeout: hookTimeout,
			Secrets: i.secretValues(),
		}, ran))
	}

	return resources, nil
}

func (e *Engine) file(i *instance, file recipe.File, owner resource.Owner, paths map[string]string) (*resource.File, error) {
	path, err := i.path(file.Path, paths)
	if err != nil {
		return nil, err
	}

	content, err := recipe.RenderFile(i.recipe.Templates[file.Template], file.Format, i.values)
	if err != nil {
		return nil, errors.Wrap(err, "could not render template %s of recipe: %s", file.Template, i.recipe.Name)
	}

	mode := resource.ModeManaged
	if file.Mode == recipe.FileModeSeed {
		mode = resource.ModeSeed
	}

	perm := resource.Perm(file.Perm.Or(defaultFilePerm))

	return resource.NewFile(e.host, path, []byte(content), mode, perm, owner), nil
}

// path renders a path from the recipe and refuses one that leaves the
// instance's config directory. A recipe's path starts there by the schema,
// and an input with `..` in it could still lead out. brrito writes as root, so
// that would let an input pick any place on the machine.
//
// It also refuses a path that another one of the recipe's already rendered
// to, which paths records. Two resources on one path would each undo the
// other, and no apply would settle.
func (i *instance) path(text string, paths map[string]string) (string, error) {
	rendered, err := recipe.Render(text, i.values)
	if err != nil {
		return "", errors.Wrap(err, "could not render path '%s' of recipe: %s", text, i.recipe.Name)
	}

	path := filepath.Clean(rendered)
	dir := i.configDir()

	if path != dir && !strings.HasPrefix(path, dir+string(filepath.Separator)) {
		return "", errors.New("path '%s' of recipe %s leads out of the config directory: %s", text, i.recipe.Name, path)
	}

	if other, ok := paths[path]; ok {
		return "", errors.New("paths '%s' and '%s' of recipe %s both lead to %s", other, text, i.recipe.Name, path)
	}

	paths[path] = text

	return path, nil
}

// socketScheme starts the health URL of an app that answers on a Unix
// socket, with the socket's path after it.
const socketScheme = "unix://"

// socketPathMax is the longest path a Unix socket can have on Linux: the
// 108 bytes of sun_path, less the zero at its end.
const socketPathMax = 107

// health returns the URL the app answers on once it is up: an http one on
// loopback, or unix:// and the path of a socket.
func (i *instance) health() (string, error) {
	if i.recipe.Health == nil {
		return "", nil
	}

	if i.recipe.Health.Socket != "" {
		socket, err := recipe.Render(i.recipe.Health.Socket, i.values)
		if err != nil {
			return "", errors.Wrap(err, "could not render health socket of recipe: %s", i.recipe.Name)
		}

		// The app could not make such a socket, and would say so in words
		// of its own, in its log, after the install waited for it.
		if len(socket) > socketPathMax {
			return "", errors.Invalid("instance %s would answer on the socket %s, a path of %d bytes, and a socket's takes %d at most: it needs a shorter name, or an owner with a shorter home", i.key, socket, len(socket), socketPathMax)
		}

		return socketScheme + socket, nil
	}

	port, err := recipe.Render(i.recipe.Health.Port, i.values)
	if err != nil {
		return "", errors.Wrap(err, "could not render health port of recipe: %s", i.recipe.Name)
	}

	// The path starts with the base URL for an app that answers under it.
	path, err := recipe.Render(i.recipe.Health.HTTP, i.values)
	if err != nil {
		return "", errors.Wrap(err, "could not render health path of recipe: %s", i.recipe.Name)
	}

	return "http://127.0.0.1:" + port + path, nil
}

// stale returns a step for every resource state recorded that the instance
// no longer asks for, such as a file a newer recipe dropped. The step deletes
// the resource, or keeps it when it holds what the user made. The last one
// recorded goes first.
func (e *Engine) stale(i *instance, wanted map[string]struct{}) ([]Step, error) {
	if i.recorded == nil {
		return nil, nil
	}

	var (
		steps     []Step
		resources []managed
	)

	for _, recorded := range slices.Backward(i.recorded.Resources) {
		if _, ok := wanted[recorded.Kind+" "+recorded.ID]; ok {
			continue
		}

		r, err := e.load(recorded)
		if err != nil {
			return nil, err
		}

		resources = append(resources, r)
		steps = append(steps, Step{
			Action:   dropAction(r, false),
			Kind:     recorded.Kind,
			ID:       recorded.ID,
			resource: r,
		})
	}

	if err := e.sharePackages(i.key, resources); err != nil {
		return nil, err
	}

	return steps, nil
}

// dropAction is what taking a resource out of an instance does to it.
func dropAction(r managed, purge bool) Action {
	if r.Stays(purge) {
		return ActionKeep
	}

	return ActionDelete
}

// build names the build the instance is to run: its directory in the
// store, or its image.
func (e *Engine) build(i *instance) string {
	if i.contained() {
		return i.reference()
	}

	return e.dir(i)
}

// changesImage is changesBuild for an instance in a container. What says
// which build it runs is its unit's file, which names the image, where a
// native instance has its link.
func (e *Engine) changesImage(i *instance) (bool, error) {
	want := i.reference()

	content, err := e.host.ReadFile(resource.QuadletPath(i.unit()))
	if err == nil {
		return resource.QuadletImage(content) != want, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return false, errors.Wrap(err, "could not plan instance: %s", i.key)
	}

	for _, recorded := range i.recorded.Resources {
		if recorded.Kind != resource.KindImage {
			continue
		}

		loaded, err := e.load(recorded)
		if err != nil {
			return false, err
		}

		if image, ok := loaded.(*resource.Image); ok && image.Reference() != want {
			return true, nil
		}
	}

	return false, nil
}

// changesBuild reports whether the apply moves the instance's link to
// another build.
//
// It goes by where the link points and not by the version state recorded. A
// custom build, or other variants, is other code under the same version. And
// an apply that was cut off left its version and its artifact in state from
// before the link moved, so state can name a build the app never ran.
//
// With no link there is nothing to say what the app ran last, and the
// artifact state recorded is the best account of it.
func (e *Engine) changesBuild(i *instance) (bool, error) {
	if i.contained() {
		return e.changesImage(i)
	}

	want := e.dir(i)

	target, err := e.host.Readlink(e.link(i.key))
	if err == nil {
		return target != want, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return false, errors.Wrap(err, "could not plan instance: %s", i.key)
	}

	for _, recorded := range i.recorded.Resources {
		if recorded.Kind != resource.KindArtifact {
			continue
		}

		loaded, err := e.load(recorded)
		if err != nil {
			return false, err
		}

		if artifact, ok := loaded.(*resource.Artifact); ok && artifact.Dir != want {
			return true, nil
		}
	}

	return false, nil
}

// load builds a resource from what state recorded of it.
func (e *Engine) load(recorded state.Resource) (managed, error) {
	var (
		r   managed
		err error
	)

	switch recorded.Kind {
	case resource.KindArtifact:
		r, err = resource.LoadArtifact(e.host, e.store, recorded.ID, recorded.Attrs)
	case resource.KindImage:
		r, err = resource.LoadImage(e.pulls, recorded.ID, recorded.Attrs)
	case resource.KindDir:
		r, err = resource.LoadDir(e.host, recorded.ID, recorded.Attrs)
	case resource.KindFile:
		r, err = resource.LoadFile(e.host, recorded.ID, recorded.Attrs)
	case resource.KindUnit:
		r, err = resource.LoadUnit(e.host, e.host, recorded.ID, recorded.Attrs)
	case resource.KindPackage:
		r, err = resource.LoadPackage(e.host, recorded.ID, recorded.Attrs)
	case resource.KindHook:
		r, err = resource.LoadHook(recorded.ID, recorded.Attrs)
	case resource.KindProxyFile:
		r, err = resource.LoadProxyFile(e.host, e.host, e.proxyCheck, recorded.ID, recorded.Attrs)
	case resource.KindDisabledSite:
		r, err = resource.LoadDisabledSite(e.host, e.host, e.proxyCheck, recorded.ID, recorded.Attrs)
	case resource.KindCertificate:
		r, err = resource.LoadCertificate(e.host, e.host, e.proxyCheck, recorded.ID, recorded.Attrs)
	case resource.KindTimer:
		r, err = resource.LoadTimer(e.host, e.host, recorded.ID, recorded.Attrs)
	case resource.KindData:
		r, err = resource.LoadData(e.host, recorded.ID, recorded.Attrs)
	case resource.KindUser:
		r, err = resource.LoadUser(e.host, e.host, recorded.ID, recorded.Attrs)
	default:
		return nil, errors.New("state holds a resource of kind '%s', which this brrito does not know", recorded.Kind)
	}

	if err != nil {
		return nil, errors.Wrap(err, "could not read state")
	}

	return r, nil
}
