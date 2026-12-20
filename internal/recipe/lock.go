package recipe

import (
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// LockSchemaVersion is the versions.lock format this brrito reads.
const LockSchemaVersion = 1

// The architectures brrito installs on, named as Go names them.
var architectures = []string{"amd64", "arm64"}

var (
	rxpSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// The store names a directory after the version, so a version is held to
	// what is safe in a path. The store has the same rule and refuses
	// anything else at install.
	rxpVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,63}$`)
	// A build's source is named in a directory of patches and in the
	// variable the script finds it by, BRRITO_SRC_<NAME>, so it is held to
	// what is safe in both, as a variant's name is.
	rxpSourceName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// Lock is a recipe's versions.lock: every version brrito can install and where
// each artifact comes from. Install reads it and never asks upstream what
// exists, which keeps an install reproducible and off rate-limited APIs.
type Lock struct {
	// Schema is the version of the lock format. A lock of a version this
	// brrito does not read is refused before any other key is read.
	Schema int `toml:"schema"`
	// Versions lists the newest first, and Newest takes the first that has a
	// build.
	Versions []LockVersion `toml:"version"`

	// Origin says where the lock came from. It is LockEmbedded for the lock
	// in the recipe's directory, and empty for the lock with no versions a
	// recipe of a package gets.
	Origin string `toml:"-"`
}

// LockVersion is one version of the app, with what each kind of source
// installs it from.
type LockVersion struct {
	// Version is the app's version as upstream names it, such as 4.0.14.
	// The store names a directory after it.
	Version string `toml:"version"`
	// Prebuilt holds one artifact per architecture and set of variant
	// values. A version may lack some: upstream does not build every
	// variant of every version.
	Prebuilt []Artifact `toml:"prebuilt"`
	// Images holds one image per set of variant values, for the
	// architectures it is built for. A version may have a download and no
	// image, or an image and no download.
	Images []LockImage `toml:"image"`
	// Builds holds the sources of one build per set of variant values. A
	// build is of every architecture, and a source that differs by
	// architecture names its own.
	Builds []LockBuild `toml:"build"`
}

// LockBuild is what one build compiles: its sources, each pinned by its
// hash.
type LockBuild struct {
	// Variants holds a value for every variant the recipe declares, and is
	// empty for a recipe without any.
	Variants map[string]string `toml:"variants"`
	// Sources are the downloads the build starts from, in the order the
	// build gets them.
	Sources []BuildSource `toml:"source"`
}

// BuildSource is one download a build starts from: a tarball it unpacks and
// compiles, or a Python wheel it installs.
type BuildSource struct {
	// Name is how the script finds the source, as BRRITO_SRC_<NAME>, and
	// the directory the recipe's patches of it are in.
	Name string `toml:"name"`
	// URL is a .tar.gz, .tar.xz, .tar.bz2 or .whl over https. A git
	// checkout is not taken: a tag can move, and a file's sha256 cannot.
	URL string `toml:"url"`
	// SHA256 is the hash of the download, in lowercase hex.
	SHA256 string `toml:"sha256"`
	// Builder limits the source to one builder, such as a library that the
	// container builder compiles and the host builder takes from apt. Empty
	// is every builder.
	Builder string `toml:"builder"`
	// Arch limits the source to one architecture, for a download that holds
	// compiled code, such as a wheel with a C extension. A build then lists
	// the name once for each architecture. Empty is every architecture.
	Arch string `toml:"arch"`
}

// Compression returns how the source's tarball is compressed, gz, xz or
// bz2, from the suffix of the URL's path, which validation held to one of
// them. A query or a fragment is not the path.
func (s BuildSource) Compression() string {
	u, err := url.Parse(s.URL)
	if err != nil {
		return ""
	}

	for _, suffix := range sourceSuffixes {
		if strings.HasSuffix(u.Path, suffix) {
			return strings.TrimPrefix(path.Ext(suffix), ".")
		}
	}

	return ""
}

// File returns the name a source that is no tarball is kept under: the
// name of a wheel, which says what Python and what machine it is for, and
// which pip reads. It is empty for a tarball.
func (s BuildSource) File() string {
	u, err := url.Parse(s.URL)
	if err != nil || !strings.HasSuffix(u.Path, wheelSuffix) {
		return ""
	}

	return path.Base(u.Path)
}

// For reports whether a builder compiles the source.
func (s BuildSource) For(builder string) bool {
	return s.Builder == "" || s.Builder == builder
}

// ForArch reports whether a build for an architecture takes the source.
func (s BuildSource) ForArch(arch string) bool {
	return s.Arch == "" || s.Arch == arch
}

// SourcesFor returns the sources a builder compiles, in the lock's order,
// with those of every architecture.
func (b LockBuild) SourcesFor(builder string) []BuildSource {
	return slices.DeleteFunc(slices.Clone(b.Sources), func(s BuildSource) bool { return !s.For(builder) })
}

// SourcesOf returns the sources one build takes: those of its builder and
// its architecture, in the lock's order. A name is in it once.
func (b LockBuild) SourcesOf(builder, arch string) []BuildSource {
	return slices.DeleteFunc(b.SourcesFor(builder), func(s BuildSource) bool { return !s.ForArch(arch) })
}

// Artifact is one download, pinned by its hash.
type Artifact struct {
	// Arch is the architecture the download is for, as Go names it.
	Arch string `toml:"arch"`
	// Variants holds a value for every variant the recipe declares, and is
	// empty for a recipe without any.
	Variants map[string]string `toml:"variants"`
	// URL is where the download is, over https.
	URL string `toml:"url"`
	// SHA256 is the hash of the download, in lowercase hex.
	SHA256 string `toml:"sha256"`
	// Extra holds one download for each extra the recipe's prebuilt source
	// names, for the same architecture, which the app runs with.
	Extra []ArtifactExtra `toml:"extra"`
}

// ArtifactExtra is one extra download of an artifact, pinned by its hash.
type ArtifactExtra struct {
	// Name is the extra of the recipe's prebuilt source it is.
	Name string `toml:"name"`
	// URL is where the download is, over https.
	URL string `toml:"url"`
	// SHA256 is the hash of the download, in lowercase hex.
	SHA256 string `toml:"sha256"`
}

// FindExtra returns the artifact's extra of a name.
func (a Artifact) FindExtra(name string) (ArtifactExtra, bool) {
	for _, extra := range a.Extra {
		if extra.Name == name {
			return extra, true
		}
	}

	return ArtifactExtra{}, false
}

// LockImage is one image, pinned by its digest.
type LockImage struct {
	// Arch lists the architectures the image is built for.
	Arch []string `toml:"arch"`
	// Variants holds a value for every variant the recipe declares, and is
	// empty for a recipe without any.
	Variants map[string]string `toml:"variants"`
	// Image is the reference with its tag, such as
	// ghcr.io/autobrr/autobrr:v1.92.0. The tag is for people to read.
	Image string `toml:"image"`
	// Digest names the content, as sha256 and 64 hex characters. It is the
	// digest of the index when the image has one, from which the container
	// runtime picks the machine's platform. An install goes by it alone and
	// asks no registry what the tag points at.
	Digest string `toml:"digest"`
}

// Pinned returns the image as a container runtime pulls it: the reference
// with its tag, then the digest.
func (i LockImage) Pinned() string {
	return i.Image + "@" + i.Digest
}

// Find returns the entry for an exact version.
func (l *Lock) Find(version string) (LockVersion, bool) {
	for _, v := range l.Versions {
		if v.Version == version {
			return v, true
		}
	}

	return LockVersion{}, false
}

// Newest returns the newest version that has a build of a kind of source
// for arch and the variant values.
func (l *Lock) Newest(kind, arch string, variants map[string]string) (LockVersion, bool) {
	for _, v := range l.Versions {
		if v.Has(kind, arch, variants) {
			return v, true
		}
	}

	return LockVersion{}, false
}

// Latest is the constraint every version is within.
const Latest = "latest"

// rxpLine is a constraint that names a line of versions, such as 5 or 5.1.
var rxpLine = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// Within reports whether a version is within a constraint: an exact version,
// a line such as 5.1, which holds 5.1.0 and 5.1.2 and not 5.10.0, or latest,
// which holds every version. An empty constraint is latest.
//
// A constraint that is a version the lock lists is that version alone. So
// 5.3.1 never takes in a 5.3.1.1 that comes later.
func (l *Lock) Within(constraint, version string) bool {
	switch {
	case constraint == "" || constraint == Latest || constraint == version:
		return true
	case !rxpLine.MatchString(constraint):
		return false
	}

	if _, listed := l.Find(constraint); listed {
		return false
	}

	return strings.HasPrefix(version, constraint+".")
}

// NewestWithin returns the newest version within a constraint that has a
// build of a kind of source for arch and the variant values.
func (l *Lock) NewestWithin(constraint, kind, arch string, variants map[string]string) (LockVersion, bool) {
	for _, v := range l.Versions {
		if l.Within(constraint, v.Version) && v.Has(kind, arch, variants) {
			return v, true
		}
	}

	return LockVersion{}, false
}

// Lists reports whether the lock lists a version within a constraint,
// whatever it is built for.
func (l *Lock) Lists(constraint string) bool {
	return slices.ContainsFunc(l.Versions, func(v LockVersion) bool {
		return l.Within(constraint, v.Version)
	})
}

// Newer reports whether version a is newer than version b. It goes by the
// numbers a version starts with, so 5.1.0-rc1 is newer than 5.0.3, listed or
// not. Two versions that start with the same numbers, or with none, go by
// the lock, which lists the newest first. One of those that the lock does
// not list is not known to be newer or older.
func (l *Lock) Newer(a, b string) bool {
	if a == b {
		return false
	}

	left, right := leadingNumbers(a), leadingNumbers(b)

	if order := slices.Compare(left, right); left != nil && right != nil && order != 0 {
		return order > 0
	}

	at := func(version string) int {
		return slices.IndexFunc(l.Versions, func(v LockVersion) bool { return v.Version == version })
	}

	first, second := at(a), at(b)

	return first >= 0 && second >= 0 && first < second
}

// leadingNumbers returns the numbers a version starts with: 5.0.3 for
// 5.0.3-rc1 and for v5.0.3, and none for a version such as nightly.
func leadingNumbers(version string) []uint64 {
	version = strings.TrimPrefix(version, "v")

	end := strings.IndexFunc(version, func(r rune) bool { return r != '.' && (r < '0' || r > '9') })
	if end < 0 {
		end = len(version)
	}

	numbers, ok := versionNumbers(strings.TrimRight(version[:end], "."))
	if !ok {
		return nil
	}

	return numbers
}

// Has reports whether the version has a build of a kind of source for arch
// and the variant values: a download for prebuilt, an image for image, and
// sources to compile for build, which are the same on every architecture.
func (v LockVersion) Has(kind, arch string, variants map[string]string) bool {
	switch kind {
	case SourceBuild:
		_, ok := v.Build(variants)

		return ok && slices.Contains(architectures, arch)
	case SourcePrebuilt:
		_, ok := v.Artifact(arch, variants)

		return ok
	case SourceImage:
		_, ok := v.Image(arch, variants)

		return ok
	default:
		return false
	}
}

// Artifact returns the version's artifact for arch and the variant values.
func (v LockVersion) Artifact(arch string, variants map[string]string) (Artifact, bool) {
	for _, a := range v.Prebuilt {
		if a.Arch == arch && maps.Equal(a.Variants, variants) {
			return a, true
		}
	}

	return Artifact{}, false
}

// Image returns the version's image for arch and the variant values.
func (v LockVersion) Image(arch string, variants map[string]string) (LockImage, bool) {
	for _, i := range v.Images {
		if slices.Contains(i.Arch, arch) && maps.Equal(i.Variants, variants) {
			return i, true
		}
	}

	return LockImage{}, false
}

// Build returns the version's build for the variant values.
func (v LockVersion) Build(variants map[string]string) (LockBuild, bool) {
	for _, b := range v.Builds {
		if maps.Equal(b.Variants, variants) {
			return b, true
		}
	}

	return LockBuild{}, false
}

func (l *Lock) validate(r *Recipe) error {
	if len(l.Versions) == 0 {
		return errors.New("no versions")
	}

	seen := make(map[string]struct{}, len(l.Versions))

	for _, v := range l.Versions {
		if v.Version == "" {
			return errors.New("a version has no version number")
		}

		if !rxpVersion.MatchString(v.Version) {
			return errors.New("invalid version '%s': must be letters, digits and any of . _ + ~ -", v.Version)
		}

		if v.Version == Latest {
			return errors.New("invalid version '%s': the word stands for the newest version", v.Version)
		}

		if _, ok := seen[v.Version]; ok {
			return errors.New("version %s is listed twice", v.Version)
		}

		seen[v.Version] = struct{}{}

		if err := v.validateKinds(r); err != nil {
			return err
		}

		if err := v.validateArtifacts(r); err != nil {
			return errors.Wrap(err, "version %s", v.Version)
		}

		if err := v.validateImages(r); err != nil {
			return errors.Wrap(err, "version %s", v.Version)
		}

		if err := v.validateBuilds(r); err != nil {
			return errors.Wrap(err, "version %s", v.Version)
		}
	}

	if err := l.validateDefault(r); err != nil {
		return err
	}

	if err := l.validatePatchSources(r); err != nil {
		return err
	}

	return l.validateOrder()
}

// validateDefault holds the lock to one version at least of the kind an
// install takes when the user names none. Without one, the recipe would
// parse and no plain install of it could work.
func (l *Lock) validateDefault(r *Recipe) error {
	switch r.Source.Default {
	case SourcePrebuilt:
		if !slices.ContainsFunc(l.Versions, func(v LockVersion) bool { return len(v.Prebuilt) > 0 }) {
			return errors.New("no version has a prebuilt artifact, and %s is the recipe's default source", SourcePrebuilt)
		}
	case SourceImage:
		if !slices.ContainsFunc(l.Versions, func(v LockVersion) bool { return len(v.Images) > 0 }) {
			return errors.New("no version has an image, and %s is the recipe's default source", SourceImage)
		}
	case SourceBuild:
		if !slices.ContainsFunc(l.Versions, func(v LockVersion) bool { return len(v.Builds) > 0 }) {
			return errors.New("no version has a build, and %s is the recipe's default source", SourceBuild)
		}
	}

	return nil
}

// validateKinds holds a version to the kinds of source its recipe declares:
// it has an artifact of one of them at least, and none of another. An
// artifact of a kind the recipe does not declare would never be installed.
func (v LockVersion) validateKinds(r *Recipe) error {
	if r.Source.Prebuilt == nil && len(v.Prebuilt) > 0 {
		return errors.New("version %s has a prebuilt artifact, and the recipe declares no [source.prebuilt]", v.Version)
	}

	if r.Source.Image == nil && len(v.Images) > 0 {
		return errors.New("version %s has an image, and the recipe declares no [source.image]", v.Version)
	}

	if r.Source.Build == nil && len(v.Builds) > 0 {
		return errors.New("version %s has a build, and the recipe declares no [source.build]", v.Version)
	}

	if len(v.Prebuilt) > 0 || len(v.Images) > 0 || len(v.Builds) > 0 {
		return nil
	}

	// What the version lacks, of the kinds the recipe declares.
	var lacks []string

	if r.Source.Prebuilt != nil {
		lacks = append(lacks, "no prebuilt artifact")
	}

	if r.Source.Image != nil {
		lacks = append(lacks, "no image")
	}

	if r.Source.Build != nil {
		lacks = append(lacks, "no build")
	}

	last := len(lacks) - 1
	if last == 0 {
		return errors.New("version %s has %s", v.Version, lacks[0])
	}

	return errors.New("version %s has %s and %s", v.Version, strings.Join(lacks[:last], ", "), lacks[last])
}

// validateBuilds checks the builds of a version, and that it has one at most
// for each set of variant values.
func (v LockVersion) validateBuilds(r *Recipe) error {
	seen := make(map[string]struct{}, len(v.Builds))

	for _, b := range v.Builds {
		label := strings.TrimSpace("build " + FormatVariants(b.Variants))

		if err := b.validate(r); err != nil {
			return errors.Wrap(err, "%s", label)
		}

		// The engine takes the first match, as it does of the downloads.
		if _, ok := seen[label]; ok {
			return errors.New("the %s is listed twice", label)
		}

		seen[label] = struct{}{}
	}

	return nil
}

func (b LockBuild) validate(r *Recipe) error {
	if err := validateVariants(b.Variants, r.Variants); err != nil {
		return err
	}

	if len(b.Sources) == 0 {
		return errors.New("lists no source")
	}

	// validateKinds refused a build of a recipe that declares none.
	listed := r.Source.Build.Builders

	for n, s := range b.Sources {
		if err := s.validate(listed); err != nil {
			return err
		}

		// The script finds a source by its name alone, so a build takes
		// one of a name: the one for every architecture, or the one for
		// its own.
		if slices.ContainsFunc(b.Sources[:n], func(other BuildSource) bool {
			return other.Name == s.Name && (other.Arch == s.Arch || other.Arch == "" || s.Arch == "")
		}) {
			return errors.New("lists source %s twice", s.Name)
		}
	}

	if err := b.validateArchs(listed); err != nil {
		return err
	}

	for _, builder := range listed {
		if len(b.SourcesFor(builder)) == 0 {
			return errors.New("has no source the %s builder compiles", builder)
		}
	}

	return nil
}

// validateArchs holds a build to every source on both architectures. A
// source for one architecture alone would leave the build of the other
// without it, and the script would find that out. A builder that takes the
// source takes it on every architecture.
func (b LockBuild) validateArchs(builders []string) error {
	for _, s := range b.Sources {
		for _, builder := range builders {
			if !s.For(builder) {
				continue
			}

			for _, arch := range architectures {
				if len(sourcesNamed(b.SourcesOf(builder, arch), s.Name)) == 0 {
					return errors.New("lists source %s for %s and not for %s on the %s builder", s.Name, s.Arch, arch, builder)
				}
			}
		}
	}

	return nil
}

func (s BuildSource) validate(builders []string) error {
	if !rxpSourceName.MatchString(s.Name) {
		return errors.New("source name '%s' must be a lowercase letter, then lowercase letters, digits and underscores, at most 32 characters", s.Name)
	}

	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("source %s url '%s' is not an https url", s.Name, s.URL)
	}

	// The error leaves the URL out, since what it holds is a secret.
	if u.User != nil {
		return errors.New("source %s url must not hold a user or a password", s.Name)
	}

	// The build unpacks a source by its suffix, and takes nothing that is
	// not a tarball or a wheel: a git checkout of a tag can change under
	// the same name.
	switch file := s.File(); {
	case file != "":
		// A wheel keeps its name, which becomes a file in the build's tree
		// and an argument of pip.
		if !rxpWheelName.MatchString(file) {
			return errors.New("source %s url '%s' names a wheel with more than letters, digits and . _ - in its name", s.Name, s.URL)
		}
	case !slices.ContainsFunc(sourceSuffixes, func(suffix string) bool { return strings.HasSuffix(u.Path, suffix) }):
		return errors.New("source %s url '%s' is not a %s or %s", s.Name, s.URL, strings.Join(sourceSuffixes, ", "), wheelSuffix)
	}

	if !rxpSHA256.MatchString(s.SHA256) {
		return errors.New("source %s sha256 must be 64 lowercase hex characters", s.Name)
	}

	if s.Builder != "" && !slices.Contains(builders, s.Builder) {
		return errors.New("source %s builder '%s' is not one source.build lists: %s", s.Name, s.Builder, strings.Join(builders, ", "))
	}

	if s.Arch != "" && !slices.Contains(architectures, s.Arch) {
		return errors.New("source %s has unknown architecture '%s': must be %s", s.Name, s.Arch, strings.Join(architectures, " or "))
	}

	return nil
}

func sourcesNamed(sources []BuildSource, name string) []BuildSource {
	return slices.DeleteFunc(slices.Clone(sources), func(s BuildSource) bool { return s.Name != name })
}

// sourceSuffixes are the tarballs a build's source can be.
var sourceSuffixes = []string{".tar.gz", ".tar.xz", ".tar.bz2"}

// wheelSuffix is the one source that is no tarball: a Python wheel, which
// the build hands to pip as the file it is.
const wheelSuffix = ".whl"

// rxpWheelName holds a wheel's name to what no shell and no option parser
// reads as anything else.
var rxpWheelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.whl$`)

