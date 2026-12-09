package recipe

import (
	"net/url"
	"regexp"
	"slices"

	"github.com/autobrr/bale/pkg/errors"
)

// LockSchemaVersion is the versions.lock format this bale reads.
const LockSchemaVersion = 1

// The architectures bale installs on, named as Go names them.
var architectures = []string{"amd64", "arm64"}

var rxpSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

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
	if l.Schema != LockSchemaVersion {
		return errors.New("schema is %d, and this bale reads %d", l.Schema, LockSchemaVersion)
	}

	if len(l.Versions) == 0 {
		return errors.New("no versions")
	}

	seen := make(map[string]struct{}, len(l.Versions))

	for _, v := range l.Versions {
		if v.Version == "" {
			return errors.New("a version has no version number")
		}

		if _, ok := seen[v.Version]; ok {
			return errors.New("version %s is listed twice", v.Version)
		}

		seen[v.Version] = struct{}{}

		if source.Prebuilt != nil && len(v.Prebuilt) == 0 {
			return errors.New("version %s has no prebuilt artifact", v.Version)
		}

		for arch, artifact := range v.Prebuilt {
			if err := artifact.validate(arch); err != nil {
				return errors.Wrap(err, "version %s", v.Version)
			}
		}
	}

	return nil
}

func (a Artifact) validate(arch string) error {
	if !slices.Contains(architectures, arch) {
		return errors.New("unknown architecture '%s': must be amd64 or arm64", arch)
	}

	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("%s url '%s' is not an https url", arch, a.URL)
	}

	if !rxpSHA256.MatchString(a.SHA256) {
		return errors.New("%s sha256 must be 64 lowercase hex characters", arch)
	}

	return nil
}
