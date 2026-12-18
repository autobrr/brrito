package engine

import (
	"context"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

// DefaultPatchesDir holds a directory of patches per instance, named after
// the instance, on a real machine.
const DefaultPatchesDir = "/etc/brrito/patches"

// compiler puts a build into the store.
type compiler interface {
	Dir(spec *build.Spec) string
	LogPath(spec *build.Spec) string
	Build(ctx context.Context, spec *build.Spec) (build.Result, error)
	Sweep(ctx context.Context, kept func(app, id string) bool, dryRun bool) (store.Sweep, error)
}

// SetBuilder gives the engine what compiles an app from source, and the
// directory that holds each instance's patches. An engine without one
// refuses an instance from a build.
func (e *Engine) SetBuilder(builder compiler, patchesDir string) {
	e.builder = builder
	e.patchesDir = patchesDir
}

// built reports whether the instance runs what brrito compiled.
func (i *instance) built() bool {
	return i.source == recipe.SourceBuild
}

// resolveBuildSettings takes the two settings an instance from a build has
// beside its inputs out of what the request sets: where its patches are,
// which it resolves, and the builder, which it returns for pickBuilder,
// since which builders run depends on the variants.
func (e *Engine) resolveBuildSettings(i *instance, set map[string]string) (map[string]string, string, error) {
	builder, hasBuilder := set[recipe.SetBuilder]
	patches, hasPatches := set[recipe.SetPatches]

	if !i.built() {
		// A recipe without a build has no such setting, and splitSet says
		// so as it does of any name it does not know.
		if i.recipe.Source.Build == nil {
			return set, "", nil
		}

		for _, name := range []string{recipe.SetBuilder, recipe.SetPatches} {
			if _, ok := set[name]; ok {
				return nil, "", errors.Invalid("%s is a setting of an app brrito builds, and instance %s runs from the recipe's %s source", name, i.key, i.source)
			}
		}

		return set, "", nil
	}

	if e.builder == nil {
		return nil, "", errors.New("could not build instance %s: this brrito has no builder", i.key)
	}

	if hasBuilder || hasPatches {
		set = maps.Clone(set)
		delete(set, recipe.SetBuilder)
		delete(set, recipe.SetPatches)
	}

	i.patchDir = e.defaultPatchDir(i.key)
	if i.recorded != nil {
		if kept, ok := i.recorded.Inputs[recipe.SetPatches]; ok {
			i.patchDir = kept
		}
	}

	if hasPatches {
		i.patchDir = patches
	}

	// What runs is built already, with the patches that were there then.
	if i.asRuns {
		return set, builder, nil
	}

	if err := e.checkPatchDir(i); err != nil {
		return nil, "", err
	}

	return set, builder, nil
}

// defaultPatchDir is where the patches of an instance are unless it names
// another directory. A name is used once on a machine, so the directory is
// the instance's alone.
func (e *Engine) defaultPatchDir(key state.Key) string {
	return filepath.Join(e.patchesDir, key.Name)
}

// checkPatchDir holds the directory of an instance's patches to an absolute
// path, which state and the output of status keep. The instance's own
// directory may be missing, which is no patches. One the user named has to
// be there: a build without the patches it was asked for would look like
// one with them.
func (e *Engine) checkPatchDir(i *instance) error {
	dir := i.patchDir

	if err := recipe.CheckValue(dir); err != nil {
		return errors.MarkInvalid(errors.Wrap(err, "invalid value for %s", recipe.SetPatches))
	}

	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errors.Invalid("%s '%s' has to be the absolute path of a directory, written without . or .. or a slash at its end", recipe.SetPatches, dir)
	}

	info, err := e.host.Stat(dir)

	switch {
	case errors.Is(err, fs.ErrNotExist) && dir == e.defaultPatchDir(i.key):
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return errors.Invalid("%s '%s' is not there: make the directory first, or set %s to %s for no patches", recipe.SetPatches, dir, recipe.SetPatches, e.defaultPatchDir(i.key))
	case err != nil:
		return errors.Wrap(err, "could not check %s of instance: %s", recipe.SetPatches, i.key)
	case !info.IsDir():
		return errors.Invalid("%s '%s' is not a directory", recipe.SetPatches, dir)
	}

	return nil
}