// validatePatchSources holds every patch of the recipe's to a source that a
// build in the lock has. A patch of a source no build has would never apply.
func (l *Lock) validatePatchSources(r *Recipe) error {
	if r.Source.Build == nil {
		return nil
	}

	for _, patch := range r.Source.Build.Patches {
		// validateBuildPatches refused a path that names no source.
		source, _ := PatchSource(patch)

		has := slices.ContainsFunc(l.Versions, func(v LockVersion) bool {
			return slices.ContainsFunc(v.Builds, func(b LockBuild) bool {
				return slices.ContainsFunc(b.Sources, func(s BuildSource) bool { return s.Name == source })
			})
		})
		if !has {
			return errors.New("source.build patch %s is for source %s, which no build in the lock has", patch, source)
		}

		// A wheel stays the one file it is, with nothing to patch.
		whole := slices.ContainsFunc(l.Versions, func(v LockVersion) bool {
			return slices.ContainsFunc(v.Builds, func(b LockBuild) bool {
				return slices.ContainsFunc(b.Sources, func(s BuildSource) bool { return s.Name == source && s.File() != "" })
			})
		})
		if whole {
			return errors.New("source.build patch %s is for source %s, which is a file a build takes as it is and brrito does not unpack", patch, source)
		}
	}

	return nil
}

