package engine

import (
	"cmp"
	"context"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/secret"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// currentLink is the instance's pointer at the artifact it runs.
	currentLink = "current"

	// customVersion names a custom build whose request gave it no name.
	customVersion = "custom"

	// lowestPort is the first port an app can bind without being root.
	lowestPort  = 1024
	highestPort = 65535
	// firstFreePort is where the search starts for a port input that names
	// no port of its own. It sits below the range the kernel hands out for
	// outgoing connections, so a restart finds the port free again.
	firstFreePort = 10000
)

// Request is what a user asks for: an app, for whom, and how it differs from
// the recipe's defaults.
type Request struct {
	Recipe string
	// Owner is the user the app runs as. An app that is installed once for
	// the machine takes none, and no Name. One of those that comes as a
	// package takes no Version, URL or SHA256 either.
	Owner string
	// Name defaults to the recipe's name. A second instance of an app needs
	// one of its own.
	Name string
	// Source is the kind of source the instance runs from, one its recipe
	// declares: a download, an image, which runs in a container, or a build,
	// which brrito compiles on the machine. With none, an instance keeps the
	// one it runs from and a new one takes the recipe's default. An instance
	// never moves from one to another.
	Source string
	// Version is a constraint: a version, a line of them such as 5.1, or
	// latest, which none also means. An instance keeps the version it runs
	// while that is within the constraint, and otherwise gets the newest
	// within it that the lock pins for the machine and the variants.
	Version string
	// Upgrade moves an instance to the newest version within the constraint.
	// It never moves one to an older version, and it leaves a custom build
	// and an app from a package as they are.
	Upgrade bool
	// Set overrides the recipe's defaults by name, for inputs and variants
	// alike, as --set does. A recipe never uses one name for both.
	Set map[string]string
	// URL names a custom build in place of the lock's download: an https
	// URL, or an absolute path to a file on the machine. SHA256 pins it.
	// Version is then a name for the build, and the variants say what it was
	// built with. An instance brrito builds itself takes neither.
	URL    string
	SHA256 string
	// Secrets gives secrets by name, as --secret-file does. A name the
	// recipe does not declare is an error.
	Secrets map[string]string
	// SecretEnv holds the secrets the environment gives, by name, which
	// Secrets wins over. One the recipe does not declare is left alone, and
	// so is one the instance keeps, since the environment can be set for
	// more than one app.
	SecretEnv map[string]string
	// Provided names capabilities to take as provided, whatever is
	// installed. A dry run of several instances sets it for one whose
	// provider is planned ahead of it, and so is not on the machine yet.
	Provided []string
	// Ahead holds the instances of the same owner that a dry run plans
	// ahead of this one, by name, with what the recipe of each provides. An
	// input that names one of them is held to it.
	Ahead map[string][]string
	// Proxy names the recipe of the proxy among what Provided stands for.
	// brrito ships more than one kind, and a dry run shows the route as the
	// kind that is planned writes it. With none, it is the first proxy of
	// the catalog. A request for another proxy than the one named is
	// refused, as it is on a machine that has that one.
	Proxy string
	// Leaving names instances that are about to be removed. A proxy among
	// them serves no route of this one. The remove of a proxy sets it for
	// the apps it serves, and a dry run for a file that drops instances.
	Leaving []state.Key

	// asRuns resolves an instance from a build as state has it, whatever is
	// among its patches now. What only asks where the app answers sets it.
	asRuns bool
}

// instance is a request resolved against the recipe, the machine and what
// state holds of an earlier apply.
type instance struct {
	// asRuns is the request's: the build is the one state recorded.
	asRuns bool
	// ahead is the request's: the instances of the same owner that are
	// planned ahead of this one, and what each provides.
	ahead map[string][]string

	key    state.Key
	recipe *recipe.Recipe
	// source is the kind of source the instance runs from, which the
	// recipe's default can differ from.
	source string
	// owner is the user the app runs as, and the zero user for an app that
	// is installed once for the machine.
	owner    host.User
	version  string
	variants map[string]string
	artifact recipe.Artifact
	// image is the image an instance in a container runs, and dataRoot the
	// directory with its owner's data, which the container sees at the same
	// path.
	image    recipe.LockImage
	dataRoot string
	// custom is set for a build the user gave, whose URL and sha256 state
	// keeps with the instance.
	custom bool
	// builder is the builder an instance from a build is compiled on, and
	// patchDir the directory with its user's patches.
	builder  string
	patchDir string
	// spec is the build the lock pins sources for. An instance that runs on
	// from what state recorded, on a version the lock dropped, has none.
	spec *build.Spec
	// program is the build the instance runs, as its artifact keeps it.
	program *resource.BuiltArtifact
	// heldFrom is the newest version the instance could run, when its
	// version constraint keeps it on an older one.
	heldFrom string
	format   store.Format
	// bins are the executables in the artifact, from the recipe or, for a
	// version its lock no longer lists, from what state recorded.
	bins []string
	// extras are the downloads the artifact holds beside its own, from the
	// lock or, as bins, from what state recorded.
	extras []store.Extra
	inputs map[string]string
	// values are the template variables.
	values map[string]string
	// secrets are the secrets the instance keeps, by name.
	secrets map[string]secret.Secret
	// recorded is the instance as state has it, nil for a new one.
	recorded *state.Instance
	// proxy is the recipe of the proxy that serves the instance's route, nil
	// when the recipe has no route or the machine no proxy.
	proxy *recipe.Recipe
	// basicAuth says whether the proxy's login is in front of the route, as
	// "true" or "false". It is empty for a recipe with no route, and for
	// one whose app asks for a login of its own.
	basicAuth string
}

func (e *Engine) resolve(ctx context.Context, req Request) (*instance, error) {
	r, err := e.recipes.FindByName(req.Recipe)
	if err != nil {
		if errors.Is(err, catalog.ErrNotFound) {
			return nil, errors.MarkInvalid(err)
		}

		return nil, err //nolint:wrapcheck // The catalog's error names the recipe, and a wrap would say it twice.
	}

	if r.Machine() {
		return e.resolveMachine(ctx, r, req)
	}

	return e.resolveOwned(ctx, r, req)
}

