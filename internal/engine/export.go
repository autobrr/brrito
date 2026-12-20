package engine

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

// ManifestSchema is the version of the manifest's shape.
const ManifestSchema = 1

const (
	archiveSuffix  = ".tar.gz"
	checksumSuffix = ".sha256"
	manifestSuffix = ".manifest.json"

	exportDirMode  fs.FileMode = 0o755
	exportFileMode fs.FileMode = 0o644
)

// ExportRequest names a build to compile with no instance, and where its
// files go.
type ExportRequest struct {
	Recipe string
	// Version is one the lock has a build of. Empty is the newest it has
	// for the variant values.
	Version string
	// Set holds variant values, and the two settings a build has: the
	// builder and a directory of patches.
	Set map[string]string
	// Arch is the architecture the build is of, which has to be the
	// machine's. Empty is the machine's.
	Arch string
	// Output is the directory the files are written to, an absolute path.
	// It is made when it is not there.
	Output string
	// Brrito says which brrito ran the build, for the manifest.
	Brrito ManifestBrrito
}

// Export is a build written out as files.
type Export struct {
	// Archive, Checksum and ManifestFile are the paths of the three files.
	Archive      string
	Checksum     string
	ManifestFile string
	// Manifest is what the manifest file holds.
	Manifest Manifest
	// Built says this call compiled the build. It is false for one the
	// store held already, which was packed as it was.
	Built bool
	// Log is the file the compile's output is in, when this call compiled.
	Log string
}

// Manifest says what an exported archive is and what it was built from. It
// holds no time and no path of the machine, so the same build gives the
// same manifest.
type Manifest struct {
	Schema   int               `json:"schema"`
	Recipe   string            `json:"recipe"`
	Version  string            `json:"version"`
	Variants map[string]string `json:"variants,omitzero"`
	Arch     string            `json:"arch"`
	// File is the archive's name, beside the manifest.
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// Format and Bins are what a prebuilt source of the archive names.
	Format string         `json:"format"`
	Bins   []string       `json:"bins"`
	Build  ManifestBuild  `json:"build"`
	Brrito ManifestBrrito `json:"brrito"`
}

// encode writes the manifest as the file holds it: indented, with the keys
// of every map in order, and a line break at its end.
func (m Manifest) encode() ([]byte, error) {
	data, err := json.Marshal(m, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return nil, err //nolint:wrapcheck // The caller names the build.
	}

	return append(data, '\n'), nil
}

// ManifestBuild is what went into a build, and the hash of each program
// that came out.
type ManifestBuild struct {
	// ID is the build's name in the store, and Hash the whole hash over
	// its inputs that the ID starts.
	ID   string `json:"id"`
	Hash string `json:"hash"`
	// Definition is the hash over the recipe's script and its patches
	// that applied.
	Definition string `json:"definition"`
	// Identity is the hash the build is published by, the same on every
	// architecture, which build.Identity gives again from brrito's main for
	// a release that is current. A build with patches of the user's has
	// none, and neither has one the store held already: see identityOf.
	Identity string `json:"identity,omitzero"`
	Builder  string `json:"builder"`
	// Image is the builder image of a container build, by digest, and
	// Release the release a host build was compiled against.
	Image   string           `json:"image,omitzero"`
	Release string           `json:"release,omitzero"`
	Sources []ManifestSource `json:"sources"`
	// Patches are the user's own, from --set patches.
	Patches []resource.BuildPatch `json:"patches,omitzero"`
	// Skipped are the recipe's patches the build left out, since it
	// fetches no source of theirs.
	Skipped []string          `json:"skipped,omitzero"`
	Outputs map[string]string `json:"outputs"`
}

type ManifestSource struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// ManifestBrrito is the brrito that ran a build.
type ManifestBrrito struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitzero"`
	// Modified says the checkout brrito was compiled from had changes the
	// commit does not hold.
	Modified bool `json:"modified,omitzero"`
}