// validateImages checks the images of a version, and that it has one at
// most for each architecture and set of variant values.
func (v LockVersion) validateImages(r *Recipe) error {
	seen := make(map[string]struct{}, len(v.Images))

	for _, i := range v.Images {
		if err := i.validate(r, v.Version); err != nil {
			return err
		}

		// The engine takes the first match, as it does of the downloads.
		for _, arch := range i.Arch {
			label := strings.TrimSpace(arch + " " + FormatVariants(i.Variants))
			if _, ok := seen[label]; ok {
				return errors.New("the %s image is listed twice", label)
			}

			seen[label] = struct{}{}
		}
	}

	return nil
}

func (v LockVersion) validateArtifacts(r *Recipe) error {
	seen := make(map[string]struct{}, len(v.Prebuilt))

	for _, a := range v.Prebuilt {
		if err := a.validate(r); err != nil {
			return err
		}

		// The engine takes the first match, so a second one would never be
		// installed and is most likely a variant value copied wrong.
		label := a.label()
		if _, ok := seen[label]; ok {
			return errors.New("the %s artifact is listed twice", label)
		}

		seen[label] = struct{}{}
	}

	return nil
}

// validateOrder holds the lock to newest first, which Newest relies on. It
// compares the versions that are numbers and dots, such as 1.92.0, and lets
// every other one pass: there is no one rule for how those sort.
func (l *Lock) validateOrder() error {
	var (
		newer        string
		newerNumbers []uint64
	)

	for _, v := range l.Versions {
		numbers, ok := versionNumbers(v.Version)
		if !ok {
			continue
		}

		if newerNumbers != nil && slices.Compare(numbers, newerNumbers) > 0 {
			return errors.New("version %s is listed below %s: the newest version goes first", v.Version, newer)
		}

		newer, newerNumbers = v.Version, numbers
	}

	return nil
}

