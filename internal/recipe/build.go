package recipe

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// Builders brrito can compile an app with.
const (
	// BuilderContainer compiles in a container of the image the recipe pins,
	// with every library the app links compiled in, so its program runs on
	// every release.
	BuilderContainer = "container"
	// BuilderHost compiles on the machine against the release's own
	// libraries, which the instance then needs to run.
	BuilderHost = "host"
)

// builders are the builders brrito knows, in the order a message names them.
var builders = []string{BuilderContainer, BuilderHost}

const (
	// buildDir holds the build's script and its patches.
	buildDir = "build"
	// buildPatchDir holds one directory per source, named as the lock names
	// the source, with the patches of that source in it.
	buildPatchDir = buildDir + "/patches"
	// buildShebang starts the build's script. The container builder's image
	// may have no bash, as Alpine has none, so the script is POSIX sh, and
	// shellcheck reads the line to lint it as such.
	buildShebang = "#!/bin/sh\n"
	// buildScriptSuffix is what CI's shellcheck looks for in buildDir.
	buildScriptSuffix = ".sh"
	// buildPatchMax is how many characters a patch's name has at most.
	buildPatchMax = 128
	// buildPatchSuffix marks a patch in buildPatchDir.
	buildPatchSuffix = ".patch"
)

var (
	// The name of a package in a builder image, for whatever package manager
	// the image has. It goes onto a command line, so it never starts with a
	// dash and has no space.
	rxpImagePackage = regexp.MustCompile(`^[a-z0-9][a-z0-9+._-]{0,127}$`)
	// A unified diff has a file's two names and then a hunk. patch takes
	// other kinds too, which brrito does not apply.
	rxpUnifiedDiff = regexp.MustCompile(`(?m)^--- [^\n]*\n\+\+\+ [^\n]*\n@@ -`)
	// The file name of the build's script or of a patch. It goes into
	// commands and messages, so it never starts with a dash or a dot and has
	// no space. git format-patch names a patch with capitals.
	rxpBuildFile = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
)

// Build is the app compiled from source on the machine, from sources each
// version pins in the lock. It runs natively, as a download does, and the
// recipe's service, apt packages, files and health are the same for both.
type Build struct {
	// Script is the path of the build's script in the recipe, in build/. It
	// runs once per build, in the builder, with the sources unpacked and
	// patched, and installs into a directory brrito gives it.
	Script string `toml:"script"`
	// Patches are the recipe's own patches, which apply before the user's.
	// Each is in build/patches/<source>/, where <source> is the name the
	// lock gives the source it applies to. They are listed in the order
	// they apply, which is the order of their paths.
	Patches []string `toml:"patches"`
	// Bins are the executables the script installs, as paths relative to
	// the directory it installs into. They are what {{bin}} holds.
	Bins []string `toml:"bins"`
	// Builders lists the builders the definition supports, in the order an
	// install picks the first that the machine can run.
	Builders []string `toml:"builders"`
	// Container is how the container builder compiles. The recipe has it
	// when Builders names the container builder, and only then.
	Container *BuildContainer `toml:"container"`
	// Host is how the host builder compiles. The recipe has it when Builders
	// names the host builder, and only then.
	Host *BuildHost `toml:"host"`
}

// BuildContainer is the image a container build runs in, and what it adds to
// the image. The image belongs to the definition, and every version builds
// in it, so it is the recipe's and not the lock's.
type BuildContainer struct {
	// Image is the repository, a tag and the digest, such as
	// docker.io/library/alpine:3.23@sha256:<digest>. The digest is what is
	// pulled, and the tag is for people to read.
	Image string `toml:"image"`
	// Packages are what the script needs from the image's package manager.
	Packages []string `toml:"packages"`
}

// BuildHost is what a build on the machine needs from apt.
type BuildHost struct {
	// Packages are what the build needs, such as a compiler and the headers
	// of the libraries the app links. They go when the build ends, unless
	// they were there before it.
	Packages []string `toml:"packages"`
	// Runtime are what the program needs to run, such as the libraries it
	// links. They stay while the instance does.
	Runtime []string `toml:"runtime"`
	// Release holds the names that differ from one release to the next. A
	// recipe that has it names every release the host build runs on, and
	// none it does not.
	Release map[string]BuildHostRelease `toml:"release"`
	// Unsupported names where the host build does not run, each with the
	// reason, as the recipe's own unsupported does. A key is a release, or
	// a release and variant values, such as "ubuntu-26.04 libtorrent=1.2",
	// written as FormatVariants writes them. Such a key leaves the host
	// build out for those values alone.
	Unsupported map[string]string `toml:"unsupported"`
}

