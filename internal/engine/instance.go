package engine

import (
	"cmp"
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/internal/recipe"
	"github.com/autobrr/bale/internal/resource"
	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/internal/store"
	"github.com/autobrr/bale/pkg/errors"
)

const (
	sourcePrebuilt = "prebuilt"

	// currentLink is the instance's pointer at the artifact it runs.
	currentLink = "current"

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
	Owner  string
	// Name defaults to the recipe's name. A second instance of an app needs
	// one of its own.
	Name string
	// Version defaults to what the instance runs, or to the newest that has
	// a build for the machine and the variants.
	Version string
	// Set overrides the recipe's defaults by name, for inputs and variants
	// alike, as --set does. A recipe never uses one name for both.
	Set map[string]string
}

// instance is a request resolved against the recipe, the machine and what
// state holds of an earlier apply.
type instance struct {
	key      state.Key
	recipe   *recipe.Recipe
	owner    host.User
	version  string
	variants map[string]string
	artifact recipe.Artifact
	format   store.Format
	// bins are the executables in the artifact, from the recipe or, for a
	// version its lock no longer lists, from what state recorded.
	bins   []string
	inputs map[string]string
	// values are the template variables.
	values map[string]string
	// recorded is the instance as state has it, nil for a new one.
	recorded *state.Instance
}