// versionNumbers returns a version such as 1.92.0 as its numbers, and false
// for one that is more than numbers and dots.
func versionNumbers(version string) ([]uint64, bool) {
	var numbers []uint64

	for field := range strings.SplitSeq(version, ".") {
		number, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return nil, false
		}

		numbers = append(numbers, number)
	}

	return numbers, true
}

func (a Artifact) validate(r *Recipe) error {
	if !slices.Contains(architectures, a.Arch) {
		return errors.New("unknown architecture '%s': must be amd64 or arm64", a.Arch)
	}

	label := a.label()

	if err := validateVariants(a.Variants, r.Variants); err != nil {
		return errors.Wrap(err, "%s artifact", label)
	}

	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("%s url '%s' is not an https url", label, a.URL)
	}

	// The error leaves the URL out, since what it holds is a secret.
	if u.User != nil {
		return errors.New("%s url must not hold a user or a password", label)
	}

	if strings.Trim(u.Path, "/") == "" {
		return errors.New("%s url '%s' names no file", label, a.URL)
	}

	// The store takes the format from the recipe and not from the URL. A
	// recipe that left the format out for a bare binary would fail at
	// install, so the lock is held to the suffix the format has.
	if r.Source.Prebuilt != nil {
		switch format := r.Source.Prebuilt.Format; {
		case format == FormatTarGz && !isTarGz(u.Path):
			return errors.New("%s url '%s' is not a .tar.gz or .tgz: set format = \"binary\" in source.prebuilt for a download that is the program itself", label, a.URL)
		case format == FormatTarXz && !strings.HasSuffix(u.Path, ".tar.xz"):
			return errors.New("%s url '%s' is not a .tar.xz, which source.prebuilt format says", label, a.URL)
		}
	}

	if !rxpSHA256.MatchString(a.SHA256) {
		return errors.New("%s sha256 must be 64 lowercase hex characters", label)
	}

	return a.validateExtras(r, label)
}