// Export compiles a version of a recipe with no instance, and writes what
// the build installed to the output directory as three files: a .tar.gz
// that a prebuilt source of the tar.gz format unpacks, its .sha256 as
// sha256sum checks it, and a manifest. Each is named after the recipe, the
// version, the variant values and the architecture, and a host build after
// its release too, so that every build of a recipe can share a directory.
//
// The build goes through the store, as an instance's does: one the store
// holds already is packed as it is, and one compiled here stays for an
// instance of the same inputs.
//
// It builds in a container unless the request sets the other builder. It
// compiles for the machine it runs on alone.
func (e *Engine) Export(ctx context.Context, req ExportRequest) (*Export, error) {
	unlock, err := e.lock("could not start build")
	if err != nil {
		return nil, err
	}

	defer unlock()

	r, err := e.recipes.FindByName(req.Recipe)
	if err != nil {
		if errors.Is(err, catalog.ErrNotFound) {
			return nil, errors.MarkInvalid(err)
		}

		return nil, err //nolint:wrapcheck // The catalog's error names the recipe.
	}

	spec, err := e.exportSpec(ctx, r, req)
	if err != nil {
		return nil, err
	}

	name := exportName(spec)

	export := &Export{
		Archive:      filepath.Join(req.Output, name+archiveSuffix),
		Checksum:     filepath.Join(req.Output, name+archiveSuffix+checksumSuffix),
		ManifestFile: filepath.Join(req.Output, name+manifestSuffix),
	}

	if err := e.exportDir(req.Output, export); err != nil {
		return nil, err
	}

	res, err := e.exportBuild(ctx, r, spec, export)
	if err != nil {
		return nil, err
	}

	// The checksum and the manifest of a build before, under the same names,
	// go before the archive changes. A run that is killed then leaves an
	// archive alone, or one with its own checksum, and never one beside
	// another archive's.
	for _, stale := range []string{export.Checksum, export.ManifestFile} {
		if err := e.host.Remove(stale); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.Wrap(err, "could not replace the files of build %s of %s", res.ID, r.Name)
		}
	}

	packed, err := store.Pack(ctx, e.host, res.Dir, export.Archive)
	if err != nil {
		return nil, errors.Wrap(err, "could not write build %s of %s", res.ID, r.Name)
	}

	export.Manifest = newManifest(spec, res, filepath.Base(export.Archive), packed, req.Brrito)

	// The line sha256sum --check reads, with the archive beside it.
	checksum := packed.SHA256 + "  " + filepath.Base(export.Archive) + "\n"

	if err := e.host.WriteFile(export.Checksum, []byte(checksum), exportFileMode); err != nil {
		return nil, errors.Wrap(err, "could not write checksum of build %s of %s", res.ID, r.Name)
	}

	data, err := export.Manifest.encode()
	if err != nil {
		return nil, errors.Wrap(err, "could not encode manifest of build %s of %s", res.ID, r.Name)
	}

	if err := e.host.WriteFile(export.ManifestFile, data, exportFileMode); err != nil {
		return nil, errors.Wrap(err, "could not write manifest of build %s of %s", res.ID, r.Name)
	}

	return export, nil
}