// pickBuilder picks the builder of an instance from a build: the one the
// request sets, then the one the instance was built on, then the first of
// the recipe's builders the machine can run.
//
// An instance keeps its builder. One that was built on the host stays there
// when the machine gets what runs a container, since the other builder's
// program is another artifact, and a repair would compile for half an hour
// to change nothing the user asked for.
func (e *Engine) pickBuilder(i *instance, asked string, provided []string) error {
	if !i.built() {
		return nil
	}

	def := i.recipe.Source.Build

	kept := ""
	if i.recorded != nil {
		kept = i.recorded.Inputs[recipe.SetBuilder]
	}

	switch {
	case asked != "" && !slices.Contains(def.Builders, asked):
		return errors.Invalid("%s is '%s' and has to be one of the builders recipe %s lists: %s", recipe.SetBuilder, asked, i.recipe.Name, strings.Join(def.Builders, ", "))
	// The builder an instance has was checked when it got it, as what it
	// requires was.
	case asked != "" && asked == kept, asked == "" && kept != "":
		i.builder = kept

		return e.checkKept(i, provided)
	case asked != "":
		if reason := e.cannotBuild(i, asked, provided); reason != "" {
			return errors.Invalid("instance %s cannot be built on the %s builder: %s", i.key, asked, reason)
		}

		i.builder = asked

		return nil
	}

	return e.firstBuilder(i, provided)
}

// checkKept refuses a change that the builder an instance keeps cannot
// compile: the host's, for a variant value its release has no library for.
// Left to the build, the refusal would name neither the value nor the other
// builder. What a container requires is checked with the rest the instance
// requires.
func (e *Engine) checkKept(i *instance, provided []string) error {
	if i.asRuns || i.builder != recipe.BuilderHost || maps.Equal(i.variants, i.keptVariants()) {
		return nil
	}

	reason := e.cannotBuild(i, i.builder, provided)
	if reason == "" {
		return nil
	}

	refusal := "instance " + i.key.String() + " is built on the host builder, which " + reason

	if slices.Contains(i.recipe.Source.Build.Builders, recipe.BuilderContainer) && e.cannotBuild(i, recipe.BuilderContainer, provided) == "" {
		return errors.Invalid("%s: build it in a container with --set %s=%s", refusal, recipe.SetBuilder, recipe.BuilderContainer)
	}

	return errors.Invalid("%s", refusal)
}

// firstBuilder gives an instance the first of its recipe's builders the
// machine can run, and says why none can.
func (e *Engine) firstBuilder(i *instance, provided []string) error {
	builders := i.recipe.Source.Build.Builders
	reasons := make([]string, 0, len(builders))

	for _, builder := range builders {
		reason := e.cannotBuild(i, builder, provided)
		if reason == "" {
			i.builder = builder

			return nil
		}

		reasons = append(reasons, "the "+builder+" builder "+reason)
	}

	refusal := "recipe " + i.recipe.Name + " cannot be built on this machine: " + strings.Join(reasons, "; ")

	var kinds []string

	for _, kind := range i.recipe.Source.Kinds() {
		if kind != recipe.SourceBuild && e.installsHere(i.recipe, i.key, kind) {
			kinds = append(kinds, kind)
		}
	}

	if len(kinds) == 0 {
		return errors.Invalid("%s", refusal)
	}

	return errors.Invalid("%s: install it with --source %s", refusal, strings.Join(kinds, " or --source "))
}

// cannotBuild says why a builder cannot compile the instance on this
// machine, and nothing when it can. The words follow "the host builder".
func (e *Engine) cannotBuild(i *instance, builder string, provided []string) string {
	if builder == recipe.BuilderContainer {
		return e.cannotContain(i, provided)
	}

	release, err := e.release()
	if err != nil {
		return "compiles against the machine's release, which could not be read: " + err.Error()
	}

	host := i.recipe.Source.Build.Host

	if reason, unsupported := host.UnsupportedFor(release, i.variants); unsupported {
		return "does not run on " + release + withVariants(unsupportedValues(host, release, i.variants)) + ": " + reason
	}

	if _, err := host.PackagesFor(release); err != nil {
		return "does not run here: " + err.Error()
	}

	return ""
}

// unsupportedValues returns the variant values a refusal of the host build
// is for, and none when the release is refused whatever they are.
func unsupportedValues(h *recipe.BuildHost, release string, variants map[string]string) map[string]string {
	if _, ok := h.Unsupported[release]; ok {
		return nil
	}

	return variants
}