// BuildHostRelease holds the packages of one release on top of the ones
// every release has.
type BuildHostRelease struct {
	// Packages are what the build needs on the release.
	Packages []string `toml:"packages"`
	// Runtime are what the program needs to run on the release.
	Runtime []string `toml:"runtime"`
}

// PackagesFor returns what the host build needs on a release, the ones every
// release has first. A recipe with packages per release that does not name
// the release has none to give, and the build would fail half way.
func (h *BuildHost) PackagesFor(release string) ([]string, error) {
	names, err := h.forRelease(release)
	if err != nil {
		return nil, err
	}

	return slices.Concat(h.Packages, names.Packages), nil
}

// RuntimeFor returns what the program of a host build needs to run on a
// release, the ones every release has first, and refuses a release as
// PackagesFor does.
func (h *BuildHost) RuntimeFor(release string) ([]string, error) {
	names, err := h.forRelease(release)
	if err != nil {
		return nil, err
	}

	return slices.Concat(h.Runtime, names.Runtime), nil
}

func (h *BuildHost) forRelease(release string) (BuildHostRelease, error) {
	if len(h.Release) == 0 {
		return BuildHostRelease{}, nil
	}

	names, ok := h.Release[release]
	if !ok {
		return BuildHostRelease{}, errors.New("the host build's packages are listed for %s, and not for this machine's release %s", strings.Join(slices.Sorted(maps.Keys(h.Release)), ", "), release)
	}

	return names, nil
}

// UnsupportedFor returns why the host build does not run on a release for
// the variant values, and false when it does. A key that names the release
// alone comes first, then the keys with variant values in key order.
func (h *BuildHost) UnsupportedFor(release string, variants map[string]string) (string, bool) {
	if reason, ok := h.Unsupported[release]; ok {
		return reason, true
	}

	for _, key := range slices.Sorted(maps.Keys(h.Unsupported)) {
		keyRelease, values, _ := parseUnsupportedKey(key)
		if keyRelease != release || len(values) == 0 {
			continue
		}

		if matchesVariants(values, variants) {
			return h.Unsupported[key], true
		}
	}

	return "", false
}

// matchesVariants reports whether every value of want is the one have has.
func matchesVariants(want, have map[string]string) bool {
	for name, value := range want {
		if got, ok := have[name]; !ok || got != value {
			return false
		}
	}

	return true
}

// parseUnsupportedKey splits a key of the host build's unsupported into its
// release and its variant values. It returns false for a pair that is not
// name=value.
func parseUnsupportedKey(key string) (string, map[string]string, bool) {
	release, rest, _ := strings.Cut(key, " ")
	if rest == "" {
		return release, nil, true
	}

	values := make(map[string]string)

	for pair := range strings.SplitSeq(rest, " ") {
		name, value, ok := strings.Cut(pair, "=")
		if !ok {
			return release, nil, false
		}

		values[name] = value
	}

	return release, values, true
}

// validateBuild checks the build definition and what it names in the recipe.
// What it names in the lock, the sources, is the lock's to check.
func (r *Recipe) validateBuild() error {
	build := r.Source.Build

	// The script runs as a user of the machine's own that brrito makes, or in
	// a container, and installs a program for an owner. An app with a user
	// of its own has no owner to build for.
	if r.User != nil {
		return errors.New("source.build does not go with user: an app with no owner is downloaded")
	}

	// Which builder compiles and where the user's patches are is set as an
	// input is, with names every instance from a build shares.
	for _, name := range []string{SetBuilder, SetPatches} {
		if _, ok := r.Inputs[name]; ok {
			return errors.New("input '%s' has the name of the setting every app from a build takes", name)
		}

		if _, ok := r.Variants[name]; ok {
			return errors.New("variant '%s' has the name of the setting every app from a build takes", name)
		}
	}

	if len(build.Bins) == 0 {
		return errors.New("source.build lists no bins")
	}

	if err := checkBins("source.build", "the directory the script installs into", build.Bins); err != nil {
		return err
	}

	if err := r.validateBuildScript(); err != nil {
		return err
	}

	if err := r.validateBuildPatches(); err != nil {
		return err
	}

	if err := build.validateBuilders(); err != nil {
		return err
	}

	if build.Container != nil {
		if err := build.Container.validate(); err != nil {
			return err
		}
	}

	if build.Host != nil {
		return r.validateBuildHost()
	}

	return nil
}