// validateExtras holds the artifact to one download of each extra the
// recipe names, and none it does not: the engine installs the artifact with
// all of them, and a service that names one would start without it.
func (a Artifact) validateExtras(r *Recipe, label string) error {
	names := r.Source.ExtraNames()

	for n, extra := range a.Extra {
		if !slices.Contains(names, extra.Name) {
			return errors.New("%s artifact has extra '%s', which source.prebuilt does not name", label, extra.Name)
		}

		if slices.ContainsFunc(a.Extra[:n], func(other ArtifactExtra) bool { return other.Name == extra.Name }) {
			return errors.New("%s artifact lists extra %s twice", label, extra.Name)
		}

		if err := extra.validate(r.Source.Prebuilt.Extra[extra.Name].Format); err != nil {
			return errors.Wrap(err, "%s artifact", label)
		}
	}

	for _, name := range names {
		if _, ok := a.FindExtra(name); !ok {
			return errors.New("%s artifact has no extra %s, which source.prebuilt names", label, name)
		}
	}

	return nil
}

func (e ArtifactExtra) validate(format string) error {
	u, err := url.Parse(e.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("extra %s url '%s' is not an https url", e.Name, e.URL)
	}

	// The error leaves the URL out, since what it holds is a secret.
	if u.User != nil {
		return errors.New("extra %s url must not hold a user or a password", e.Name)
	}

	switch {
	case format == FormatTarGz && !isTarGz(u.Path):
		return errors.New("extra %s url '%s' is not a .tar.gz or .tgz, which its format says", e.Name, e.URL)
	case format == FormatTarXz && !strings.HasSuffix(u.Path, ".tar.xz"):
		return errors.New("extra %s url '%s' is not a .tar.xz, which its format says", e.Name, e.URL)
	}

	if !rxpSHA256.MatchString(e.SHA256) {
		return errors.New("extra %s sha256 must be 64 lowercase hex characters", e.Name)
	}

	return nil
}

