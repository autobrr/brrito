package engine

import (
	"regexp"
	"strings"

	"github.com/autobrr/bale/internal/resource"
	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/pkg/errors"
)

// osRelease names the machine's distro and its release.
const osRelease = "/etc/os-release"

// What os-release holds in ID and VERSION_ID, by its spec.
var rxpReleasePart = regexp.MustCompile(`^[a-z0-9._-]+$`)

// packages builds the apt packages the instance needs, in the order the
// recipe lists them.
//
// A package another instance records as installed by bale stays so here,
// though it is installed by hand by now. The last instance that needs it
// then hands it back, whichever installed it.
func (e *Engine) packages(i *instance) ([]managed, error) {
	if i.recipe.Apt == nil {
		return nil, nil
	}

	names := i.recipe.Apt.Packages

	if len(i.recipe.Apt.Release) > 0 {
		release, err := e.release()
		if err != nil {
			return nil, err
		}

		if names, err = i.recipe.Apt.For(release); err != nil {
			return nil, errors.Wrap(err, "could not use recipe %s", i.recipe.Name)
		}
	}

	others, err := e.otherPackages(i.key)
	if err != nil {
		return nil, err
	}

	var own map[string]bool

	if i.recorded != nil {
		if own, err = e.recordedPackages(i.recorded); err != nil {
			return nil, err
		}
	}

	lists := resource.NewPackageLists(e.host)
	packages := make([]managed, 0, len(names))

	for _, name := range names {
		packages = append(packages, resource.NewPackage(e.host, lists, name, others[name] || own[name]))
	}

	return packages, nil
}

// release names the machine's release as a recipe does: ID and VERSION_ID
// from os-release, such as debian-12.
func (e *Engine) release() (string, error) {
	data, err := e.host.ReadFile(osRelease)
	if err != nil {
		return "", errors.Wrap(err, "could not read the machine's release")
	}

	var id, version string

	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		value = strings.Trim(value, `"'`)

		switch key {
		case "ID":
			id = value
		case "VERSION_ID":
			version = value
		}
	}

	// Debian's testing and unstable name no VERSION_ID.
	if !rxpReleasePart.MatchString(id) || !rxpReleasePart.MatchString(version) {
		return "", errors.New("could not read the machine's release: %s names no ID and VERSION_ID that bale can use", osRelease)
	}

	return id + "-" + version, nil
}

// otherPackages reads the apt packages every other instance records, each
// with whether bale installed it. A package in it is one another instance
// needs. There is no state for the whole machine, so this is how bale counts
// the instances that need a package.
func (e *Engine) otherPackages(key state.Key) (map[string]bool, error) {
	keys, err := e.state.List()
	if err != nil {
		return nil, errors.Wrap(err, "could not list instances")
	}

	others := make(map[string]bool)

	for _, other := range keys {
		if other == key {
			continue
		}

		// An apply and a remove hold the lock, so no instance goes since
		// the list was made. A dry run that races a remove fails here as it
		// does on the ports.
		instance, err := e.state.FindByKey(other)
		if err != nil {
			return nil, errors.Wrap(err, "could not read instance: %s", other)
		}

		recorded, err := e.recordedPackages(instance)
		if err != nil {
			return nil, err
		}

		for name, installedByBale := range recorded {
			others[name] = others[name] || installedByBale
		}
	}

	return others, nil
}

// recordedPackages reads the apt packages an instance records, each with
// whether bale installed it.
func (e *Engine) recordedPackages(instance *state.Instance) (map[string]bool, error) {
	recorded := make(map[string]bool)

	for _, r := range instance.Resources {
		if r.Kind != resource.KindPackage {
			continue
		}

		p, err := resource.LoadPackage(e.host, r.ID, r.Attrs)
		if err != nil {
			return nil, errors.Wrap(err, "could not read state of instance: %s", instance.Key)
		}

		recorded[r.ID] = p.InstalledByBale
	}

	return recorded, nil
}

// sharePackages tells each package among resources whether another instance
// needs it, so that dropping it here leaves it to that one. It reads the
// other instances only when there is a package to tell.
func (e *Engine) sharePackages(key state.Key, resources []managed) error {
	var packages []*resource.Package

	for _, r := range resources {
		if p, ok := r.(*resource.Package); ok {
			packages = append(packages, p)
		}
	}

	if len(packages) == 0 {
		return nil
	}

	others, err := e.otherPackages(key)
	if err != nil {
		return err
	}

	for _, p := range packages {
		_, needed := others[p.Name]
		p.Share(needed)
	}

	return nil
}
