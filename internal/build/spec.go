// Package build compiles an app on the machine from the sources a recipe's
// lock pins, with the recipe's patches and the user's applied, and puts what
// the build installed into the store as an artifact.
//
// A build is named by a hash over everything that goes into it, so two
// builds from the same inputs share one artifact and a change to any of
// them is another. What comes out is not hashed: a compile is not the same
// twice bit for bit.
//
// A build has two hashes. Hash names it in the store and differs per
// architecture and with the user's patches. Identity names a build as
// autobrr/brrito-builds publishes it, the same for amd64 and arm64, and is
// what tells a published release that still matches the lock from one the
// lock has moved past.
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

// publishedArchs are the architectures a published build is made for, and
// Identity has to be the same on each.
var publishedArchs = []string{"amd64", "arm64"}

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
	// published are the sources the builder fetches on every architecture,
	// by name and then architecture, which Identity is over.
	published []recipe.BuildSource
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

	locked, err := lockedSources(req)
	if err != nil {
		return nil, err
	}

	spec := &Spec{
		App:       r.Name,
		Version:   req.Version,
		Arch:      req.Arch,
		Builder:   req.Builder,
		Variants:  maps.Clone(req.Variants),
		Sources:   locked.sources,
		Bins:      slices.Clone(def.Bins),
		script:    r.Scripts[def.Script],
		published: locked.published,
	}

	if err := spec.setBuilder(req); err != nil {
		return nil, err
	}

	if err := spec.setRecipePatches(r, locked.others); err != nil {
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

// locked is what the lock pins for a build.
type locked struct {
	// sources are the ones the build fetches, in name order.
	sources []recipe.BuildSource
	// published are the ones its builder fetches on any architecture, by
	// name and then architecture.
	published []recipe.BuildSource
	// others names the sources only another builder fetches.
	others []string
}

// lockedSources returns the sources the lock pins for the request's version
// and variant values.
func lockedSources(req Request) (locked, error) {
	r := req.Recipe

	if r.Lock == nil {
		return locked{}, errors.New("recipe %s has no lock", r.Name)
	}

	version, ok := r.Lock.Find(req.Version)
	if !ok {
		return locked{}, errors.New("the lock of %s has no version %s, and a build needs the sources the lock pins", r.Name, req.Version)
	}

	build, ok := version.Build(req.Variants)
	if !ok {
		if len(req.Variants) == 0 {
			return locked{}, errors.New("the lock of %s has no build of version %s", r.Name, req.Version)
		}

		return locked{}, errors.New("the lock of %s has no build of version %s with %s", r.Name, req.Version, recipe.FormatVariants(req.Variants))
	}

	l := locked{
		sources:   build.SourcesOf(req.Builder, req.Arch),
		published: build.SourcesFor(req.Builder),
	}

	if len(l.sources) == 0 {
		return locked{}, errors.New("the lock of %s has no source for builder %s on %s in version %s", r.Name, req.Builder, req.Arch, req.Version)
	}

	slices.SortFunc(l.sources, func(a, b recipe.BuildSource) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(l.published, func(a, b recipe.BuildSource) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Arch, b.Arch))
	})

	for _, src := range build.Sources {
		if !src.For(req.Builder) {
			l.others = append(l.others, src.Name)
		}
	}

	return l, nil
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
	lines := make([]string, 0, 4+len(s.Sources)+len(s.RecipePatches)+len(s.Bins)+len(s.Patches))
	lines = append(lines, "build")

	for _, src := range s.Sources {
		lines = append(lines, "source "+src.Name+" "+src.SHA256)
	}

	lines = append(lines, s.definitionLines()...)

	for _, bin := range slices.Sorted(slices.Values(s.Bins)) {
		lines = append(lines, "bin "+bin)
	}

	lines = append(lines, "variants "+recipe.FormatVariants(s.Variants), "arch "+s.Arch)

	lines = append(lines, s.builderLine())

	for _, patch := range s.Patches {
		lines = append(lines, "user-patch "+patch.Source+" "+patch.Name+" "+patch.SHA256())
	}

	return sum(strings.Join(lines, "\n") + "\n")
}