// exportSpec works out the build a request names.
func (e *Engine) exportSpec(ctx context.Context, r *recipe.Recipe, req ExportRequest) (*build.Spec, error) {
	def := r.Source.Build
	if def == nil {
		return nil, errors.Invalid("recipe %s has no build source, so there is nothing to compile", r.Name)
	}

	if e.builder == nil {
		return nil, errors.New("could not build %s: this brrito has no builder", r.Name)
	}

	// A build for another architecture would need a compiler for it in
	// every definition, and an emulator to run what a build runs of its
	// own output. The flag is there for a script to say what it expects.
	if req.Arch != "" && req.Arch != e.arch {
		return nil, errors.Invalid("this machine is %s and brrito builds for the machine it runs on alone, so it cannot build for '%s': run brrito build on a machine of that architecture", e.arch, req.Arch)
	}

	variants, builder, patchDir, err := exportSettings(r, req.Set)
	if err != nil {
		return nil, err
	}

	if !slices.Contains(def.Builders, builder) {
		refusal := "recipe " + r.Name + " does not build on the " + builder + " builder"
		if _, asked := req.Set[recipe.SetBuilder]; asked {
			return nil, errors.Invalid("%s: it lists %s", refusal, strings.Join(def.Builders, ", "))
		}

		return nil, errors.Invalid("%s, which brrito build takes unless told otherwise: build it with --set %s=%s", refusal, recipe.SetBuilder, def.Builders[0])
	}

	version := req.Version
	if version == "" {
		newest, ok := r.Lock.Newest(recipe.SourceBuild, e.arch, variants)
		if !ok {
			return nil, errors.Invalid("the lock of recipe %s has no build%s", r.Name, withVariants(variants))
		}

		version = newest.Version
	}

	request := build.Request{
		Recipe:   r,
		Version:  version,
		Variants: variants,
		Arch:     e.arch,
		Builder:  builder,
	}

	if request.Patches, err = e.exportPatches(r, patchDir); err != nil {
		return nil, err
	}

	if builder == recipe.BuilderHost {
		if request.Release, err = e.release(); err != nil {
			return nil, errors.Wrap(err, "could not build %s on the host", r.Name)
		}
	}

	spec, err := build.Resolve(request)
	if err != nil {
		// What Resolve refuses is the request's: a version or variant values
		// the lock has no build of, a release the host build leaves out, or
		// a patch of a source the build does not fetch.
		return nil, errors.MarkInvalid(errors.Wrap(err, "could not build %s", r.Name))
	}

	if err := e.checkPodman(ctx, r, spec); err != nil {
		return nil, err
	}

	return spec, nil
}

// checkPodman refuses a container build on a machine with no Podman, before
// any source is fetched. An instance's container build requires an
// installed Podman recipe, and this one takes any Podman the machine has, as
// a CI runner's.
func (e *Engine) checkPodman(ctx context.Context, r *recipe.Recipe, spec *build.Spec) error {
	if spec.Builder != recipe.BuilderContainer {
		return nil
	}

	_, err := e.host.ImageExists(ctx, spec.Image)
	if !errors.Is(err, host.ErrNoPodman) {
		// Whatever else is wrong with Podman, the build says with its log.
		return nil
	}

	advice := "install it with brrito install podman or from the release's packages"
	if slices.Contains(r.Source.Build.Builders, recipe.BuilderHost) {
		advice += ", or build on the host with --set " + recipe.SetBuilder + "=" + recipe.BuilderHost
	}

	return errors.Wrap(err, "could not build %s in a container: %s", r.Name, advice)
}

// exportSettings sorts what a request sets into variant values, the builder
// and the directory of patches. A variant the request leaves out has the
// recipe's default, and the builder is the container's.
func exportSettings(r *recipe.Recipe, set map[string]string) (variants map[string]string, builder, patchDir string, err error) {
	builder = recipe.BuilderContainer

	if len(r.Variants) > 0 {
		variants = make(map[string]string, len(r.Variants))

		for name, variant := range r.Variants {
			variants[name] = variant.Default
		}
	}

	// In name order, so a request with two bad names fails on the same one
	// each time.
	for _, name := range slices.Sorted(maps.Keys(set)) {
		value := set[name]
		variant, isVariant := r.Variants[name]
		_, isInput := r.Inputs[name]

		switch {
		case name == recipe.SetBuilder:
			if value != recipe.BuilderContainer && value != recipe.BuilderHost {
				return nil, "", "", errors.Invalid("%s is '%s' and has to be %s or %s", recipe.SetBuilder, value, recipe.BuilderContainer, recipe.BuilderHost)
			}

			builder = value
		case name == recipe.SetPatches:
			if value == "" {
				return nil, "", "", errors.Invalid("%s is empty: name a directory, or leave it out for no patches of your own", recipe.SetPatches)
			}

			patchDir = value
		case isVariant && !slices.Contains(variant.Values, value):
			return nil, "", "", errors.Invalid("variant '%s' is '%s' and has to be one of %s", name, value, strings.Join(variant.Values, ", "))
		case isVariant:
			variants[name] = value
		case isInput:
			return nil, "", "", errors.Invalid("'%s' is an input of an instance of %s, and a build has no instance: it takes the recipe's variants, %s and %s", name, r.Name, recipe.SetBuilder, recipe.SetPatches)
		default:
			return nil, "", "", errors.Invalid("recipe %s has no variant '%s'", r.Name, name)
		}
	}

	return variants, builder, patchDir, nil
}