// cannotContain says why the container builder cannot run: nothing on the
// machine runs a container for the instance's owner.
func (e *Engine) cannotContain(i *instance, provided []string) string {
	const capability = recipe.CapabilityContainerRuntime

	if slices.Contains(provided, capability) {
		return ""
	}

	others, err := e.others(i.key)
	if err != nil {
		return "could not be checked: " + err.Error()
	}

	if slices.ContainsFunc(others, func(other installed) bool { return other.meets(capability, i.key.Owner) }) {
		return ""
	}

	return "requires " + capability + ", which nothing installed provides to " + i.key.String() + ": " + e.howToProvide(i.recipe, recipe.SourceBuild, capability)
}

// installsHere reports whether an instance from a kind of source could get
// what it requires on this machine: from an instance that is there, or from
// a recipe that installs here.
func (e *Engine) installsHere(r *recipe.Recipe, key state.Key, kind string) bool {
	others, err := e.others(key)
	if err != nil {
		return false
	}

	for _, capability := range r.RequiresFor(kind) {
		if slices.ContainsFunc(others, func(other installed) bool { return other.meets(capability, key.Owner) }) {
			continue
		}

		if !strings.HasPrefix(e.howToProvide(r, kind, capability), "install ") {
			return false
		}
	}

	return true
}

// hostBuilds reports whether the recipe's host build runs on this machine's
// release, for some variant values at least. It is what makes the build a
// way around a refusal that only a container gets.
func (e *Engine) hostBuilds(r *recipe.Recipe) bool {
	def := r.Source.Build
	if def == nil || def.Host == nil {
		return false
	}

	release, err := e.release()
	if err != nil {
		return false
	}

	if _, unsupported := def.Host.UnsupportedFor(release, nil); unsupported {
		return false
	}

	_, err = def.Host.PackagesFor(release)

	return err == nil
}

// setBuild keeps the settings of a build with the inputs, where state has
// them: the builder always, so that the instance stays on it, and the
// directory of its patches when it is not the instance's own. No template
// gets either.
func (e *Engine) setBuild(i *instance) {
	if !i.built() {
		return
	}

	i.inputs[recipe.SetBuilder] = i.builder

	if i.patchDir != e.defaultPatchDir(i.key) {
		i.inputs[recipe.SetPatches] = i.patchDir
	}
}

// useSources points the instance at the build of its version that the lock
// pins sources for: those sources, the recipe's script and patches, and the
// patches in the instance's directory, on its builder.
func (e *Engine) useSources(i *instance) error {
	patches, err := e.patches(i)
	if err != nil {
		return err
	}

	req := build.Request{
		Recipe:   i.recipe,
		Version:  i.version,
		Variants: i.variants,
		Arch:     e.arch,
		Builder:  i.builder,
		Patches:  patches,
	}

	if i.builder == recipe.BuilderHost {
		if req.Release, err = e.release(); err != nil {
			return errors.Wrap(err, "could not build instance on the host: %s", i.key)
		}
	}

	spec, err := build.Resolve(req)
	if err != nil {
		// What Resolve refuses is the request's: a builder that does not
		// run here for these variants, or a patch of a source the build
		// does not fetch.
		return errors.MarkInvalid(errors.Wrap(err, "could not build instance %s", i.key))
	}

	i.spec = spec
	i.bins = spec.Bins
	i.format = resource.FormatBuild
	i.program = &resource.BuiltArtifact{
		App:     i.recipe.Name,
		Version: i.version,
		Bins:    spec.Bins,
		Dir:     e.builder.Dir(spec),
		Build:   recordOf(spec),
	}

	return e.keepOutputs(i)
}

// patches reads the patches in the instance's directory.
func (e *Engine) patches(i *instance) ([]build.Patch, error) {
	if i.asRuns {
		return nil, nil
	}

	patches, err := build.LoadPatches(e.host, i.patchDir, i.recipe.Name)
	if err != nil {
		// A file among the patches that is no patch is the user's to move.
		return nil, errors.MarkInvalid(errors.Wrap(err, "could not use the patches of instance %s in %s", i.key, i.patchDir))
	}

	return patches, nil
}

// recordOf is what state keeps of a build.
func recordOf(spec *build.Spec) resource.ArtifactBuild {
	record := resource.ArtifactBuild{
		Builder:    spec.Builder,
		Image:      spec.Image,
		Release:    spec.Release,
		Sources:    make([]resource.BuildSource, 0, len(spec.Sources)),
		Definition: spec.Definition(),
		Skipped:    slices.Clone(spec.Skipped),
	}

	for _, src := range spec.Sources {
		record.Sources = append(record.Sources, resource.BuildSource{Name: src.Name, SHA256: src.SHA256})
	}

	for _, patch := range spec.Patches {
		record.Patches = append(record.Patches, resource.BuildPatch{Source: patch.Source, Name: patch.Name, SHA256: patch.SHA256()})
	}

	return record
}

