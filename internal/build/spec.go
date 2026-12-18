// Package build compiles an app on the machine from the sources a recipe's
// lock pins, with the recipe's patches and the user's applied, and puts what
// the build installed into the store as an artifact.
//
// A build is named by a hash over everything that goes into it, so two
// builds from the same inputs share one artifact and a change to any of
// them is another. What comes out is not hashed: a compile is not the same
// twice bit for bit.
package build

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

// patchPolicy is what happens to a patch of the recipe's whose source a
// build does not fetch.
type patchPolicy int

const (
	// patchSkip leaves the patch out, whatever the reason the source is
	// not there. The hash then covers the patches that applied alone.
	patchSkip patchPolicy = iota
	// patchSkipOtherBuilder leaves the patch out when the source is one of
	// the build's that another builder fetches, such as a library the
	// container build compiles and the host build takes from apt. It fails
	// the build when no builder fetches the source for this version: the
	// source was renamed or dropped, and the patch would go with it
	// without a word.
	patchSkipOtherBuilder
	// patchFail fails the build.
	patchFail
)

// recipePatchWithoutSource is the policy in use. It is one value to
// change.
var recipePatchWithoutSource = patchSkip

var (
	rxpArch = regexp.MustCompile(`^[a-z0-9_]{1,16}$`)
	// A release as the machine's os-release gives it, ID-VERSION_ID.
	rxpRelease = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)
)

// Patch is one patch of a source.
type Patch struct {
	// Source is the name the lock gives the source the patch applies to.
	Source string
	// Name is the patch's file name.
	Name    string
	Content string
}

// SHA256 is the hash of the patch's content.
func (p Patch) SHA256() string {
	return sum(p.Content)
}

// path is where a recipe keeps the patch.
func (p Patch) path() string {
	return "build/patches/" + p.Source + "/" + p.Name
}

// Request is what to build: a version of a recipe, for a set of variant
// values, on one builder.
type Request struct {
	Recipe  *recipe.Recipe
	Version string
	// Variants holds a value for every variant the recipe declares.
	Variants map[string]string
	// Arch is the architecture the build runs on, as Go names it.
	Arch string
	// Builder is recipe.BuilderContainer or recipe.BuilderHost.
	Builder string
	// Release is the machine's release, ID-VERSION_ID, which the host
	// builder compiles against. The container builder has no use for it.
	Release string
	// Patches are the user's, which apply after the recipe's.
	Patches []Patch
}

// Spec is a build with everything that goes into it worked out: which
// sources it fetches, which patches apply and where it runs. Resolve makes
// one, and nothing in it changes afterwards.
type Spec struct {
	App     string
	Version string
	Arch    string
	Builder string
	// Variants are the variant values the build is of.
	Variants map[string]string
	// Image is the builder image by its repository and digest, for the
	// container builder.
	Image string
	// Release is the release the host builder compiles against.
	Release string
	// Sources are the ones the builder fetches, in name order.
	Sources []recipe.BuildSource
	// Bins are the executables the script installs.
	Bins []string
	// Packages are what the script needs: the image's packages for the
	// container builder, apt's for the host builder.
	Packages []string
	// RecipePatches are the recipe's patches that apply, in the order they
	// do.
	RecipePatches []Patch
	// Skipped are the recipe's patches the build leaves out, by their path
	// in the recipe, because it fetches no source of theirs.
	Skipped []string
	// Patches are the user's, in the order they apply.
	Patches []Patch

	script string
}

// Resolve works out a build from a request and refuses one that cannot
// run: a version or variant values the lock has no build of, a builder the
// recipe does not list, a release the host build leaves out, or a user's
// patch for a source the build does not fetch.
//
// It reads nothing of the machine, so a caller can ask for the build's ID
// before deciding whether anything changes.
func Resolve(req Request) (*Spec, error) {
	if req.Recipe == nil || req.Recipe.Source.Build == nil {
		return nil, errors.New("recipe has no build source")
	}

	r := req.Recipe
	def := r.Source.Build

	if !slices.Contains(def.Builders, req.Builder) {
		return nil, errors.New("recipe %s does not build on builder '%s': it lists %s", r.Name, req.Builder, strings.Join(def.Builders, ", "))
	}

	if !rxpArch.MatchString(req.Arch) {
		return nil, errors.New("architecture '%s' is not one a build can be of", req.Arch)
	}

	sources, others, err := lockedSources(req)
	if err != nil {
		return nil, err
	}

	spec := &Spec{
		App:      r.Name,
		Version:  req.Version,
		Arch:     req.Arch,
		Builder:  req.Builder,
		Variants: maps.Clone(req.Variants),
		Sources:  sources,
		Bins:     slices.Clone(def.Bins),
		script:   r.Scripts[def.Script],
	}

	if err := spec.setBuilder(req); err != nil {
		return nil, err
	}

	if err := spec.setRecipePatches(r, others); err != nil {
		return nil, err
	}

	if err := spec.setUserPatches(req.Patches); err != nil {
		return nil, err
	}

	if err := spec.stored().Validate(); err != nil {
		return nil, errors.Wrap(err, "could not resolve build of %s", r.Name)
	}

	return spec, nil
}