// exportPatches reads the patches of a directory the request names. A build
// with no instance has no directory of its own, so without one it has no
// patches but the recipe's.
func (e *Engine) exportPatches(r *recipe.Recipe, dir string) ([]build.Patch, error) {
	if dir == "" {
		return nil, nil
	}

	if err := checkDir(recipe.SetPatches, dir); err != nil {
		return nil, err
	}

	info, err := e.host.Stat(dir)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, errors.Invalid("%s '%s' is not there", recipe.SetPatches, dir)
	case err != nil:
		return nil, errors.Wrap(err, "could not check %s", recipe.SetPatches)
	case !info.IsDir():
		return nil, errors.Invalid("%s '%s' is not a directory", recipe.SetPatches, dir)
	}

	patches, err := build.LoadPatches(e.host, dir, r.Name)
	if err != nil {
		// A file among the patches that is no patch is the user's to move.
		return nil, errors.MarkInvalid(errors.Wrap(err, "could not use the patches in %s", dir))
	}

	return patches, nil
}

// checkDir holds a directory a request names to an absolute path written
// one way, which a message and the manifest's reader can go by.
func checkDir(what, dir string) error {
	if err := recipe.CheckValue(dir); err != nil {
		return errors.MarkInvalid(errors.Wrap(err, "invalid value for %s", what))
	}

	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errors.Invalid("%s '%s' has to be the absolute path of a directory, written without . or .. or a slash at its end", what, dir)
	}

	return nil
}

// exportDir makes the directory the files go to. It is checked before the
// build, which can take half an hour and would then have nowhere to go.
func (e *Engine) exportDir(dir string, export *Export) error {
	if dir == "" {
		return errors.Invalid("a build needs a directory to write its files to")
	}

	if err := checkDir("the output directory", dir); err != nil {
		return err
	}

	info, err := e.host.Stat(dir)

	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return errors.Wrap(err, "could not check output directory")
	case !info.IsDir():
		return errors.Invalid("the output directory '%s' is not a directory", dir)
	}

	// A file or a symlink under a name is replaced. A directory is not.
	for _, name := range []string{export.Archive, export.Checksum, export.ManifestFile} {
		if info, err := e.host.Lstat(name); err == nil && info.IsDir() {
			return errors.Invalid("'%s' is a directory, where the build writes a file of that name", name)
		}
	}

	if err := e.host.MkdirAll(dir, exportDirMode); err != nil {
		return errors.Wrap(err, "could not create output directory")
	}

	return nil
}

// exportBuild puts the build into the store, and says so before a compile,
// as an instance's build does.
func (e *Engine) exportBuild(ctx context.Context, r *recipe.Recipe, spec *build.Spec, export *Export) (build.Result, error) {
	dir := e.builder.Dir(spec)

	_, err := e.host.Stat(dir)
	compiles := errors.Is(err, fs.ErrNotExist)

	event := Event{Kind: resource.KindArtifact, ID: spec.ID(), Builder: spec.Builder, Log: e.builder.LogPath(spec)}

	if compiles {
		event.Type = EventBuild
		e.listener(event)
	}

	res, err := e.builder.Build(ctx, spec)
	if err != nil {
		return res, e.buildError(r, err)
	}

	if compiles {
		event.Type = EventBuilt
		e.listener(event)

		export.Built = true
		export.Log = res.Log

		// An instance that ran this build before its directory left the
		// store recorded the hashes of the compile before.
		if err := e.rebuilt(state.Key{}, dir, res.Outputs); err != nil {
			return res, err
		}

		return res, nil
	}

	return res, e.unaltered(spec, dir, res.Outputs)
}