// keepOutputs gives the build the instance is to run the hashes of its bins
// that state has, when the instance runs that build already. An apply that
// leaves the artifact alone compiles nothing, and would record none.
func (e *Engine) keepOutputs(i *instance) error {
	if i.recorded == nil {
		return nil
	}

	running, err := e.recordedArtifact(i.recorded)
	if err != nil || running == nil || running.Build == nil {
		return err
	}

	if running.Dir == i.program.Dir {
		i.program.Build.Outputs = running.Build.Outputs
	}

	return nil
}

// keepBuilt points the instance at the build state recorded of the version
// it runs, which the lock pins no sources for any more.
//
// The instance runs on as it is, and nothing can compile it again. So a
// change to what goes into it is refused, with a version to move to: other
// patches, or another builder.
func (e *Engine) keepBuilt(i *instance, running *resource.Artifact) error {
	patches, err := e.patches(i)
	if err != nil {
		return err
	}

	now := make([]resource.BuildPatch, 0, len(patches))
	for _, patch := range patches {
		now = append(now, resource.BuildPatch{Source: patch.Source, Name: patch.Name, SHA256: patch.SHA256()})
	}

	changed := ""

	switch {
	case i.builder != running.Build.Builder:
		changed = "its builder is set to " + i.builder
	case !slices.Equal(now, running.Build.Patches):
		changed = "its patches in " + i.patchDir + " changed since it was built"
	}

	if changed != "" {
		refusal := "instance " + i.key.String() + " runs " + i.recipe.Name + " " + i.version + ", which the recipe no longer has the sources of, and " + changed

		newest, ok := i.recipe.Lock.Newest(i.source, e.arch, i.variants)
		if !ok {
			return errors.Invalid("%s: nothing can build it again", refusal)
		}

		return errors.Invalid("%s: nothing can build it again, so move it to a version the recipe builds, such as %s", refusal, newest.Version)
	}

	i.runBuilt(running)

	return nil
}

// runBuilt points the instance at a build state recorded, as it is.
func (i *instance) runBuilt(running *resource.Artifact) {
	i.bins, i.format = running.Bins, running.Format
	i.program = &resource.BuiltArtifact{
		App:     running.App,
		Version: running.Version,
		Bins:    running.Bins,
		Dir:     running.Dir,
		Build:   *running.Build,
	}
}

// resolveBuilt picks the version of an instance from a build, in the lock.
// One that is resolved as it runs is pointed at the version and the build
// state recorded of it instead, without a look at its patches. State from
// an apply that was cut off before its first build has none, and the
// instance is then resolved as a new one would be, with no patches.
func (e *Engine) resolveBuilt(i *instance, req Request) error {
	if !i.asRuns || i.recorded == nil {
		return e.resolveVersion(i, req)
	}

	running, err := e.recordedArtifact(i.recorded)
	if err != nil {
		return err
	}

	if running == nil || running.Build == nil {
		return e.resolveVersion(i, req)
	}

	i.version = i.recorded.Version
	i.runBuilt(running)

	return nil
}

// compile returns what puts the instance's build into the store, for its
// artifact.
func (e *Engine) compile(i *instance) func(ctx context.Context) (map[string]string, error) {
	key, spec, program := i.key, i.spec, i.program

	return func(ctx context.Context) (map[string]string, error) {
		// A version the lock dropped cannot be compiled again, and need not
		// be while the store holds its build: a link that is gone is put
		// back to it.
		if spec == nil {
			if _, err := e.host.Stat(program.Dir); err != nil {
				return nil, errors.New("instance %s runs %s %s, which the recipe no longer has the sources of, and %s is gone from the store: install a version the recipe builds", key, program.App, program.Version, program.Dir)
			}

			return program.Build.Outputs, nil
		}

		// A build the store holds takes a moment, and one it lacks can take
		// half an hour, which whoever waits should know.
		_, err := e.host.Stat(program.Dir)
		compiles := errors.Is(err, fs.ErrNotExist)

		event := Event{Instance: key, Kind: resource.KindArtifact, ID: spec.ID(), Builder: spec.Builder, Log: e.builder.LogPath(spec)}

		if compiles {
			event.Type = EventBuild
			e.listener(event)
		}

		res, err := e.builder.Build(ctx, spec)
		if err != nil {
			return nil, e.buildError(i.recipe, err)
		}

		if compiles {
			event.Type = EventBuilt
			e.listener(event)

			if err := e.rebuilt(key, program.Dir, res.Outputs); err != nil {
				return nil, err
			}
		}

		return res.Outputs, nil
	}
}