// resolveOwned resolves a request for an app that runs as a user.
func (e *Engine) resolveOwned(ctx context.Context, r *recipe.Recipe, req Request) (*instance, error) {
	// brrito never guesses who an app belongs to.
	if req.Owner == "" {
		return nil, errors.Invalid("recipe %s runs as a user, and no owner was given", r.Name)
	}

	key := state.Key{Owner: req.Owner, Name: cmp.Or(req.Name, r.Name)}
	if err := key.Validate(); err != nil {
		return nil, errors.MarkInvalid(errors.Wrap(err, "could not use instance name"))
	}

	recorded, source, err := e.recordedOwned(r, key, req.Source)
	if err != nil {
		return nil, err
	}

	// What a build requires beside this depends on its builder, which
	// pickBuilder checks once the variants say which builders run.
	if err := e.checkRequires(r, source, key, recorded, req.Provided); err != nil {
		return nil, err
	}

	owner, err := e.owner(key)
	if err != nil {
		return nil, err
	}

	i := &instance{
		asRuns:   req.asRuns,
		ahead:    req.Ahead,
		key:      key,
		recipe:   r,
		source:   source,
		owner:    owner,
		recorded: recorded,
	}

	set, err := e.resolveRoute(i, req)
	if err != nil {
		return nil, err
	}

	if set, err = e.resolveDataRoot(i, set); err != nil {
		return nil, err
	}

	set, builder, err := e.resolveBuildSettings(i, set)
	if err != nil {
		return nil, err
	}

	inputs, variants, err := splitSet(r, set)
	if err != nil {
		return nil, err
	}

	// The variants come first: which version is the newest depends on
	// which ones upstream built for them.
	if i.variants, err = i.resolveVariants(variants); err != nil {
		return nil, err
	}

	if err := e.pickBuilder(i, builder, req.Provided); err != nil {
		return nil, err
	}

	if err := e.resolveProgram(i, req); err != nil {
		return nil, err
	}

	if i.inputs, err = e.resolveInputs(ctx, i, inputs); err != nil {
		return nil, err
	}

	e.setValues(i)
	i.setRoute()
	i.setDataRoot()
	e.setBuild(i)

	return i, e.finish(i, req)
}

// finish gives an owner's instance what comes last, once its other values
// are set: the values of the machine's release, and its secrets.
func (e *Engine) finish(i *instance, req Request) error {
	if err := e.setRelease(i); err != nil {
		return err
	}

	return e.resolveSecrets(i, req)
}

// setValues gives an owner's instance the values its recipe's templates
// are rendered with.
func (e *Engine) setValues(i *instance) {
	i.values = map[string]string{
		recipe.VarInstance:  i.key.Name,
		recipe.VarOwner:     i.key.Owner,
		recipe.VarHome:      i.owner.Home,
		recipe.VarConfigDir: i.configDir(),
		recipe.VarVersion:   i.version,
	}

	// An instance in a container has no program on the machine. A recipe
	// with an image keeps the variable out of all the two kinds share.
	if !i.contained() {
		i.values[recipe.VarBin] = filepath.Join(e.link(i.key), "bin")
		i.values[recipe.VarFiles] = filepath.Join(e.link(i.key), "files")

		for _, name := range i.recipe.Source.ExtraNames() {
			i.values[recipe.VarExtra(name)] = filepath.Join(e.link(i.key), store.ExtraDir(name))
		}
	}

	for name, value := range i.inputs {
		i.values[recipe.VarInput(name)] = value

		// The instance an input names is the same owner's, so its config
		// directory is beside this one's.
		if i.recipe.Inputs[name].Type == recipe.InputTypeInstance {
			i.values[recipe.VarConfigDirOf(name)] = configDir(i.owner, value)
		}
	}

	for name, value := range i.variants {
		i.values[recipe.VarVariant(name)] = value
	}
}

// contained reports whether the instance runs in a container.
func (i *instance) contained() bool {
	return i.source == recipe.SourceImage
}

// recordedOwned returns what is recorded of an owner's instance, nil for a
// new one, and the kind of source it runs from.
func (e *Engine) recordedOwned(r *recipe.Recipe, key state.Key, asked string) (*state.Instance, string, error) {
	if err := e.nameFree(key); err != nil {
		return nil, "", err
	}

	recorded, err := e.recorded(key, r)
	if err != nil {
		return nil, "", err
	}

	if err := e.checkRelease(r, recorded); err != nil {
		return nil, "", err
	}

	source, err := e.sourceOf(r, key, recorded, asked)
	if err != nil {
		return nil, "", err
	}

	return recorded, source, nil
}

// checkRelease refuses a new instance of a recipe on a release the recipe
// says it does not install on, before the engine changes anything.
//
// An instance that is there is left to its owner, upgrades included: it was
// installed when the recipe took the release, and refusing it would only
// keep brrito from reporting on it, repairing it and taking its route away.
// Once removed it does not install again.
//
// The table names releases, so a machine whose release brrito cannot read is
// refused no more than one whose release the table does not name.
func (e *Engine) checkRelease(r *recipe.Recipe, recorded *state.Instance) error {
	if recorded != nil || len(r.Unsupported) == 0 {
		return nil
	}

	release, err := e.release()
	if err != nil {
		return nil //nolint:nilerr // A release that cannot be read is one the recipe does not name.
	}

	if reason, ok := r.Unsupported[release]; ok {
		return errors.Invalid("recipe %s does not install on %s: %s", r.Name, release, reason)
	}

	return nil
}