// lockedSources returns the sources the lock pins for the request's version
// and variant values that its builder fetches, in name order, and the
// names of the ones only another builder fetches.
func lockedSources(req Request) ([]recipe.BuildSource, []string, error) {
	r := req.Recipe

	if r.Lock == nil {
		return nil, nil, errors.New("recipe %s has no lock", r.Name)
	}

	version, ok := r.Lock.Find(req.Version)
	if !ok {
		return nil, nil, errors.New("the lock of %s has no version %s, and a build needs the sources the lock pins", r.Name, req.Version)
	}

	locked, ok := version.Build(req.Variants)
	if !ok {
		if len(req.Variants) == 0 {
			return nil, nil, errors.New("the lock of %s has no build of version %s", r.Name, req.Version)
		}

		return nil, nil, errors.New("the lock of %s has no build of version %s with %s", r.Name, req.Version, recipe.FormatVariants(req.Variants))
	}

	sources := locked.SourcesOf(req.Builder, req.Arch)
	if len(sources) == 0 {
		return nil, nil, errors.New("the lock of %s has no source for builder %s on %s in version %s", r.Name, req.Builder, req.Arch, req.Version)
	}

	slices.SortFunc(sources, func(a, b recipe.BuildSource) int { return cmp.Compare(a.Name, b.Name) })

	var others []string

	for _, src := range locked.Sources {
		if !src.For(req.Builder) {
			others = append(others, src.Name)
		}
	}

	return sources, others, nil
}

func (s *Spec) setBuilder(req Request) error {
	def := req.Recipe.Source.Build

	if req.Builder == recipe.BuilderContainer {
		// The tag is for people to read, and Podman goes by the digest.
		reference, digest, _ := strings.Cut(def.Container.Image, "@")
		repository, _, _ := strings.CutLast(reference, ":")

		s.Image = repository + "@" + digest
		s.Packages = slices.Clone(def.Container.Packages)

		return nil
	}

	if !rxpRelease.MatchString(req.Release) {
		return errors.New("release '%s' is not one a host build can be of: it is the machine's ID-VERSION_ID, such as debian-13", req.Release)
	}

	if reason, unsupported := def.Host.UnsupportedFor(req.Release, req.Variants); unsupported {
		return errors.New("recipe %s does not build on the host on %s: %s", req.Recipe.Name, req.Release, reason)
	}

	packages, err := def.Host.PackagesFor(req.Release)
	if err != nil {
		return errors.Wrap(err, "could not resolve build of %s", req.Recipe.Name)
	}

	s.Release = req.Release
	s.Packages = packages

	return nil
}

func (s *Spec) hasSource(name string) bool {
	return slices.ContainsFunc(s.Sources, func(src recipe.BuildSource) bool { return src.Name == name })
}

// keptAsFile reports whether a source of the build is one brrito does not
// unpack, such as a Python wheel, which leaves a patch nothing to apply to.
func (s *Spec) keptAsFile(name string) bool {
	return slices.ContainsFunc(s.Sources, func(src recipe.BuildSource) bool { return src.Name == name && src.File() != "" })
}

func (s *Spec) sourceNames() string {
	names := make([]string, 0, len(s.Sources))
	for _, src := range s.Sources {
		names = append(names, src.Name)
	}

	return strings.Join(names, ", ")
}