// checkScriptPath holds the build's script to build/<name>.sh.
func checkScriptPath(script string) error {
	name, ok := strings.CutPrefix(script, buildDir+"/")
	if !ok || !rxpBuildFile.MatchString(name) || len(name) > buildPatchMax || !strings.HasSuffix(name, buildScriptSuffix) || name == buildScriptSuffix {
		return errors.New("source.build script '%s' must be a .sh file in %s/, such as %s/build.sh: letters, digits and . _ + -, starting with a letter or digit", script, buildDir, buildDir)
	}

	return nil
}

func (r *Recipe) validateBuildScript() error {
	script := r.Source.Build.Script

	if err := checkScriptPath(script); err != nil {
		return err
	}

	if !strings.HasPrefix(r.Scripts[script], buildShebang) {
		return errors.New("source.build script %s must start with #!/bin/sh: it runs in the builder, which may have no bash", script)
	}

	return nil
}

// validateBuildPatches checks where the recipe's patches are and what they
// hold. That each one's source is in the lock is the lock's to check.
func (r *Recipe) validateBuildPatches() error {
	patches := r.Source.Build.Patches

	for n, patch := range patches {
		if err := checkPatchPath(patch); err != nil {
			return err
		}

		if slices.Contains(patches[:n], patch) {
			return errors.New("source.build lists patch '%s' twice", patch)
		}

		// Each source's patches apply in the order of their names, and the
		// list says so, so that what the recipe reads is what happens.
		if n > 0 && patch < patches[n-1] {
			return errors.New("source.build patch '%s' is listed after '%s': list the patches in the order of their paths, which is the order they apply in", patch, patches[n-1])
		}

		if !rxpUnifiedDiff.MatchString(r.Patches[patch]) {
			return errors.New("source.build patch %s holds no unified diff: make it with diff -u or git diff", patch)
		}
	}

	return nil
}

// checkPatchPath holds a patch of the recipe's to
// build/patches/<source>/<name>.patch.
func checkPatchPath(patch string) error {
	if _, ok := PatchSource(patch); !ok {
		return errors.New("source.build patch '%s' must be a .patch file in %s/<source>/, where <source> is a name the lock gives a source: letters, digits and . _ + -, starting with a letter or digit", patch, buildPatchDir)
	}

	return nil
}

// PatchSource returns the source a patch of the recipe applies to, which its
// directory names, and false for a path that is not
// build/patches/<source>/<name>.patch.
func PatchSource(patch string) (string, bool) {
	rest, ok := strings.CutPrefix(patch, buildPatchDir+"/")
	if !ok {
		return "", false
	}

	source, name, ok := strings.Cut(rest, "/")
	if !ok || !rxpSourceName.MatchString(source) || !validPatchName(name) {
		return "", false
	}

	return source, true
}

func validPatchName(name string) bool {
	return rxpBuildFile.MatchString(name) && len(name) <= buildPatchMax && strings.HasSuffix(name, buildPatchSuffix) && name != buildPatchSuffix
}

// CheckPatch holds a patch that is not the recipe's own, such as one a user
// wrote, to what the recipe's are held to: a source's name, a file name that
// reads as no option, and a unified diff.
func CheckPatch(source, name, content string) error {
	if !rxpSourceName.MatchString(source) {
		return errors.New("patch %s is for '%s', which is not the name of a source", name, source)
	}

	if !validPatchName(name) {
		return errors.New("patch '%s' of source %s must be a .patch file: letters, digits and . _ + -, starting with a letter or digit", name, source)
	}

	if !rxpUnifiedDiff.MatchString(content) {
		return errors.New("patch %s of source %s holds no unified diff: make it with diff -u or git diff", name, source)
	}

	return nil
}