// sourceOf returns the kind of source an owner's instance runs from: the
// one the request names, then the one the instance runs from, then the
// recipe's default.
//
// An instance stays on the kind it runs from, whatever the recipe's default
// has become. Moving one to another kind would change what holds its
// program, its unit and the paths its app sees, all at once, with data on
// the way that an undo has to put back. So a request that names another
// kind is refused, and the way there is a remove and an install, which keeps
// the config directory.
func (e *Engine) sourceOf(r *recipe.Recipe, key state.Key, recorded *state.Instance, asked string) (string, error) {
	if recorded == nil {
		if err := checkSource(r, asked); err != nil {
			return "", err
		}

		return cmp.Or(asked, r.Source.Default), nil
	}

	running := r.RanFrom(recorded.Source)

	// An entry that names the kind the instance runs from asks for nothing
	// new, and gets the answer below when the recipe has dropped the kind.
	if asked != "" && asked != running {
		if err := checkSource(r, asked); err != nil {
			return "", err
		}

		if err := e.checkMove(r, key, running, asked); err != nil {
			return "", err
		}

		return "", errors.Invalid("instance %s runs from the recipe's %s source, and brrito moves no instance to another: remove it and install it with --source %s, which keeps its config directory", key, running, asked)
	}

	if !slices.Contains(r.Source.Kinds(), running) {
		return "", errors.Invalid("instance %s runs from the %s source, which recipe %s no longer has: remove it and install it again, which keeps its config directory", key, running, r.Name)
	}

	return running, nil
}

// checkSource refuses a kind of source the recipe does not declare.
func checkSource(r *recipe.Recipe, asked string) error {
	kinds := r.Source.Kinds()

	if asked != "" && !slices.Contains(kinds, asked) {
		return errors.Invalid("recipe %s has no source '%s': it has %s", r.Name, asked, strings.Join(kinds, " and "))
	}

	return nil
}

// resolveMachine resolves a request for an app that is installed once for the
// whole machine: one that comes as a package, or one that runs as a user of
// its own. It has one instance, named after its recipe, and no owner. apt
// picks the version of a package, so the request can name none. Only a
// proxy declares what a user could set: the login in front of the routes,
// and the name it serves https under.
func (e *Engine) resolveMachine(ctx context.Context, r *recipe.Recipe, req Request) (*instance, error) {
	key := state.Key{Name: r.Name}

	recorded, err := e.checkMachine(r, key, req)
	if err != nil {
		return nil, err
	}

	// A recipe that declares no input refuses anything set here, by its
	// name. No machine recipe has a variant.
	inputs, _, err := splitSet(r, req.Set)
	if err != nil {
		return nil, err
	}

	// An app of the machine has one kind of source, which is its default.
	i := &instance{
		key:      key,
		recipe:   r,
		source:   r.Source.Default,
		recorded: recorded,
		values:   map[string]string{recipe.VarInstance: key.Name},
	}

	// An app brrito downloads has a version from the lock, or a build of the
	// user's, as an owner's app has.
	if !r.Packaged() {
		if err := e.resolveProgram(i, req); err != nil {
			return nil, err
		}

		i.values[recipe.VarBin] = filepath.Join(e.link(key), "bin")
		i.values[recipe.VarFiles] = filepath.Join(e.link(key), "files")
		i.values[recipe.VarVersion] = i.version
	}

	if err := e.setRelease(i); err != nil {
		return nil, err
	}

	if err := e.resolveLogin(ctx, i, inputs); err != nil {
		return nil, err
	}

	// A secret the recipe does not declare is refused when given.
	if err := e.resolveSecrets(i, req); err != nil {
		return nil, err
	}

	return i, nil
}

// checkMachine checks a request for an app of the machine against what such
// an app takes and against the instances that are there, and returns what
// is recorded of its own.
func (e *Engine) checkMachine(r *recipe.Recipe, key state.Key, req Request) (*state.Instance, error) {
	if err := checkSource(r, req.Source); err != nil {
		return nil, err
	}

	switch {
	case req.Owner != "":
		return nil, errors.Invalid("recipe %s is installed once for the machine, and takes no owner", r.Name)
	case req.Name != "" && req.Name != r.Name:
		return nil, errors.Invalid("recipe %s is installed once for the machine, as %s, and takes no other name", r.Name, r.Name)
	case r.Packaged() && (req.Version != "" || req.URL != "" || req.SHA256 != ""):
		return nil, errors.Invalid("recipe %s installs the package %s in the version this machine's release ships, and takes no version, url or sha256", r.Name, r.Source.Package.Name)
	}

	if err := e.nameFree(key); err != nil {
		return nil, err
	}

	recorded, err := e.recorded(key, r)
	if err != nil {
		return nil, err
	}

	if err := e.checkRelease(r, recorded); err != nil {
		return nil, err
	}

	if err := e.checkRequires(r, r.Source.Default, key, recorded, req.Provided); err != nil {
		return nil, err
	}

	if err := e.checkOneProxy(r, key, recorded, req); err != nil {
		return nil, err
	}

	return recorded, nil
}

// splitSet sorts what the user set into inputs and variants.
func splitSet(r *recipe.Recipe, set map[string]string) (inputs, variants map[string]string, err error) {
	inputs = make(map[string]string, len(set))
	variants = make(map[string]string, len(set))

	// In name order, so a request with two unknown names fails on the same
	// one each time.
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if _, ok := r.Inputs[name]; ok {
			inputs[name] = set[name]

			continue
		}

		if _, ok := r.Variants[name]; ok {
			variants[name] = set[name]

			continue
		}

		return nil, nil, errors.Invalid("recipe %s has no input or variant '%s'", r.Name, name)
	}

	return inputs, variants, nil
}

// resolveVariants picks the value of each variant: what the request sets,
// and otherwise what the instance keeps.
func (i *instance) resolveVariants(asked map[string]string) (map[string]string, error) {
	variants := i.keptVariants()

	// splitSet let through only the variants the recipe declares.
	for _, name := range slices.Sorted(maps.Keys(asked)) {
		variant, value := i.recipe.Variants[name], asked[name]

		// The value the instance runs can be named even when the recipe no
		// longer lists it, as the version it runs can.
		if !slices.Contains(variant.Values, value) && value != variants[name] {
			return nil, errors.Invalid("variant '%s' is '%s' and has to be one of %s", name, value, strings.Join(variant.Values, ", "))
		}

		variants[name] = value
	}

	return variants, nil
}

