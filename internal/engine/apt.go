package engine

import (
	"encoding/json/v2"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

// osRelease names the machine's distro and its release.
const osRelease = "/etc/os-release"

// What os-release holds in ID and VERSION_ID, by its spec.
var rxpReleasePart = regexp.MustCompile(`^[a-z0-9._-]+$`)

// packages builds the apt packages the instance needs, in the order the
// recipe lists them. The package that is the app itself comes last, so that
// what it needs beside it is there when its scripts start it.
//
// A package another instance records as installed by brrito stays so here,
// though it is installed by hand by now. The last instance that needs it
// then hands it back, whichever installed it. handOver covers an instance
// planned before another installed the package.
func (e *Engine) packages(i *instance) ([]managed, error) {
	names, err := e.packageNames(i)
	if err != nil || len(names) == 0 {
		return nil, err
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
		pkg := resource.NewPackage(e.host, lists, name, others[name] || own[name])

		if apt := i.recipe.Apt; apt != nil && apt.Stop[name] != "" {
			pkg.Stops(e.host, apt.Stop[name])
		}

		packages = append(packages, pkg)
	}

	return packages, nil
}

// packageNames lists the apt packages the instance needs on this machine.
//
// The first is brrito's own: the CA certificates it checks a server against,
// for an instance brrito fetches something for. A minimal image comes without
// them, and the download or the request to a certificate authority would
// fail. It is a package of the instance like the recipe's, so the last
// instance that needs it hands it back. A recipe that lists it for its app
// keeps it where it lists it.
func (e *Engine) packageNames(i *instance) ([]string, error) {
	// An image brings what its app needs beside it, and Podman fetches it.
	// A hook still runs on the machine, with the tools it calls.
	if i.contained() {
		return i.recipe.Hooks.Packages(), nil
	}

	names, err := e.besidePackages(i.recipe)
	if err != nil {
		return nil, err
	}

	names = slices.Clone(names)

	if i.fetches() && !slices.Contains(names, store.CAPackage) {
		names = slices.Insert(names, 0, store.CAPackage)
	}

	built, err := e.builtPackages(i)
	if err != nil {
		return nil, err
	}

	for _, name := range built {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	for _, name := range i.recipe.Hooks.Packages() {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	if i.recipe.Source.Package != nil {
		names = append(names, i.recipe.Source.Package.Name)
	}

	return names, nil
}

// builtPackages lists the apt packages an instance from a build needs
// beside the recipe's: patch, which applies its patches at every build, and
// for a program compiled against the release's own libraries, those
// libraries. What the compile itself needs is the build's to install and to
// hand back when it ends.
func (e *Engine) builtPackages(i *instance) ([]string, error) {
	if !i.built() {
		return nil, nil
	}

	if i.builder != recipe.BuilderHost {
		return []string{build.PatchPackage}, nil
	}

	release, err := e.release()
	if err != nil {
		return nil, err
	}

	runtime, err := i.recipe.Source.Build.Host.RuntimeFor(release)
	if err != nil {
		return nil, errors.Wrap(err, "could not use recipe %s", i.recipe.Name)
	}

	return append([]string{build.PatchPackage}, runtime...), nil
}

// fetches reports whether brrito itself asks a server over https for the
// instance: for the build it runs, or for its certificate. It goes by what
// the instance is and not by what this apply has left to fetch, so the
// package stays the instance's from one apply to the next.
func (i *instance) fetches() bool {
	if !i.contained() && !i.recipe.Packaged() && !filepath.IsAbs(i.artifact.URL) {
		return true
	}

	return i.recipe.Proxy != nil && i.inputs[recipe.ProxyDomainInput] != ""
}

// besidePackages lists the apt packages a recipe needs beside its app on
// this machine's release.
func (e *Engine) besidePackages(r *recipe.Recipe) ([]string, error) {
	if r.Apt == nil {
		return nil, nil
	}

	if len(r.Apt.Release) == 0 {
		return r.Apt.Packages, nil
	}

	release, err := e.release()
	if err != nil {
		return nil, err
	}

	names, err := r.Apt.For(release)
	if err != nil {
		return nil, errors.Wrap(err, "could not use recipe %s", r.Name)
	}

	return names, nil
}

// setRelease gives the templates of a recipe that sets values per release
// the ones of this machine's release. A recipe that sets none asks nothing
// of the machine.
func (e *Engine) setRelease(i *instance) error {
	if len(i.recipe.Release) == 0 {
		return nil
	}

	release, err := e.release()
	if err != nil {
		return err
	}

	values, err := i.recipe.ReleaseValues(release)
	if err != nil {
		return errors.Wrap(err, "could not use recipe %s", i.recipe.Name)
	}

	for name, value := range values {
		i.values[recipe.VarRelease(name)] = value
	}

	return nil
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
		return "", errors.New("could not read the machine's release: %s names no ID and VERSION_ID that brrito can use", osRelease)
	}

	return id + "-" + version, nil
}

// otherPackages reads the apt packages every other instance records, each
// with whether brrito installed it. A package in it is one another instance
// needs. There is no state for the whole machine, so this is how brrito counts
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

		for name, installedByBrrito := range recorded {
			others[name] = others[name] || installedByBrrito
		}
	}

	return others, nil
}