// rebuilt gives every other instance that runs the build in dir the hashes
// of what was just compiled into it. A build is not the same bit for bit
// twice, so one that was compiled again after its directory left the store
// would read as altered to the instances that recorded the first.
func (e *Engine) rebuilt(key state.Key, dir string, outputs map[string]string) error {
	keys, err := e.state.List()
	if err != nil {
		return errors.Wrap(err, "could not record build: %s", dir)
	}

	for _, other := range keys {
		if other == key {
			continue
		}

		// The build is done and in the store. An instance whose state does
		// not read keeps what it has, and is no reason to fail this one.
		instance, err := e.state.FindByKey(other)
		if err != nil {
			continue
		}

		if err := e.follow(instance, dir, outputs); err != nil {
			return err
		}
	}

	return nil
}

// follow records the hashes of what dir holds now for an instance that runs
// from it.
func (e *Engine) follow(instance *state.Instance, dir string, outputs map[string]string) error {
	for _, r := range instance.Resources {
		if r.Kind != resource.KindArtifact {
			continue
		}

		loaded, err := e.load(r)
		if err != nil {
			continue
		}

		theirs, ok := loaded.(*resource.Artifact)
		if !ok || theirs.Build == nil || theirs.Dir != dir || maps.Equal(theirs.Build.Outputs, outputs) {
			continue
		}

		theirs.Build.Outputs = outputs

		attrs, err := theirs.Attrs()
		if err != nil {
			return errors.Wrap(err, "could not record build: %s", dir)
		}

		if err := e.record(instance, state.Resource{Kind: r.Kind, ID: r.ID, Attrs: attrs}); err != nil {
			return err
		}
	}

	return nil
}

// buildError adds the way out to a build the machine refused to isolate.
// Every other failure says what it is: a patch that does not apply names
// itself and its hunks, and a script that failed names its log.
func (e *Engine) buildError(r *recipe.Recipe, err error) error {
	if !errors.Is(err, host.ErrNotIsolated) {
		return err
	}

	advice := "turn on nesting for the container this machine is, where its systemd then isolates a unit"
	if slices.Contains(r.Source.Build.Builders, recipe.BuilderContainer) {
		advice = "build in a container with --set " + recipe.SetBuilder + "=" + recipe.BuilderContainer + ", or " + advice
	}

	return errors.Wrap(err, "systemd on this machine does not shut the host builder in, as in a container that leaves parts of a unit's sandbox out, and brrito never builds with the network: %s", advice)
}

// buildFirst compiles the build of a plan that puts the instance on one the
// store does not hold yet, before the apply touches anything. A build can
// take half an hour, and one that fails, as on a patch that no longer
// applies, leaves the app running as it was: no journal, nothing stopped,
// nothing to undo.
//
// A download stays in its own step. The CA certificates a new machine checks
// it against are a package of the instance, which the step before installs,
// where a build installs what it needs itself.
func (e *Engine) buildFirst(ctx context.Context, plan *Plan) error {
	built := false

	for _, step := range plan.Steps {
		artifact, ok := step.resource.(*resource.Artifact)
		if !ok || artifact.Build == nil || (step.Action != ActionCreate && step.Action != ActionUpdate) {
			continue
		}

		if err := artifact.Fetch(ctx); err != nil {
			return errors.Wrap(err, "could not apply instance: %s", plan.Instance.Key)
		}

		built = true
	}

	if !built {
		return nil
	}

	// A build installs what fetches and patches its sources when the
	// machine lacks it, ahead of the instance's own steps for the same
	// packages. Those would then find them installed, as if by hand, and
	// a remove would leave them.
	for _, step := range plan.Steps {
		p, ok := step.resource.(*resource.Package)
		if ok && step.Action == ActionCreate && (step.ID == build.PatchPackage || step.ID == store.CAPackage) {
			p.Claim()
		}
	}

	return nil
}