// keptVariants returns the value of each variant when the request leaves it
// alone: what state recorded, then the recipe's default.
//
// A recorded value the recipe no longer lists is kept. The instance then
// runs on what state recorded of its artifact, as it does for a version the
// lock no longer lists. An instance installed before the recipe had a
// variant takes its default, which names the build the recipe shipped until
// then.
func (i *instance) keptVariants() map[string]string {
	if len(i.recipe.Variants) == 0 {
		return nil // No variants, which state records as none at all.
	}

	variants := make(map[string]string, len(i.recipe.Variants))

	for name, variant := range i.recipe.Variants {
		value, ok := "", false
		if i.recorded != nil {
			value, ok = i.recorded.Variants[name]
		}

		if !ok {
			value = variant.Default
		}

		variants[name] = value
	}

	return variants
}

// owner looks up the user an instance runs as, and refuses one it cannot run
// as.
func (e *Engine) owner(key state.Key) (host.User, error) {
	owner, err := e.host.LookupUser(key.Owner)
	if errors.Is(err, host.ErrUserNotFound) {
		return host.User{}, errors.MarkInvalid(errors.Wrap(err, "could not find owner of instance: %s", key))
	}

	if err != nil {
		return host.User{}, errors.Wrap(err, "could not find owner of instance: %s", key)
	}

	if owner.UID == 0 {
		return host.User{}, errors.Invalid("instance %s would run as root, and apps do not run as root", key)
	}

	// The config directory is made from the home, and brrito works as root. A
	// home that is not a path of its own would put the app's files into the
	// directory brrito runs in, or at the top of the file system.
	if !filepath.IsAbs(owner.Home) || filepath.Clean(owner.Home) == "/" {
		return host.User{}, errors.Invalid("owner %s has the home directory '%s', and an instance needs one of its own", key.Owner, owner.Home)
	}

	return owner, nil
}

// nameFree refuses a name that another owner's instance has. The unit is
// named after the instance alone, so the two would share one unit file.
func (e *Engine) nameFree(key state.Key) error {
	keys, err := e.state.List()
	if err != nil {
		return errors.Wrap(err, "could not list instances")
	}

	for _, other := range keys {
		if other.Name == key.Name && other.Owner != key.Owner {
			return errors.Invalid("instance name '%s' is taken by %s, and a name can be used once on a machine", key.Name, other)
		}
	}

	return nil
}

// recorded returns what state holds of the instance, or nil for a new one.
func (e *Engine) recorded(key state.Key, r *recipe.Recipe) (*state.Instance, error) {
	recorded, err := e.state.FindByKey(key)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, nil //nolint:nilnil // No state is the answer for a new instance.
		}

		return nil, errors.Wrap(err, "could not read instance: %s", key)
	}

	if recorded.Recipe != r.Name {
		return nil, errors.Invalid("instance %s is an install of %s and not of %s", key, recorded.Recipe, r.Name)
	}

	return recorded, nil
}

// link is the instance's `current` symlink. The unit runs through it, so
// moving the link is all it takes to change the version.
func (e *Engine) link(key state.Key) string {
	return filepath.Join(e.state.InstanceDir(key), currentLink)
}

// configDir is where the app keeps its config and data.
func (i *instance) configDir() string {
	return configDir(i.owner, i.key.Name)
}

// configDir is where an instance of an owner keeps its config and data.
func configDir(owner host.User, name string) string {
	return filepath.Join(owner.Home, ".config", name)
}

// unitName is the systemd unit brrito writes for an instance. The prefix keeps
// brrito's units apart from the ones other installers left on the machine.
func unitName(key state.Key) string {
	return "brrito-" + key.Name + ".service"
}

// unit is the systemd unit the instance runs as: the one its package ships,
// or the one brrito writes. It is empty for an app with no service.
func (i *instance) unit() string {
	switch {
	// A container's unit has the name a native instance's has.
	case i.contained():
		return unitName(i.key)
	case i.recipe.Service == nil:
		return ""
	case i.recipe.Service.Unit != "":
		return i.recipe.Service.Unit
	default:
		return unitName(i.key)
	}
}

// resolveProgram picks what the instance runs: a custom build the request
// names, the custom build it runs, or a version from the lock. An upgrade
// keeps a custom build, whatever version the request names: only a URL or an
// install with a version moves an instance off one.
func (e *Engine) resolveProgram(i *instance, req Request) error {
	switch {
	// brrito compiles the sources the lock pins, and no others.
	case i.built() && (req.URL != "" || req.SHA256 != ""):
		return errors.Invalid("instance %s is built from the sources the recipe's lock pins, and takes no url or sha256", i.key)
	case i.built():
		return e.resolveBuilt(i, req)
	// The lock pins an image by its digest, and brrito runs no other.
	case i.contained() && (req.URL != "" || req.SHA256 != ""):
		return errors.Invalid("instance %s runs from an image, which the recipe's lock pins, and takes no url or sha256", i.key)
	case i.contained():
		return e.resolveVersion(i, req)
	case req.URL != "":
		return e.resolveCustom(i, req)
	case req.SHA256 != "":
		return errors.Invalid("a sha256 pins the build at a url, and no url was given")
	case (req.Version == "" || req.Upgrade) && i.recorded != nil && i.recorded.URL != "":
		return e.keepCustom(i)
	default:
		return e.resolveVersion(i, req)
	}
}

// resolveCustom takes the build the request names in place of the lock's.
// brrito cannot tell what a download holds, so the version only names the
// build: what the request says, the name of the custom build the instance
// runs, or "custom".
func (e *Engine) resolveCustom(i *instance, req Request) error {
	if err := checkURL(req.URL); err != nil {
		return err
	}

	if req.SHA256 == "" {
		return errors.Invalid("the build at %s needs its sha256, which brrito checks the download against", req.URL)
	}

	var err error
	if i.version, err = customName(i, req); err != nil {
		return err
	}

	sha256 := strings.ToLower(req.SHA256)

	// brrito.toml asks for the build the instance runs, by its url and sha256,
	// on every apply. Those bytes were built for the variants the instance
	// has, so other variants need the url of another build.
	if i.recorded != nil && i.recorded.URL == req.URL && i.recorded.SHA256 == sha256 {
		if err := i.sameVariants(); err != nil {
			return err
		}
	}

	if err := e.useCustom(i, req.URL, sha256); err != nil {
		return err
	}

	// The sha256 and the version are the request's. The format and bins are
	// the recipe's, checked when it loaded, or those of the build the instance
	// runs, which state holds as the store took them.
	if err := i.storeArtifact().Validate(); err != nil {
		return errors.MarkInvalid(errors.Wrap(err, "could not use the build at %s", req.URL))
	}

	return nil
}