func (e *Engine) resolve(ctx context.Context, req Request) (*instance, error) {
	r, err := e.recipes.FindByName(req.Recipe)
	if err != nil {
		return nil, err //nolint:wrapcheck // The catalog's error names the recipe, and a wrap would say it twice.
	}

	if r.Source.Prebuilt == nil {
		return nil, errors.New("recipe %s has no prebuilt source, the only kind supported", r.Name)
	}

	key := state.Key{Owner: req.Owner, Name: cmp.Or(req.Name, r.Name)}
	if err := key.Validate(); err != nil {
		return nil, errors.Wrap(err, "could not use instance name")
	}

	if err := e.nameFree(key); err != nil {
		return nil, err
	}

	recorded, err := e.recorded(key, r)
	if err != nil {
		return nil, err
	}

	owner, err := e.owner(key)
	if err != nil {
		return nil, err
	}

	i := &instance{
		key:      key,
		recipe:   r,
		owner:    owner,
		recorded: recorded,
	}

	inputs, variants, err := splitSet(r, req.Set)
	if err != nil {
		return nil, err
	}

	// The variants come first: which version is the newest depends on
	// which ones upstream built for them.
	if i.variants, err = i.resolveVariants(variants); err != nil {
		return nil, err
	}

	if err := e.resolveVersion(i, req.Version); err != nil {
		return nil, err
	}

	if i.inputs, err = e.resolveInputs(ctx, i, inputs); err != nil {
		return nil, err
	}

	i.values = map[string]string{
		recipe.VarInstance:  key.Name,
		recipe.VarOwner:     key.Owner,
		recipe.VarHome:      owner.Home,
		recipe.VarConfigDir: i.configDir(),
		recipe.VarBin:       filepath.Join(e.link(key), "bin"),
		recipe.VarVersion:   i.version,
	}

	for name, value := range i.inputs {
		i.values[recipe.VarInput(name)] = value
	}

	for name, value := range i.variants {
		i.values[recipe.VarVariant(name)] = value
	}

	return i, nil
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

		return nil, nil, errors.New("recipe %s has no input or variant '%s'", r.Name, name)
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
			return nil, errors.New("variant '%s' is '%s' and has to be one of %s", name, value, strings.Join(variant.Values, ", "))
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
	if err != nil {
		return host.User{}, errors.Wrap(err, "could not find owner of instance: %s", key)
	}

	if owner.UID == 0 {
		return host.User{}, errors.New("instance %s would run as root, and apps do not run as root", key)
	}

	// The config directory is made from the home, and bale works as root. A
	// home that is not a path of its own would put the app's files into the
	// directory bale runs in, or at the top of the file system.
	if !filepath.IsAbs(owner.Home) || filepath.Clean(owner.Home) == "/" {
		return host.User{}, errors.New("owner %s has the home directory '%s', and an instance needs one of its own", key.Owner, owner.Home)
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
			return errors.New("instance name '%s' is taken by %s, and a name can be used once on a machine", key.Name, other)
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
		return nil, errors.New("instance %s is an install of %s and not of %s", key, recorded.Recipe, r.Name)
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
	return filepath.Join(i.owner.Home, ".config", i.key.Name)
}

// unitName is the systemd unit an instance runs as. The prefix keeps bale's
// units apart from the ones other installers left on the machine.
func unitName(key state.Key) string {
	return "bale-" + key.Name + ".service"
}

func (e *Engine) resolveVersion(i *instance, asked string) error {
	i.version = asked

	if i.version == "" && i.recorded != nil {
		i.version = i.recorded.Version
	}

	if i.version == "" {
		newest, ok := i.recipe.Lock.Newest(e.arch, i.variants)
		if !ok {
			return errors.New("recipe %s has no %s build%s", i.recipe.Name, e.arch, withVariants(i.variants))
		}

		i.version = newest.Version
	}

	version, listed := i.recipe.Lock.Find(i.version)
	if artifact, built := version.Artifact(e.arch, i.variants); listed && built {
		i.artifact, i.bins = artifact, i.recipe.Source.Prebuilt.Bins
		i.format = store.Format(i.recipe.Source.Prebuilt.Format)

		return nil
	}

	if i.recorded != nil && i.version == i.recorded.Version {
		return e.resolveRunning(i)
	}

	if !listed {
		return errors.New("recipe %s has no version %s", i.recipe.Name, i.version)
	}

	return e.noBuild(i)
}

// noBuild is the error for a version the lock lists with no build for the
// machine and the variants. A request that changes one of the two keeps the
// other, so the error names a way out on each side: the builds the version
// has, and the newest version that has the variants.
func (e *Engine) noBuild(i *instance) error {
	var hints []string

	version, _ := i.recipe.Lock.Find(i.version)

	var built []string

	for _, artifact := range version.Prebuilt {
		if artifact.Arch == e.arch {
			built = append(built, recipe.FormatVariants(artifact.Variants))
		}
	}

	// The version has builds for the machine only when the variants are
	// what it lacks, so none of them is empty.
	if len(built) > 0 {
		hints = append(hints, "version "+i.version+" has "+strings.Join(built, " or "))
	}

	if newest, ok := i.recipe.Lock.Newest(e.arch, i.variants); ok {
		hints = append(hints, "the newest version"+cmp.Or(withVariants(i.variants), " with one")+" is "+newest.Version)
	}

	if len(hints) == 0 {
		return errors.New("recipe %s has no %s build of version %s%s", i.recipe.Name, e.arch, i.version, withVariants(i.variants))
	}

	return errors.New("recipe %s has no %s build of version %s%s: %s", i.recipe.Name, e.arch, i.version, withVariants(i.variants), strings.Join(hints, ", and "))
}

// resolveRunning takes the build of the version an instance runs from state,
// when the lock has no build of it for the machine. A later bale may no
// longer list it, and the instance can still be changed, repaired and
// checked on it. Only while the request changes no variant: other variants
// are another download.
//
// The check is against what the instance keeps and not against what state
// recorded. A recipe that has since added, dropped or renamed a variant
// changes the names, and the instance still runs the same build.
func (e *Engine) resolveRunning(i *instance) error {
	if maps.Equal(i.variants, i.keptVariants()) {
		running, err := e.recordedArtifact(i.recorded)
		if err != nil {
			return err
		}

		if running != nil {
			i.artifact = recipe.Artifact{URL: running.URL, SHA256: running.SHA256}
			i.bins, i.format = running.Bins, running.Format

			return nil
		}
	}

	if _, listed := i.recipe.Lock.Find(i.version); listed {
		return e.noBuild(i)
	}

	// The version is the one the instance runs, whether the request named it
	// or not, so the error names one to move to.
	newest, ok := i.recipe.Lock.Newest(e.arch, i.variants)
	if !ok {
		return errors.New("instance %s runs %s %s, which the recipe no longer lists, and the recipe has no %s build%s", i.key, i.recipe.Name, i.version, e.arch, withVariants(i.variants))
	}

	return errors.New("instance %s runs %s %s, which the recipe no longer lists: install a version it lists, such as %s", i.key, i.recipe.Name, i.version, newest.Version)
}

// withVariants writes variant values for the end of an error message, such
// as " with libtorrent=2.1".
func withVariants(variants map[string]string) string {
	if len(variants) == 0 {
		return ""
	}

	return " with " + recipe.FormatVariants(variants)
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

	if value, ok := asked[name]; ok {
		// The port an instance already has is its own, in use or not.
		if input.Type != recipe.InputTypePort || (isRecorded && value == recorded) {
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
		return "", errors.New("input '%s' has no default and needs a value", name)
	}

	return value, nil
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

// askedPort checks a port the user named. It is taken or it is not: bale
// never moves an instance to another port than the one asked for.
func (e *Engine) askedPort(ctx context.Context, name, value string, taken map[string]struct{}) (string, error) {
	port, err := strconv.Atoi(value)
	if err != nil || port < lowestPort || port > highestPort {
		return "", errors.New("input '%s' is '%s' and has to be a port from %d to %d: lower ports need root, and apps do not run as root", name, value, lowestPort, highestPort)
	}

	free, err := e.portFree(ctx, port, taken)
	if err != nil {
		return "", err
	}

	if !free {
		return "", errors.New("input '%s' is port %d, which is in use", name, port)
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