// setRecipePatches takes the recipe's patches of the sources the build
// fetches, in the order the recipe lists them, which is the order of their
// paths. others names the sources of this build that only another builder
// fetches.
func (s *Spec) setRecipePatches(r *recipe.Recipe, others []string) error {
	for _, patch := range r.Source.Build.Patches {
		// The recipe's own checks refused a path that names no source.
		source, _ := recipe.PatchSource(patch)

		if s.keptAsFile(source) {
			return errors.New("patch %s of recipe %s is for source %s, which is a file the build takes as it is and brrito does not unpack", patch, r.Name, source)
		}

		if s.hasSource(source) {
			s.RecipePatches = append(s.RecipePatches, Patch{
				Source:  source,
				Name:    patch[strings.LastIndex(patch, "/")+1:],
				Content: r.Patches[patch],
			})

			continue
		}

		skip := recipePatchWithoutSource == patchSkip ||
			recipePatchWithoutSource == patchSkipOtherBuilder && slices.Contains(others, source)
		if !skip {
			return errors.New("patch %s of recipe %s is for source %s, which the build of version %s on builder %s does not fetch: it fetches %s", patch, r.Name, source, s.Version, s.Builder, s.sourceNames())
		}

		s.Skipped = append(s.Skipped, patch)
	}

	return nil
}

// setUserPatches takes the user's patches in the order they apply: by
// source, and by name within one. A patch of a source the build does not
// fetch is refused and not left out as a recipe's is: the user asked for a
// program with that patch, and a build without it would look like one.
func (s *Spec) setUserPatches(patches []Patch) error {
	patches = slices.Clone(patches)
	slices.SortFunc(patches, func(a, b Patch) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Name, b.Name))
	})

	for n, patch := range patches {
		if err := recipe.CheckPatch(patch.Source, patch.Name, patch.Content); err != nil {
			return err //nolint:wrapcheck // The check names the patch and its source.
		}

		if !s.hasSource(patch.Source) {
			return errors.New("patch %s is for source %s, which this build of %s on builder %s does not fetch: it fetches %s", patch.Name, patch.Source, s.App, s.Builder, s.sourceNames())
		}

		if s.keptAsFile(patch.Source) {
			return errors.New("patch %s is for source %s, which is a file the build takes as it is and brrito does not unpack: a patch needs a source that is a tarball", patch.Name, patch.Source)
		}

		if n > 0 && patches[n-1].Source == patch.Source && patches[n-1].Name == patch.Name {
			return errors.New("patch %s of source %s is given twice", patch.Name, patch.Source)
		}
	}

	s.Patches = patches

	return nil
}

// Hash is the sha256 over everything that goes into the build, each on a
// line of its own that starts with what it is. No name in it can hold a
// line break, and only a bin can hold a space, at the end of its line.
//
// The first line keeps a build apart from a download, whose hash starts
// with a digest or a format. The packages are not in it, nor the versions
// of the compiler and the libraries apt has: a compiler that apt moved on
// rebuilds nothing.
func (s *Spec) Hash() string {
	lines := []string{"build"}

	for _, src := range s.Sources {
		lines = append(lines, "source "+src.Name+" "+src.SHA256)
	}

	lines = append(lines, s.definitionLines()...)

	for _, bin := range slices.Sorted(slices.Values(s.Bins)) {
		lines = append(lines, "bin "+bin)
	}

	lines = append(lines, "variants "+recipe.FormatVariants(s.Variants), "arch "+s.Arch)

	if s.Builder == recipe.BuilderContainer {
		_, digest, _ := strings.Cut(s.Image, "@")
		lines = append(lines, "builder "+s.Builder+" "+digest)
	} else {
		lines = append(lines, "builder "+s.Builder+" "+s.Release)
	}

	for _, patch := range s.Patches {
		lines = append(lines, "user-patch "+patch.Source+" "+patch.Name+" "+patch.SHA256())
	}

	return sum(strings.Join(lines, "\n") + "\n")
}

// definitionLines are the script and the recipe's patches that apply.
func (s *Spec) definitionLines() []string {
	lines := make([]string, 0, 1+len(s.RecipePatches))
	lines = append(lines, "script "+sum(s.script))

	for _, patch := range s.RecipePatches {
		lines = append(lines, "patch "+patch.path()+" "+patch.SHA256())
	}

	return lines
}

// Definition is the sha256 over the script and the recipe's patches that
// apply: what the recipe gives a build beside its sources. Two builds with
// the same one came from the same recipe's definition.
func (s *Spec) Definition() string {
	return sum(strings.Join(s.definitionLines(), "\n") + "\n")
}

// ID names the build's directory in the store: the version, then the start
// of the hash.
func (s *Spec) ID() string {
	return s.stored().ID()
}

func (s *Spec) stored() store.Build {
	return store.Build{App: s.App, Version: s.Version, Hash: s.Hash(), Bins: s.Bins}
}

func sum(content string) string {
	hash := sha256.Sum256([]byte(content))

	return hex.EncodeToString(hash[:])
}
