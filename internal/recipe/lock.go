package recipe

import (
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/bale/pkg/errors"
)

// LockSchemaVersion is the versions.lock format this bale reads.
const LockSchemaVersion = 1

// The architectures bale installs on, named as Go names them.
var architectures = []string{"amd64", "arm64"}

var (
	rxpSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// The store names a directory after the version, so a version is held to
	// what is safe in a path. The store has the same rule and refuses
	// anything else at install.
	rxpVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,63}$`)
)

// Lock is a recipe's versions.lock: every version bale can install and where
// each artifact comes from. Install reads it and never asks upstream what
// exists, which keeps an install reproducible and off rate-limited APIs.
type Lock struct {
	Schema int `toml:"schema"`
	// Versions lists the newest first, so the first one is what `latest` means.
	Versions []LockVersion `toml:"version"`
}

type LockVersion struct {
	Version string `toml:"version"`
	// Prebuilt holds one artifact per architecture.
	Prebuilt map[string]Artifact `toml:"prebuilt"`
}

// Artifact is one download, pinned by its hash.
type Artifact struct {
	URL    string `toml:"url"`
	SHA256 string `toml:"sha256"`
}

// Latest returns the newest version.
func (l *Lock) Latest() LockVersion {
	return l.Versions[0]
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

func (l *Lock) validate(source Source) error {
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

		if _, ok := seen[v.Version]; ok {
			return errors.New("version %s is listed twice", v.Version)
		}

		seen[v.Version] = struct{}{}

		if source.Prebuilt != nil && len(v.Prebuilt) == 0 {
			return errors.New("version %s has no prebuilt artifact", v.Version)
		}

		for _, arch := range slices.Sorted(maps.Keys(v.Prebuilt)) {
			if err := v.Prebuilt[arch].validate(arch); err != nil {
				return errors.Wrap(err, "version %s", v.Version)
			}
		}
	}

	return l.validateOrder()
}

// validateOrder holds the lock to newest first, which Latest relies on. It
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

func (a Artifact) validate(arch string) error {
	if !slices.Contains(architectures, arch) {
		return errors.New("unknown architecture '%s': must be amd64 or arm64", arch)
	}

	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("%s url '%s' is not an https url", arch, a.URL)
	}

	// The error leaves the URL out, since what it holds is a secret.
	if u.User != nil {
		return errors.New("%s url must not hold a user or a password", arch)
	}

	if strings.Trim(u.Path, "/") == "" {
		return errors.New("%s url '%s' names no file", arch, a.URL)
	}

	if !rxpSHA256.MatchString(a.SHA256) {
		return errors.New("%s sha256 must be 64 lowercase hex characters", arch)
	}

	return nil
}