// customName returns the version a custom build goes by: what the request
// says, the name of the custom build the instance runs, or "custom".
func customName(i *instance, req Request) (string, error) {
	running := ""
	if i.recorded != nil && i.recorded.URL != "" {
		running = i.recorded.Version
	}

	// A build that went by the name before the name had a meaning keeps it.
	if req.Version == recipe.Latest && running != recipe.Latest {
		return "", errors.Invalid("the build at %s cannot be named %s, which stands for the newest version the recipe pins", req.URL, recipe.Latest)
	}

	return cmp.Or(req.Version, running, customVersion), nil
}

// keepCustom keeps the custom build the instance runs. The variants describe
// that one download, so other variants need a build of their own.
func (e *Engine) keepCustom(i *instance) error {
	if err := i.sameVariants(); err != nil {
		return err
	}

	i.version = i.recorded.Version

	return e.useCustom(i, i.recorded.URL, i.recorded.SHA256)
}

// sameVariants refuses variants other than the ones of the custom build the
// instance runs.
func (i *instance) sameVariants() error {
	if !maps.Equal(i.variants, i.keptVariants()) {
		return errors.Invalid("instance %s runs a custom build: give the url of a build%s, or a version from the lock", i.key, withVariants(i.variants))
	}

	return nil
}

// useCustom points the instance at a custom build. A new one has to be laid
// out the way the recipe's builds are, so it takes the recipe's format and
// bins. The build the instance runs keeps the ones it was stored with, as a
// version the lock dropped does: a later recipe that renames a bin or changes
// the format would otherwise make it another artifact, which needs the source
// again and may not fit the new layout.
func (e *Engine) useCustom(i *instance, rawURL, sha256 string) error {
	i.custom = true
	i.artifact = recipe.Artifact{URL: rawURL, SHA256: sha256}
	i.bins = i.recipe.Source.Prebuilt.Bins
	i.format = store.Format(i.recipe.Source.Prebuilt.Format)

	if i.recorded != nil {
		running, err := e.recordedArtifact(i.recorded)
		if err != nil {
			return err
		}

		if running != nil && running.URL == rawURL && running.SHA256 == sha256 && hasExtras(i.recipe, running.Extras) {
			i.bins, i.format, i.extras = running.Bins, running.Format, running.Extras

			return nil
		}
	}

	return e.customExtras(i)
}

// customExtras gives a new custom build the extras of the newest download
// the lock pins for the machine and the variants. The user gives the app's
// build alone, and the extras are programs of their own, which upstream
// does not build for each version of the app.
func (e *Engine) customExtras(i *instance) error {
	names := i.recipe.Source.ExtraNames()
	if len(names) == 0 {
		return nil
	}

	newest, ok := i.recipe.Lock.Newest(recipe.SourcePrebuilt, e.arch, i.variants)
	if !ok {
		return errors.Invalid("recipe %s runs with %s, which its lock pins beside each download, and it has no %s download%s to take them from", i.recipe.Name, strings.Join(names, " and "), e.arch, withVariants(i.variants))
	}

	artifact, _ := newest.Artifact(e.arch, i.variants)
	i.extras = storeExtras(i.recipe, artifact)

	return nil
}

// storeExtras returns the extras of a download of the lock as the store
// keeps them, with the formats the recipe gives them.
func storeExtras(r *recipe.Recipe, artifact recipe.Artifact) []store.Extra {
	if len(artifact.Extra) == 0 {
		return nil
	}

	extras := make([]store.Extra, 0, len(artifact.Extra))

	for _, extra := range artifact.Extra {
		// Parse held the lock to the extras the recipe names.
		format := r.Source.Prebuilt.Extra[extra.Name].Format
		extras = append(extras, store.Extra{Name: extra.Name, URL: extra.URL, SHA256: extra.SHA256, Format: store.Format(format)})
	}

	return extras
}

// checkURL holds a custom build to what the store can fetch and state can
// keep: an https URL or an absolute path. The value reaches state and the
// output of status, so it may not hold a control character or a password.
func checkURL(rawURL string) error {
	if strings.ContainsFunc(rawURL, unicode.IsControl) {
		return errors.Invalid("url %q holds a control character", rawURL)
	}

	if filepath.IsAbs(rawURL) {
		return nil
	}

	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.Invalid("url '%s' is neither an https url nor an absolute path", rawURL)
	}

	// The error leaves the URL out, since what it holds is a secret.
	if u.User != nil {
		return errors.Invalid("url must not hold a user or a password: download the build and give its path")
	}

	if strings.Trim(u.Path, "/") == "" {
		return errors.Invalid("url '%s' names no file", rawURL)
	}

	return nil
}

// storeArtifact is the artifact the instance runs, as the store keeps it.
func (i *instance) storeArtifact() store.Artifact {
	return store.Artifact{
		App:     i.recipe.Name,
		Version: i.version,
		URL:     i.artifact.URL,
		SHA256:  i.artifact.SHA256,
		Format:  i.format,
		Bins:    i.bins,
		Extras:  i.extras,
	}
}

// resolveVersion picks a version from the lock. The request's version is a
// constraint: a version, a line such as 5.1, or latest, which is also what
// none means.
//
// An instance keeps the version it runs while that is within the constraint.
// A lock that lists a newer one changes nothing by itself, so an apply of the
// same file on a newer brrito is still no change. An upgrade is what moves the
// instance, to the newest version within the constraint and never to an
// older one.
func (e *Engine) resolveVersion(i *instance, req Request) error {
	lock := i.recipe.Lock

	// A custom build's version is a name the user gave it, and it never
	// stands for the lock's build of a version of that name.
	running := ""
	if i.recorded != nil && i.recorded.URL == "" {
		running = i.recorded.Version
	}

	var err error
	if i.version, err = e.pickVersion(i, req, running); err != nil {
		return err
	}

	e.holdBack(i, req.Version)

	version, listed := lock.Find(i.version)
	if listed {
		pinned, err := e.usePinned(i, version)
		if err != nil || pinned {
			return err
		}
	}

	if running != "" && i.version == running {
		return e.resolveRunning(i)
	}

	if !listed {
		return errors.Invalid("recipe %s has no version %s", i.recipe.Name, i.version)
	}

	return e.notPinned(i)
}