// buildChanges returns a difference for each input of the build that the
// instance changes from the one it runs: the builder, and the user's
// patches. The artifact's own difference names two store directories, and
// nothing in them says what went into each.
func (e *Engine) buildChanges(i *instance) ([]resource.Difference, error) {
	if i.recorded == nil || i.program == nil {
		return nil, nil
	}

	running, err := e.recordedArtifact(i.recorded)
	if err != nil || running == nil || running.Build == nil {
		return nil, err
	}

	var changes []resource.Difference

	have, want := running.Build, i.program.Build

	if have.Builder != want.Builder {
		changes = append(changes, resource.Difference{Field: recipe.SetBuilder, Have: have.Builder, Want: want.Builder})
	}

	if !slices.Equal(have.Patches, want.Patches) {
		changes = append(changes, resource.Difference{Field: recipe.SetPatches, Have: patchList(have.Patches), Want: patchList(want.Patches)})
	}

	return changes, nil
}

// patchList writes patches for a difference: each with its source and the
// start of its hash, since a patch that was edited keeps its name.
func patchList(patches []resource.BuildPatch) string {
	if len(patches) == 0 {
		return "none"
	}

	names := make([]string, 0, len(patches))
	for _, patch := range patches {
		names = append(names, patch.Source+"/"+patch.Name+" "+patch.SHA256[:8])
	}

	return strings.Join(names, ", ")
}

// alter marks the artifact of a plan as changed when a bin of its build is
// no longer the file that was built, which only a check looks for: a repair
// finds the build in the store and compiles nothing.
func alter(plan *Plan) error {
	for n, step := range plan.Steps {
		artifact, ok := step.resource.(*resource.Artifact)
		if !ok || step.Action != ActionNone {
			continue
		}

		differences, err := artifact.Altered()
		if err != nil {
			return errors.Wrap(err, "could not check instance: %s", plan.Instance.Key)
		}

		if len(differences) == 0 {
			continue
		}

		// A repair finds the build in the store and leaves it.
		differences = append(differences, resource.Difference{
			Field: "store",
			Have:  "a build that changed after it was made",
			Want:  "built again: remove " + artifact.Dir + " and run brrito repair",
		})

		plan.Steps[n].Action = ActionUpdate
		plan.Steps[n].Differences = differences
	}

	return nil
}

// unaltered is the answer of a repair to a build that alter would report: a
// repair found it in the store and left it, so it does not say that all is
// well.
func unaltered(plan *Plan) error {
	for _, step := range plan.Steps {
		artifact, ok := step.resource.(*resource.Artifact)
		if !ok || step.Action != ActionNone {
			continue
		}

		differences, err := artifact.Altered()
		if err != nil {
			return errors.Wrap(err, "could not check instance: %s", plan.Instance.Key)
		}

		if len(differences) > 0 {
			return errors.New("instance %s runs a build that changed after it was made, and a repair compiles only what the store lacks: remove %s and run brrito repair again", plan.Instance.Key, artifact.Dir)
		}
	}

	return nil
}

// Build is what status shows of an instance brrito compiled.
type Build struct {
	// Builder is the builder it was compiled on.
	Builder string
	// Patches are the user's patches it was built with, each as its source
	// and its file name, and Skipped the recipe's patches it left out.
	Patches []string
	Skipped []string
}

// Summary says the build in a line, such as "built on the host, 1 patch of
// your own".
func (b *Build) Summary() string {
	return "built " + b.Where()
}

// Where says where the build is compiled and with how many of the user's
// patches, such as "in a container, no patches of your own". The recipe's
// patches are part of every build of the app, and are not counted.
func (b *Build) Where() string {
	where := "on the host"
	if b.Builder == recipe.BuilderContainer {
		where = "in a container"
	}

	switch len(b.Patches) {
	case 0:
		return where + ", no patches of your own"
	case 1:
		return where + ", 1 patch of your own"
	default:
		return where + ", " + strconv.Itoa(len(b.Patches)) + " patches of your own"
	}
}

// buildOf returns what state keeps of the build an instance runs, nil for
// one brrito did not compile. It comes from state alone, so it is there for
// an instance whose recipe left the catalog.
func (e *Engine) buildOf(instance *state.Instance) (*Build, error) {
	running, err := e.recordedArtifact(instance)
	if err != nil || running == nil || running.Build == nil {
		return nil, err
	}

	return shown(running.Build), nil
}

// shown is a build as status and a plan show it.
func shown(record *resource.ArtifactBuild) *Build {
	built := &Build{Builder: record.Builder, Skipped: record.Skipped}

	for _, patch := range record.Patches {
		built.Patches = append(built.Patches, patch.Source+"/"+patch.Name)
	}

	return built
}
