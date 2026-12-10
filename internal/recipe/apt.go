package recipe

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/bale/pkg/errors"
)

// Releases are the releases bale supports, named as a recipe's apt.release
// names them: ID and VERSION_ID from /etc/os-release.
var Releases = []string{"debian-12", "debian-13", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04"}

// A package name as Debian's policy has it. It never starts with a dash, so
// apt cannot take one for an option either.
var rxpPackageName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)

// Apt lists the packages from the distro's own repos that the app needs
// beside it. bale installs the ones that are missing before the app's files,
// and takes the version the release ships.
type Apt struct {
	// Packages are names every release has.
	Packages []string `toml:"packages"`
	// Release holds the names that differ from one release to the next, such
	// as libicu's, which carries its version. A recipe that has it names
	// every release in Releases, even one that needs nothing more.
	Release map[string][]string `toml:"release"`
}

// For returns the packages the app needs on a release: the ones every release
// has, then the release's own.
func (a *Apt) For(release string) ([]string, error) {
	if len(a.Release) == 0 {
		return a.Packages, nil
	}

	names, ok := a.Release[release]
	if !ok {
		return nil, errors.New("apt packages are listed for %s, and not for this machine's release %s", strings.Join(slices.Sorted(maps.Keys(a.Release)), ", "), release)
	}

	return slices.Concat(a.Packages, names), nil
}

func (r *Recipe) validateApt() error {
	a := r.Apt
	if a == nil {
		return nil
	}

	if len(a.Packages) == 0 && len(a.Release) == 0 {
		return errors.New("apt lists no packages")
	}

	if err := checkPackages(a.Packages); err != nil {
		return errors.Wrap(err, "apt.packages")
	}

	if len(a.Release) == 0 {
		return nil
	}

	for _, release := range Releases {
		if _, ok := a.Release[release]; !ok {
			return errors.New("apt.release lists no packages for %s, and has to name every release bale supports: %s", release, strings.Join(Releases, ", "))
		}
	}

	for _, release := range slices.Sorted(maps.Keys(a.Release)) {
		if !slices.Contains(Releases, release) {
			return errors.New("apt.release names '%s', which is not a release bale supports: %s", release, strings.Join(Releases, ", "))
		}

		if err := checkPackages(slices.Concat(a.Packages, a.Release[release])); err != nil {
			return errors.Wrap(err, "apt.release %s", release)
		}
	}

	return nil
}

// checkPackages holds a list of package names to Debian's rule, and to each
// name once.
func checkPackages(names []string) error {
	for n, name := range names {
		if !rxpPackageName.MatchString(name) {
			return errors.New("invalid package name '%s': must be lowercase letters, digits and any of + . -", name)
		}

		if slices.Contains(names[:n], name) {
			return errors.New("package '%s' is listed twice", name)
		}
	}

	return nil
}