// usePinned points the instance at what the lock pins of a version for the
// machine and the variants, and reports whether the version has it: an
// image for an instance in a container, sources for one brrito builds, and
// a download for any other.
func (e *Engine) usePinned(i *instance, version recipe.LockVersion) (bool, error) {
	switch {
	case i.contained():
		image, pinned := version.Image(e.arch, i.variants)
		i.image = image

		return pinned, nil
	case i.built():
		if !version.Has(i.source, e.arch, i.variants) {
			return false, nil
		}

		return true, e.useSources(i)
	}

	artifact, pinned := version.Artifact(e.arch, i.variants)
	if !pinned {
		return false, nil
	}

	i.artifact, i.bins = artifact, i.recipe.Source.Prebuilt.Bins
	i.format = store.Format(i.recipe.Source.Prebuilt.Format)
	i.extras = storeExtras(i.recipe, artifact)

	return true, nil
}

// pinned is what an error calls the thing a version has or lacks for the
// instance's kind of source. Only what brrito compiles is a build.
func (i *instance) pinned() string {
	switch {
	case i.contained():
		return "image"
	case i.built():
		return "build"
	default:
		return "download"
	}
}

// pickVersion returns the version a request leads to, for an instance that
// runs the version running, or none. The lock may still pin nothing of the
// version it returns for the machine, which resolveVersion then says.
func (e *Engine) pickVersion(i *instance, req Request, running string) (string, error) {
	lock := i.recipe.Lock

	if running != "" && lock.Within(req.Version, running) {
		// A constraint that is the version the instance runs is that
		// version alone. Once the lock no longer lists it, the lock would
		// read it as a line, and take 5.3.1 on to a 5.3.1.1.
		if !req.Upgrade || req.Version == running {
			return running, nil
		}

		return e.newerWithin(i, req.Version, running), nil
	}

	newest, found := lock.NewestWithin(req.Version, i.source, e.arch, i.variants)

	switch {
	// Only a version known to be older is refused. One the lock cannot
	// place, as a pre-release that left it, is what the entry asks for.
	case found && req.Upgrade && running != "" && lock.Newer(running, newest.Version):
		return "", errors.Invalid("instance %s runs %s, and its version %s allows %s at most: an upgrade moves no app to an older version, which brrito install --version does", i.key, running, req.Version, newest.Version)
	case found:
		return newest.Version, nil
	case req.Version == "" || req.Version == recipe.Latest:
		return "", errors.Invalid("recipe %s has no %s %s%s", i.recipe.Name, e.arch, i.pinned(), withVariants(i.variants))
	}

	// The lock pins nothing within the constraint. resolveVersion says so
	// for a version the lock lists, and a line has no one version to name.
	if _, listed := lock.Find(req.Version); !listed && lock.Lists(req.Version) {
		return "", errors.Invalid("recipe %s has no %s %s of a version within %s%s", i.recipe.Name, e.arch, i.pinned(), req.Version, withVariants(i.variants))
	}

	return req.Version, nil
}

// newerWithin returns the newest version within a constraint that the lock
// pins for the instance and that is newer than the one it runs, or that one
// when there is none. It passes over a version it cannot tell to be newer, such as a
// pre-release next to a version that left the lock, for the next one down.
func (e *Engine) newerWithin(i *instance, constraint, running string) string {
	lock := i.recipe.Lock

	for _, version := range lock.Versions {
		if !lock.Within(constraint, version.Version) || !lock.Newer(version.Version, running) {
			continue
		}

		if version.Has(i.source, e.arch, i.variants) {
			return version.Version
		}
	}

	return running
}

// holdBack notes the newest version the instance could run, when a
// constraint keeps it on an older one.
func (e *Engine) holdBack(i *instance, constraint string) {
	if constraint == "" || constraint == recipe.Latest {
		return
	}

	if newest, ok := i.recipe.Lock.Newest(i.source, e.arch, i.variants); ok && i.recipe.Lock.Newer(newest.Version, i.version) {
		i.heldFrom = newest.Version
	}
}

// notPinned is the error for a version the lock lists and pins nothing of
// for the machine and the variants. A request that changes one of the two
// keeps the other, so the error names a way out on each side: the variant
// values the version has, and the newest version that has the variants.
func (e *Engine) notPinned(i *instance) error {
	var hints []string

	version, _ := i.recipe.Lock.Find(i.version)

	var built []string

	if i.contained() {
		for _, image := range version.Images {
			if slices.Contains(image.Arch, e.arch) {
				built = append(built, recipe.FormatVariants(image.Variants))
			}
		}
	}

	for _, artifact := range version.Prebuilt {
		if !i.contained() && !i.built() && artifact.Arch == e.arch {
			built = append(built, recipe.FormatVariants(artifact.Variants))
		}
	}

	if i.built() {
		for _, locked := range version.Builds {
			built = append(built, recipe.FormatVariants(locked.Variants))
		}
	}

	// The version has something for the machine only when the variants are
	// what it lacks, so none of them is empty.
	if len(built) > 0 {
		hints = append(hints, "version "+i.version+" has "+strings.Join(built, " or "))
	}

	if newest, ok := i.recipe.Lock.Newest(i.source, e.arch, i.variants); ok {
		hints = append(hints, "the newest version"+cmp.Or(withVariants(i.variants), " with one")+" is "+newest.Version)
	}

	if len(hints) == 0 {
		return errors.Invalid("recipe %s has no %s %s of version %s%s", i.recipe.Name, e.arch, i.pinned(), i.version, withVariants(i.variants))
	}

	return errors.Invalid("recipe %s has no %s %s of version %s%s: %s", i.recipe.Name, e.arch, i.pinned(), i.version, withVariants(i.variants), strings.Join(hints, ", and "))
}