// validateVariants holds the variant values of an artifact or an image to
// one listed value for each variant the recipe declares. The engine looks
// either up by all of them, so one that names fewer or more would never be
// found.
func validateVariants(have map[string]string, variants map[string]Variant) error {
	for _, name := range slices.Sorted(maps.Keys(have)) {
		variant, ok := variants[name]
		if !ok {
			return errors.New("names variant '%s', which the recipe does not declare", name)
		}

		if value := have[name]; !slices.Contains(variant.Values, value) {
			return errors.New("has %s '%s', which is not one of the variant's values: %s", name, value, strings.Join(variant.Values, ", "))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(variants)) {
		if _, ok := have[name]; !ok {
			return errors.New("has no value for variant '%s'", name)
		}
	}

	return nil
}

var (
	// A tag as the OCI distribution spec has it.
	rxpImageTag = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	rxpDigest   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func (i LockImage) validate(r *Recipe, version string) error {
	if len(i.Arch) == 0 {
		return errors.New("image '%s' lists no architecture: must be amd64, arm64 or both", i.Image)
	}

	for n, arch := range i.Arch {
		if !slices.Contains(architectures, arch) {
			return errors.New("image '%s' has unknown architecture '%s': must be amd64 or arm64", i.Image, arch)
		}

		if slices.Contains(i.Arch[:n], arch) {
			return errors.New("image '%s' lists architecture %s twice", i.Image, arch)
		}
	}

	label := strings.TrimSpace(strings.Join(i.Arch, ",") + " " + FormatVariants(i.Variants))

	if err := validateVariants(i.Variants, r.Variants); err != nil {
		return errors.Wrap(err, "%s image", label)
	}

	// validateKinds refused an image of a recipe that declares none.
	repository := r.Source.Image.Image

	// The last colon parts the tag from the repository, whose registry may
	// name a port.
	name, tag, tagged := strings.CutLast(i.Image, ":")
	if !tagged || name != repository || !rxpImageTag.MatchString(tag) {
		return errors.New("%s image '%s' must be %s and a tag, such as %s:1.0.0, with no digest", label, i.Image, repository, repository)
	}

	// Podman goes by the digest and never looks at the tag, so a tag copied
	// from another version would pass every install and name the wrong one
	// to whoever reads the plan.
	if !strings.Contains(tag, version) {
		return errors.New("%s image '%s' has a tag that does not name the version", label, i.Image)
	}

	if !rxpDigest.MatchString(i.Digest) {
		return errors.New("%s image digest must be sha256: and 64 lowercase hex characters", label)
	}

	return nil
}

func isTarGz(urlPath string) bool {
	return strings.HasSuffix(urlPath, ".tar.gz") || strings.HasSuffix(urlPath, ".tgz")
}

// label names the artifact in an error, such as "amd64" or
// "amd64 libtorrent=2.1".
func (a Artifact) label() string {
	return strings.TrimSpace(a.Arch + " " + FormatVariants(a.Variants))
}

// FormatVariants writes variant values as name=value pairs in name order,
// such as "libtorrent=2.1", and as nothing when there are none.
func FormatVariants(variants map[string]string) string {
	pairs := make([]string, 0, len(variants))
	for _, name := range slices.Sorted(maps.Keys(variants)) {
		pairs = append(pairs, name+"="+variants[name])
	}

	return strings.Join(pairs, " ")
}