// recordedPackages reads the apt packages an instance records, each with
// whether brrito installed it.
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

		recorded[r.ID] = p.InstalledByBrrito
	}

	return recorded, nil
}

// sharePackages tells each package among resources whether another instance
// needs it, so that dropping it here, or undoing what an apply did to it,
// leaves it to that one. It reads the other instances only when there is a
// package to tell.
func (e *Engine) sharePackages(key state.Key, resources []managed) error {
	if !slices.ContainsFunc(resources, isPackage) {
		return nil
	}

	others, err := e.otherPackages(key)
	if err != nil {
		// Without the others to go by, every package stays as it is.
		for _, r := range resources {
			if p, ok := r.(*resource.Package); ok {
				p.Share(true)
			}
		}

		return err
	}

	for _, r := range resources {
		share(r, others)
	}

	return nil
}

// recordsBrritoPackage says whether recorded holds an apt package that brrito
// installed. Only such a package is handed back, so only its remove needs to
// know which packages the other instances need. Every instance brrito
// downloads for records the CA certificates, which most machines had before
// brrito: reading the others for those would let one unreadable instance
// block the remove of every app.
func recordsBrritoPackage(recorded []state.Resource) bool {
	return slices.ContainsFunc(recorded, func(r state.Resource) bool {
		if r.Kind != resource.KindPackage {
			return false
		}

		var attrs struct {
			InstalledByBrrito bool `json:"installed_by_brrito"`
		}

		// A record that cannot be read counts as brrito's, so the remove
		// reads the others as it did before.
		if err := json.Unmarshal(r.Attrs, &attrs); err != nil {
			return true
		}

		return attrs.InstalledByBrrito
	})
}

// share tells r, when it is a package, whether one of others needs it.
func share(r managed, others map[string]bool) {
	if p, ok := r.(*resource.Package); ok {
		_, needed := others[p.Name]
		p.Share(needed)
	}
}

func isPackage(r managed) bool {
	_, ok := r.(*resource.Package)

	return ok
}

// handOver passes on that brrito installed a package to the other instances
// that record it, when this one lets go of the package. Their records may
// say the package was there before them: someone removed it since, or held
// it for another's sake, and brrito installed it again. The last of them then
// hands it back.
//
// It writes the other instances' state outside the journal. What it writes
// holds whatever becomes of this apply or remove.
func (e *Engine) handOver(key state.Key, r managed) error {
	p, ok := r.(*resource.Package)
	if !ok || !p.InstalledByBrrito {
		return nil
	}

	keys, err := e.state.List()
	if err != nil {
		return errors.Wrap(err, "could not list instances")
	}

	for _, other := range keys {
		if other == key {
			continue
		}

		instance, err := e.state.FindByKey(other)
		if err != nil {
			return errors.Wrap(err, "could not read instance: %s", other)
		}

		n := slices.IndexFunc(instance.Resources, func(have state.Resource) bool {
			return have.Kind == resource.KindPackage && have.ID == p.Name
		})
		if n < 0 {
			continue
		}

		theirs, err := resource.LoadPackage(e.host, p.Name, instance.Resources[n].Attrs)
		if err != nil {
			return errors.Wrap(err, "could not read state of instance: %s", other)
		}

		// record writes nothing for one that says so already.
		theirs.InstalledByBrrito = true

		attrs, err := theirs.Attrs()
		if err != nil {
			return err //nolint:wrapcheck // Attrs names the package.
		}

		if err := e.record(instance, state.Resource{Kind: resource.KindPackage, ID: p.Name, Attrs: attrs}); err != nil {
			return err
		}
	}

	return nil
}