// resolveRunning takes what the instance runs of its version from state,
// when the lock pins nothing of it for the machine. A later brrito may no
// longer list it, and the instance can still be changed, repaired and
// checked on it. Only while the request changes no variant: other variants
// are another download.
//
// The check is against what the instance keeps and not against what state
// recorded. A recipe that has since added, dropped or renamed a variant
// changes the names, and the instance still runs the same build.
func (e *Engine) resolveRunning(i *instance) error {
	if maps.Equal(i.variants, i.keptVariants()) {
		kept, err := e.keepRunning(i)
		if err != nil || kept {
			return err
		}
	}

	if _, listed := i.recipe.Lock.Find(i.version); listed {
		return e.notPinned(i)
	}

	// The version is the one the instance runs, whether the request named it
	// or not, so the error names one to move to.
	newest, ok := i.recipe.Lock.Newest(i.source, e.arch, i.variants)
	if !ok {
		return errors.Invalid("instance %s runs %s %s, which the recipe no longer lists, and the recipe has no %s %s%s", i.key, i.recipe.Name, i.version, e.arch, i.pinned(), withVariants(i.variants))
	}

	return errors.Invalid("instance %s runs %s %s, which the recipe no longer lists: install a version it lists, such as %s", i.key, i.recipe.Name, i.version, newest.Version)
}

// withVariants writes variant values for the end of an error message, such
// as " with libtorrent=2.1".
func withVariants(variants map[string]string) string {
	if len(variants) == 0 {
		return ""
	}

	return " with " + recipe.FormatVariants(variants)
}

// keepRunning points the instance at what state recorded of the version it
// runs, and reports whether state holds it.
func (e *Engine) keepRunning(i *instance) (bool, error) {
	if i.contained() {
		running, err := e.recordedImage(i.recorded)
		if err != nil || running == nil {
			return false, err
		}

		_, digest, _ := strings.Cut(running.ByDigest, "@")
		i.image = recipe.LockImage{Image: running.Image, Digest: digest}

		return true, nil
	}

	running, err := e.recordedArtifact(i.recorded)
	if err != nil || running == nil {
		return false, err
	}

	if i.built() {
		// State from an apply that was cut off before its first build has
		// an instance and no build.
		if running.Build == nil {
			return false, nil
		}

		return true, e.keepBuilt(i, running)
	}

	// A recipe that has since named an extra starts the app with it, and
	// the build stored before has none.
	if !hasExtras(i.recipe, running.Extras) {
		return false, nil
	}

	i.artifact = recipe.Artifact{URL: running.URL, SHA256: running.SHA256}
	i.bins, i.format, i.extras = running.Bins, running.Format, running.Extras

	return true, nil
}

// hasExtras reports whether a stored artifact holds every extra the recipe
// names, which its templates may point at.
func hasExtras(r *recipe.Recipe, extras []store.Extra) bool {
	for _, name := range r.Source.ExtraNames() {
		if !slices.ContainsFunc(extras, func(extra store.Extra) bool { return extra.Name == name }) {
			return false
		}
	}

	return true
}

// recordedImage returns the image of the version state says the instance
// runs, or nil when state holds none.
func (e *Engine) recordedImage(recorded *state.Instance) (*resource.Image, error) {
	for _, r := range recorded.Resources {
		if r.Kind != resource.KindImage {
			continue
		}

		loaded, err := e.load(r)
		if err != nil {
			return nil, err
		}

		if image, ok := loaded.(*resource.Image); ok && image.Version == recorded.Version {
			return image, nil
		}
	}

	return nil, nil //nolint:nilnil // No image on record is an answer, not an error.
}

// recordedArtifact returns the artifact of the version state says the
// instance runs, or nil when state holds none.
func (e *Engine) recordedArtifact(recorded *state.Instance) (*resource.Artifact, error) {
	for _, r := range recorded.Resources {
		if r.Kind != resource.KindArtifact {
			continue
		}

		loaded, err := e.load(r)
		if err != nil {
			return nil, err
		}

		if artifact, ok := loaded.(*resource.Artifact); ok && artifact.Version == recorded.Version {
			return artifact, nil
		}
	}

	return nil, nil //nolint:nilnil // No artifact on record is an answer, not an error.
}

// resolveInputs picks the value of each input. splitSet let through only the
// inputs the recipe declares.
func (e *Engine) resolveInputs(ctx context.Context, i *instance, asked map[string]string) (map[string]string, error) {
	taken, err := e.takenPorts(i.key)
	if err != nil {
		return nil, err
	}

	// A port the instance keeps is its own whether the app listens on it now
	// or not, and a probe would miss it while the app is stopped. No other
	// input of the instance may take it.
	for name, input := range i.recipe.Inputs {
		if port, ok := keptPort(i.recorded, name, input, asked); ok {
			taken[port] = struct{}{}
		}
	}

	inputs := make(map[string]string, len(i.recipe.Inputs))

	// In name order, so two port inputs get the same ports on every run.
	for _, name := range slices.Sorted(maps.Keys(i.recipe.Inputs)) {
		input := i.recipe.Inputs[name]

		value, err := e.resolveInput(ctx, i, name, input, asked, taken)
		if err != nil {
			return nil, err
		}

		inputs[name] = value

		if input.Type == recipe.InputTypePort {
			taken[value] = struct{}{}
		}
	}

	return inputs, nil
}