// validateBuilders holds the builders to ones brrito knows, each listed once
// and with its table, and every table to a builder that is listed. A table
// of a builder not listed would never be used.
func (b *Build) validateBuilders() error {
	if len(b.Builders) == 0 {
		return errors.New("source.build lists no builders: must be %s", strings.Join(builders, ", "))
	}

	for n, builder := range b.Builders {
		if !slices.Contains(builders, builder) {
			return errors.New("source.build builder '%s' is not one brrito has: %s", builder, strings.Join(builders, ", "))
		}

		if slices.Contains(b.Builders[:n], builder) {
			return errors.New("source.build lists builder %s twice", builder)
		}
	}

	tables := []struct {
		builder string
		has     bool
	}{{BuilderContainer, b.Container != nil}, {BuilderHost, b.Host != nil}}

	for _, table := range tables {
		listed := slices.Contains(b.Builders, table.builder)

		switch {
		case listed && !table.has:
			return errors.New("source.build lists builder %s and has no [source.build.%s]", table.builder, table.builder)
		case !listed && table.has:
			return errors.New("source.build has [source.build.%s], and builders does not list %s", table.builder, table.builder)
		}
	}

	return nil
}

func (c *BuildContainer) validate() error {
	const form = "a registry's full name and a path in lower case, a tag and a sha256 digest, such as docker.io/library/alpine:3.23@sha256:<64 hex characters>"

	reference, digest, ok := strings.Cut(c.Image, "@")
	if !ok || !rxpDigest.MatchString(digest) {
		return errors.New("source.build.container image '%s' must be %s", c.Image, form)
	}

	// The last colon parts the tag from the repository, whose registry may
	// name a port.
	repository, tag, tagged := strings.CutLast(reference, ":")
	if !tagged || strings.Contains(tag, "/") || !rxpImageTag.MatchString(tag) {
		return errors.New("source.build.container image '%s' must be %s", c.Image, form)
	}

	if err := checkRepository("source.build.container image", repository, "docker.io/library/alpine"); err != nil {
		return err
	}

	for n, pkg := range c.Packages {
		if !rxpImagePackage.MatchString(pkg) {
			return errors.New("source.build.container package '%s' must be lowercase letters, digits and + . _ -, start with a letter or digit, and be at most 128 characters", pkg)
		}

		if slices.Contains(c.Packages[:n], pkg) {
			return errors.New("source.build.container lists package '%s' twice", pkg)
		}
	}

	return nil
}

// validateBuildHost checks what a build on the machine needs from apt and
// where it does not run.
func (r *Recipe) validateBuildHost() error {
	host := r.Source.Build.Host

	if err := r.validateBuildHostUnsupported(); err != nil {
		return err
	}

	// The releases the host build runs on for one set of variant values at
	// least. One left out for some values alone still needs its packages.
	runs := slices.DeleteFunc(slices.Clone(Releases), func(release string) bool {
		_, recipe := r.Unsupported[release]
		_, build := host.Unsupported[release]

		return recipe || build
	})

	if len(host.Release) > 0 {
		for _, release := range runs {
			if _, ok := host.Release[release]; !ok {
				return errors.New("source.build.host.release does not name %s, and has to name every release the host build runs on: %s", release, strings.Join(runs, ", "))
			}
		}

		for _, release := range slices.Sorted(maps.Keys(host.Release)) {
			if !slices.Contains(runs, release) {
				return errors.New("source.build.host.release names '%s', which is not a release the host build runs on: %s", release, strings.Join(runs, ", "))
			}
		}
	}

	for _, release := range runs {
		if err := r.checkBuildHostPackages(release); err != nil {
			if len(host.Release) == 0 {
				return err
			}

			return errors.Wrap(err, "source.build.host.release %s", release)
		}
	}

	return nil
}

