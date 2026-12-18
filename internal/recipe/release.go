package recipe

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// prefixRelease starts the name of a variable that holds a value of the
// machine's release.
const prefixRelease = "release."

var (
	// The name of a release's value, which follows the prefix in a variable.
	rxpReleaseValueName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// A release's value is a version or a part of a name, such as the 8.4 of
	// php-fpm8.4. It means nothing special to a unit file, a command line or
	// a config file of any format, so it goes into each as it is. It starts
	// with a letter or a digit, so it is no option of a command by itself.
	rxpReleaseValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]*$`)
)

// VarRelease is the name of the variable that holds a value of the machine's
// release.
func VarRelease(name string) string {
	return prefixRelease + name
}

// ReleaseValues returns the values the recipe sets for a release, by the
// names its templates use.
func (r *Recipe) ReleaseValues(release string) (map[string]string, error) {
	if len(r.Release) == 0 {
		return nil, nil //nolint:nilnil // A recipe with no values per release has none on any.
	}

	values, ok := r.Release[release]
	if !ok {
		return nil, errors.New("release values are set for %s, and not for this machine's release %s", strings.Join(slices.Sorted(maps.Keys(r.Release)), ", "), release)
	}

	return values, nil
}

// releaseNames returns the names of the values the recipe sets per release.
// Every release sets the same ones, so the first has the list.
func (r *Recipe) releaseNames() []string {
	return slices.Sorted(maps.Keys(r.Release[Releases[0]]))
}

// validateRelease checks the values a recipe sets per release. Like
// apt.release, the table names every release brrito supports, so that a new
// release fails here in each recipe that needs a value for it, and not on a
// user's machine. Each release sets the same names, so a template that uses
// one renders on all of them.
func (r *Recipe) validateRelease() error {
	if len(r.Release) == 0 {
		return nil
	}

	for _, release := range Releases {
		if _, ok := r.Release[release]; !ok {
			return errors.New("release does not name %s, and has to name every release brrito supports: %s", release, strings.Join(Releases, ", "))
		}
	}

	names := slices.Sorted(maps.Keys(r.Release[Releases[0]]))
	if len(names) == 0 {
		return errors.New("release %s sets no value", Releases[0])
	}

	for _, release := range slices.Sorted(maps.Keys(r.Release)) {
		if !slices.Contains(Releases, release) {
			return errors.New("release names '%s', which is not a release brrito supports: %s", release, strings.Join(Releases, ", "))
		}

		if err := checkReleaseValues(release, r.Release[release], names); err != nil {
			return err
		}
	}

	return nil
}

// checkReleaseValues holds the values of one release to the names the
// first release sets, and each value to what goes anywhere as it is.
func checkReleaseValues(release string, values map[string]string, names []string) error {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if !rxpReleaseValueName.MatchString(name) {
			return errors.New("release %s sets '%s', which is no name a template can use: lowercase letters, digits and underscores, starting with a letter", release, name)
		}

		if !slices.Contains(names, name) {
			return errors.New("release %s sets '%s', which %s does not: every release sets the same values", release, name, Releases[0])
		}

		if !rxpReleaseValue.MatchString(values[name]) || strings.Contains(values[name], "..") {
			return errors.New("release %s sets %s to '%s': a value is a version or a part of a name, which starts with a letter or a digit, has no two dots in a row, and is made of letters, digits and . _ + ~ -", release, name, values[name])
		}
	}

	for _, name := range names {
		if _, ok := values[name]; !ok {
			return errors.New("release %s does not set '%s', which %s does: every release sets the same values", release, name, Releases[0])
		}
	}

	return nil
}
