package recipe

import (
	"maps"
	"net/url"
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
)

// Lock is a recipe's versions.lock: every version brrito can install and where
// each artifact comes from. Install reads it and never asks upstream what
// exists, which keeps an install reproducible and off rate-limited APIs.
type Lock struct {
	Schema int `toml:"schema"`
	// Versions lists the newest first, and Newest takes the first that has a
	// build.
	Versions []LockVersion `toml:"version"`
}

type LockVersion struct {
	Version string `toml:"version"`
	// Prebuilt holds one artifact per architecture and set of variant
	// values. A version may lack some: upstream does not build every
	// variant of every version.
	Prebuilt []Artifact `toml:"prebuilt"`
}

// Artifact is one download, pinned by its hash.
type Artifact struct {
	Arch string `toml:"arch"`
	// Variants holds a value for every variant the recipe declares, and is
	// empty for a recipe without any.
	Variants map[string]string `toml:"variants"`
	URL      string            `toml:"url"`
	SHA256   string            `toml:"sha256"`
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

// Newest returns the newest version that has an artifact for arch and the
// variant values.
func (l *Lock) Newest(arch string, variants map[string]string) (LockVersion, bool) {
	for _, v := range l.Versions {
		if _, ok := v.Artifact(arch, variants); ok {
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

// NewestWithin returns the newest version within a constraint that has an
// artifact for arch and the variant values.
func (l *Lock) NewestWithin(constraint, arch string, variants map[string]string) (LockVersion, bool) {
	for _, v := range l.Versions {
		if !l.Within(constraint, v.Version) {
			continue
		}

		if _, ok := v.Artifact(arch, variants); ok {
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

// Artifact returns the version's artifact for arch and the variant values.
func (v LockVersion) Artifact(arch string, variants map[string]string) (Artifact, bool) {
	for _, a := range v.Prebuilt {
		if a.Arch == arch && maps.Equal(a.Variants, variants) {
			return a, true
		}
	}

	return Artifact{}, false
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

		if r.Source.Prebuilt != nil && len(v.Prebuilt) == 0 {
			return errors.New("version %s has no prebuilt artifact", v.Version)
		}

		if err := v.validateArtifacts(r); err != nil {
			return errors.Wrap(err, "version %s", v.Version)
		}
	}

	return l.validateOrder()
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

	if err := a.validateVariants(r.Variants); err != nil {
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
	if r.Source.Prebuilt != nil && r.Source.Prebuilt.Format == FormatTarGz && !isTarGz(u.Path) {
		return errors.New("%s url '%s' is not a .tar.gz or .tgz: set format = \"binary\" in source.prebuilt for a download that is the program itself", label, a.URL)
	}

	if !rxpSHA256.MatchString(a.SHA256) {
		return errors.New("%s sha256 must be 64 lowercase hex characters", label)
	}

	return nil
}

// validateVariants holds an artifact to one listed value for each variant
// the recipe declares. The engine looks an artifact up by all of them, so one
// that names fewer or more would never be found.
func (a Artifact) validateVariants(variants map[string]Variant) error {
	for _, name := range slices.Sorted(maps.Keys(a.Variants)) {
		variant, ok := variants[name]
		if !ok {
			return errors.New("names variant '%s', which the recipe does not declare", name)
		}

		if value := a.Variants[name]; !slices.Contains(variant.Values, value) {
			return errors.New("has %s '%s', which is not one of the variant's values: %s", name, value, strings.Join(variant.Values, ", "))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(variants)) {
		if _, ok := a.Variants[name]; !ok {
			return errors.New("has no value for variant '%s'", name)
		}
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