// unaltered refuses to write out a build the store held already when an
// instance that runs it recorded other programs than it holds now, which is
// what doctor reports of that instance. A build no instance runs has no
// such record, and is taken as it is.
func (e *Engine) unaltered(spec *build.Spec, dir string, outputs map[string]string) error {
	keys, err := e.state.List()
	if err != nil {
		return errors.Wrap(err, "could not check build %s of %s", spec.ID(), spec.App)
	}

	for _, key := range keys {
		// An instance whose state does not read says nothing of the build.
		instance, err := e.state.FindByKey(key)
		if err != nil {
			continue
		}

		running, err := e.recordedArtifact(instance)
		if err != nil || running == nil || running.Build == nil || running.Dir != dir || len(running.Build.Outputs) == 0 {
			continue
		}

		if !maps.Equal(running.Build.Outputs, outputs) {
			return errors.New("build %s of %s is in the store and changed after it was made, going by what instance %s recorded of it, so it is not written out: remove %s and run brrito build again, which compiles it", spec.ID(), spec.App, key, dir)
		}
	}

	return nil
}

// exportName names a build's files: the recipe, the version, each variant
// with its value in name order, the architecture and, for a host build, the
// release its program is linked to. The parts are joined by dashes and hold
// no = and no space, which not every place a file is published to takes in
// a name.
func exportName(spec *build.Spec) string {
	parts := []string{spec.App, spec.Version}

	for _, name := range slices.Sorted(maps.Keys(spec.Variants)) {
		parts = append(parts, name, spec.Variants[name])
	}

	parts = append(parts, spec.Arch)

	if spec.Builder == recipe.BuilderHost {
		parts = append(parts, spec.Release)
	}

	return strings.Join(parts, "-")
}

func newManifest(spec *build.Spec, res build.Result, file string, packed store.Packed, brrito ManifestBrrito) Manifest {
	record := recordOf(spec)

	m := Manifest{
		Schema:   ManifestSchema,
		Recipe:   spec.App,
		Version:  spec.Version,
		Variants: maps.Clone(spec.Variants),
		Arch:     spec.Arch,
		File:     file,
		SHA256:   packed.SHA256,
		Size:     packed.Size,
		Format:   string(store.FormatTarGz),
		Bins:     slices.Sorted(slices.Values(spec.Bins)),
		Build: ManifestBuild{
			ID:         res.ID,
			Hash:       spec.Hash(),
			Definition: record.Definition,
			Identity:   identityOf(spec, res.Built),
			Builder:    record.Builder,
			Image:      record.Image,
			Release:    record.Release,
			Sources:    make([]ManifestSource, 0, len(spec.Sources)),
			Patches:    record.Patches,
			Skipped:    record.Skipped,
			Outputs:    res.Outputs,
		},
		Brrito: brrito,
	}

	for _, src := range spec.Sources {
		m.Build.Sources = append(m.Build.Sources, ManifestSource{Name: src.Name, URL: src.URL, SHA256: src.SHA256})
	}

	return m
}

// identityOf is the identity a build's manifest carries, which says the
// archive was compiled from what the identity is over. A build with patches
// of the user's has none, since it is not the recipe's build. Nor has one
// this run took from the store: the store keys a build by its hash, which
// leaves the packages out, so a build compiled before a package was added is
// taken as it is and would carry an identity of packages it never had.
// autobrr/brrito-builds publishes only what a run compiled.
func identityOf(spec *build.Spec, built bool) string {
	if len(spec.Patches) > 0 || !built {
		return ""
	}

	return spec.Identity()
}