// builderLine is the builder with the image's digest, or the release a host
// build compiles against.
func (s *Spec) builderLine() string {
	if s.Builder == recipe.BuilderContainer {
		_, digest, _ := strings.Cut(s.Image, "@")

		return "builder " + s.Builder + " " + digest
	}

	return "builder " + s.Builder + " " + s.Release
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

// Identity is the sha256 a build is published by: the hash of what the
// recipe and its lock give a build of a version, variant values and builder,
// the same on every architecture and whatever patches of the user's the
// build applies. Each input is on a line of its own that starts with what it
// is, in this order:
//
//	publish
//	version <version>
//	source <name> <sha256> [<arch>]    every source the builder fetches on any architecture, by name and then architecture
//	script <sha256>
//	patch <path> <sha256>              the recipe's patches that apply, in order
//	bin <path>                         sorted
//	variants <name>=<value> …          as FormatVariants writes them
//	builder container <digest>         or builder host <ID-VERSION_ID>
//	package <name>                     sorted, the image's or apt's
//
// A source for one architecture carries it, so the amd64 build and the arm64
// build list the same lines. The version is in it since the script sees it
// as BRRITO_VERSION. The packages are in it, where Hash leaves them out: a
// store that has a build keeps it when a package is added, and a published
// build is made again, since the program everyone downloads may link what
// the package brought. A host build's release is in it as the container
// builder's image is: the program links that release's libraries, and a
// move to another release or to an image is another build to publish.
// brrito's own part of a build, how it runs the script and the container, is
// not in it, as it is not in Hash: the manifest names the brrito commit.
//
// The user's patches are not in it either, and a build with any is no
// published build whatever its identity says. A caller that writes the
// identity down as a published build's checks Patches first.
func (s *Spec) Identity() string {
	lines := make([]string, 0, 5+len(s.published)+len(s.RecipePatches)+len(s.Bins)+len(s.Packages))
	lines = append(lines, "publish", "version "+s.Version)

	for _, src := range s.published {
		line := "source " + src.Name + " " + src.SHA256
		if src.Arch != "" {
			line += " " + src.Arch
		}

		lines = append(lines, line)
	}

	lines = append(lines, s.definitionLines()...)

	for _, bin := range slices.Sorted(slices.Values(s.Bins)) {
		lines = append(lines, "bin "+bin)
	}

	lines = append(lines, "variants "+recipe.FormatVariants(s.Variants), s.builderLine())

	for _, pkg := range slices.Sorted(slices.Values(s.Packages)) {
		lines = append(lines, "package "+pkg)
	}

	return sum(strings.Join(lines, "\n") + "\n")
}

// Identity returns the identity of the build a recipe's lock gives for a
// version, variant values and builder: what Spec.Identity is for any
// architecture's build of them. The release is the host builder's, and the
// container builder takes none. It reads nothing of the machine.
//
// A published release of a build is current when every manifest in it has
// the build.identity this returns for the recipe and lock on brrito's main,
// with the manifest's version and variants, and the builder and release the
// recipe is published with: those of the publishing policy, not the
// manifest's own, or a recipe that moves to another builder or release would
// keep its old releases. A release that is not current is built again as the
// next one. An error is a lock or recipe on main that has no such build, such
// as a version that left the lock or a release the host build no longer
// takes, and no release of it is current either.
func Identity(r *recipe.Recipe, version string, variants map[string]string, builder, release string) (string, error) {
	identities := make([]string, 0, len(publishedArchs))

	for _, arch := range publishedArchs {
		spec, err := Resolve(Request{Recipe: r, Version: version, Variants: variants, Arch: arch, Builder: builder, Release: release})
		if err != nil {
			return "", err
		}

		identities = append(identities, spec.Identity())
	}

	// The lock's checks hold a build to the same source names on every
	// architecture, and nothing else in a spec is of one. Should that
	// change, a published release would match the lock on one architecture
	// alone.
	if len(slices.Compact(identities)) != 1 {
		return "", errors.New("build of %s %s on builder %s has another identity on each architecture, which a published build cannot have", r.Name, version, builder)
	}

	return identities[0], nil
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