// resolveInput picks the value of one input: what the request sets, then
// what state recorded, then the recipe's default.
func (e *Engine) resolveInput(ctx context.Context, i *instance, name string, input recipe.Input, asked map[string]string, taken map[string]struct{}) (string, error) {
	recorded, isRecorded := "", false
	if i.recorded != nil {
		recorded, isRecorded = i.recorded.Inputs[name]
	}

	if input.Type == recipe.InputTypeInstance {
		return e.resolveNamed(i, name, input, asked[name], recorded)
	}

	if value, ok := asked[name]; ok {
		if input.Type != recipe.InputTypePort {
			// The value reaches config files, the unit, and the terminal
			// that status prints it to.
			if err := recipe.CheckValue(value); err != nil {
				return "", errors.MarkInvalid(errors.Wrap(err, "invalid value for input '%s'", name))
			}

			return value, nil
		}

		// The port an instance already has is its own, in use or not.
		if isRecorded && value == recorded {
			return value, nil
		}

		return e.askedPort(ctx, name, value, taken)
	}

	if isRecorded {
		return recorded, nil
	}

	value, hasDefault := input.DefaultString()

	if input.Type == recipe.InputTypePort {
		return e.freePort(ctx, name, value, taken)
	}

	if !hasDefault {
		return "", errors.Invalid("input '%s' has no default and needs a value", name)
	}

	return value, nil
}

// resolveNamed picks the value of an instance input, the name of another
// instance: what the request sets, then what state recorded, then the
// recipe's default.
//
// A name that is new to the instance has to be an instance of the same
// owner whose recipe provides what the input asks for. One user's app is
// never wired to another user's. A name the instance already has is not
// asked again, as with what it requires: refusing the instance would only
// keep brrito from reporting on it and repairing it.
func (e *Engine) resolveNamed(i *instance, name string, input recipe.Input, asked, recorded string) (string, error) {
	value := cmp.Or(asked, recorded)
	if value == "" {
		value, _ = input.DefaultString()
	}

	if value == "" {
		return "", errors.Invalid("input '%s' has no default and needs the name of an instance that provides %s", name, input.Provides)
	}

	if value == recorded {
		return value, nil
	}

	if !recipe.IsInstanceName(value) {
		return "", errors.Invalid("input '%s' is '%s', which is no name of an instance", name, value)
	}

	others, err := e.others(i.key)
	if err != nil {
		return "", err
	}

	for _, other := range others {
		if other.key.Name != value {
			continue
		}

		if other.key.Owner != i.key.Owner {
			return "", errors.Invalid("input '%s' names %s, which is not %s's: an app uses an instance of its own owner", name, other.key, i.key.Owner)
		}

		if !slices.Contains(other.recipe.Provides, input.Provides) {
			return "", errors.Invalid("input '%s' names %s, an install of %s, which does not provide %s", name, other.key, other.recipe.Name, input.Provides)
		}

		return value, nil
	}

	// A dry run plans this one as if the instances ahead of it were there.
	// It is told their names and what they provide, and the apply itself
	// asks again once they are installed.
	if slices.Contains(i.ahead[value], input.Provides) {
		return value, nil
	}

	return "", errors.Invalid("input '%s' names '%s', and %s has no instance of that name that provides %s: install one first, or name another with --set %s=<name>", name, value, i.key.Owner, input.Provides, name)
}

// keptPort returns the port a port input keeps from state: the request
// leaves the input alone or names the port it already has.
func keptPort(recorded *state.Instance, name string, input recipe.Input, asked map[string]string) (string, bool) {
	if recorded == nil || input.Type != recipe.InputTypePort {
		return "", false
	}

	port, ok := recorded.Inputs[name]
	if !ok {
		return "", false
	}

	if value, isAsked := asked[name]; isAsked && value != port {
		return "", false
	}

	return port, true
}

// askedPort checks a port the user named. It is taken or it is not: brrito
// never moves an instance to another port than the one asked for.
func (e *Engine) askedPort(ctx context.Context, name, value string, taken map[string]struct{}) (string, error) {
	port, err := strconv.Atoi(value)
	if err != nil || port < lowestPort || port > highestPort {
		return "", errors.Invalid("input '%s' is '%s' and has to be a port from %d to %d: lower ports need root, and apps do not run as root", name, value, lowestPort, highestPort)
	}

	free, err := e.portFree(ctx, port, taken)
	if err != nil {
		return "", err
	}

	if !free {
		return "", errors.Invalid("input '%s' is port %d, which is in use", name, port)
	}

	return strconv.Itoa(port), nil
}

// freePort returns the preferred port, or the next one up that is free. A
// second instance of an app then installs without the user picking a port.
func (e *Engine) freePort(ctx context.Context, name, preferred string, taken map[string]struct{}) (string, error) {
	first := firstFreePort

	if preferred != "" {
		port, err := strconv.Atoi(preferred)
		if err != nil {
			return "", errors.New("input '%s' has the default '%s', which is no port", name, preferred)
		}

		first = port
	}

	for port := max(first, lowestPort); port <= highestPort; port++ {
		free, err := e.portFree(ctx, port, taken)
		if err != nil {
			return "", err
		}

		if free {
			return strconv.Itoa(port), nil
		}
	}

	return "", errors.New("input '%s' found no free port from %d up", name, first)
}

func (e *Engine) portFree(ctx context.Context, port int, taken map[string]struct{}) (bool, error) {
	if _, ok := taken[strconv.Itoa(port)]; ok {
		return false, nil
	}

	free, err := e.host.PortFree(ctx, port)
	if err != nil {
		return false, errors.Wrap(err, "could not find a free port")
	}

	return free, nil
}

// takenPorts returns the ports other instances recorded. An instance that is
// stopped still owns its port, and no probe of the machine would show that.
func (e *Engine) takenPorts(self state.Key) (map[string]struct{}, error) {
	keys, err := e.state.List()
	if err != nil {
		return nil, errors.Wrap(err, "could not list instances")
	}

	taken := make(map[string]struct{})

	for _, key := range keys {
		if key == self {
			continue
		}

		other, err := e.state.FindByKey(key)
		if err != nil {
			return nil, errors.Wrap(err, "could not read instance: %s", key)
		}

		r, err := e.recipes.FindByName(other.Recipe)
		if err != nil {
			// Its recipe left the catalog, so nothing says which inputs are ports.
			continue
		}

		for name, input := range r.Inputs {
			if value, ok := other.Inputs[name]; ok && input.Type == recipe.InputTypePort {
				taken[value] = struct{}{}
			}
		}
	}

	return taken, nil
}