// checkBuildHostPackages holds the host build's packages on a release it
// runs on to names apt takes, each in one place: a package the build needs
// is marked for autoremove when the build ends, so one the program or apt
// also needs would go from under it.
func (r *Recipe) checkBuildHostPackages(release string) error {
	host := r.Source.Build.Host

	// The release table names every release the build runs on, which the
	// caller checked.
	packages, _ := host.PackagesFor(release)
	runtime, _ := host.RuntimeFor(release)

	if err := checkPackages(packages); err != nil {
		return errors.Wrap(err, "source.build.host packages")
	}

	if err := checkPackages(runtime); err != nil {
		return errors.Wrap(err, "source.build.host runtime")
	}

	for _, name := range runtime {
		if slices.Contains(packages, name) {
			return errors.New("source.build.host lists '%s' in packages and in runtime: a package the program needs is a runtime package alone", name)
		}
	}

	if r.Apt == nil {
		return nil
	}

	// validateApt has held apt.release to every release.
	apt := slices.Concat(r.Apt.Packages, r.Apt.Release[release])

	for _, name := range slices.Concat(packages, runtime) {
		if slices.Contains(apt, name) {
			return errors.New("source.build.host lists '%s', which apt lists too: a package has one place in a recipe", name)
		}
	}

	return nil
}

// validateBuildHostUnsupported checks the keys and reasons of where the host
// build does not run.
func (r *Recipe) validateBuildHostUnsupported() error {
	host := r.Source.Build.Host

	for _, key := range slices.Sorted(maps.Keys(host.Unsupported)) {
		release, values, ok := parseUnsupportedKey(key)

		if !slices.Contains(Releases, release) {
			return errors.New("source.build.host.unsupported names '%s', which does not start with a release brrito supports: %s", key, strings.Join(Releases, ", "))
		}

		if !ok || (len(values) == 0 && key != release) {
			return errors.New("source.build.host.unsupported key '%s' must be a release, or a release and variant values such as \"%s libtorrent=1.2\"", key, release)
		}

		if err := checkReason(host.Unsupported[key]); err != nil {
			return errors.Wrap(err, "source.build.host.unsupported %s", key)
		}

		if _, ok := r.Unsupported[release]; ok {
			return errors.New("source.build.host.unsupported names '%s', and the recipe does not install on %s at all", key, release)
		}

		if len(values) == 0 {
			continue
		}

		if _, ok := host.Unsupported[release]; ok {
			return errors.New("source.build.host.unsupported names '%s', and the host build does not run on %s for any variant", key, release)
		}

		if err := r.checkUnsupportedValues(key, values); err != nil {
			return err
		}
	}

	runs := slices.ContainsFunc(Releases, func(release string) bool {
		if _, recipe := r.Unsupported[release]; recipe {
			return false
		}

		return slices.ContainsFunc(r.variantSets(), func(variants map[string]string) bool {
			_, unsupported := host.UnsupportedFor(release, variants)

			return !unsupported
		})
	})
	if !runs {
		return errors.New("source.build.host.unsupported and the recipe's unsupported leave out every release brrito supports for every variant value, which leaves the host build nowhere to run: drop host from builders")
	}

	return nil
}

// variantSets returns every set of variant values an instance of the recipe
// can have, which is one empty set for a recipe without variants.
func (r *Recipe) variantSets() []map[string]string {
	sets := []map[string]string{{}}

	for _, name := range slices.Sorted(maps.Keys(r.Variants)) {
		var next []map[string]string

		for _, set := range sets {
			for _, value := range r.Variants[name].Values {
				with := maps.Clone(set)
				with[name] = value
				next = append(next, with)
			}
		}

		sets = next
	}

	return sets
}

// checkUnsupportedValues holds the variant values of an unsupported key to
// the recipe's variants, and the key to the one way FormatVariants writes
// them, so that two spellings of the same values cannot both be there.
func (r *Recipe) checkUnsupportedValues(key string, values map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		variant, ok := r.Variants[name]
		if !ok {
			return errors.New("source.build.host.unsupported key '%s' names variant '%s', which the recipe does not declare", key, name)
		}

		if !slices.Contains(variant.Values, values[name]) {
			return errors.New("source.build.host.unsupported key '%s' has %s '%s', which is not one of the variant's values: %s", key, name, values[name], strings.Join(variant.Values, ", "))
		}
	}

	release, _, _ := strings.Cut(key, " ")
	if want := release + " " + FormatVariants(values); key != want {
		return errors.New("source.build.host.unsupported key '%s' must be written '%s': one space between parts, and the variants in name order", key, want)
	}

	return nil
}
