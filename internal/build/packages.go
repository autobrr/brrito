package build

import (
	"context"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

// A name in the list of packages to hand back. The list is brrito's own
// file, and a name from it still goes onto dpkg's and apt's command lines.
var rxpPackage = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)

// ownPackages installs what brrito itself needs to fetch and patch the
// sources: the CA certificates the downloads are checked against, and
// patch when there is one to apply. They stay installed. A build comes
// before an instance's own package step, and one from brrito build has no
// instance at all, so nothing else has installed them by now.
func (r *run) ownPackages(ctx context.Context) error {
	names := []string{store.CAPackage}

	if len(r.spec.RecipePatches)+len(r.spec.Patches) > 0 {
		names = append(names, PatchPackage)
	}

	missing, err := r.missing(ctx, names)
	if err != nil || len(missing) == 0 {
		return err
	}

	r.note("installing %s", strings.Join(missing, ", "))

	if err := r.b.host.UpdatePackageLists(ctx); err != nil {
		return errors.Wrap(err, "could not install %s", strings.Join(missing, ", "))
	}

	if err := r.b.host.InstallPackages(ctx, missing); err != nil {
		return errors.Wrap(err, "could not install %s", strings.Join(missing, ", "))
	}

	return nil
}

// missing returns the packages that are not installed.
func (r *run) missing(ctx context.Context, names []string) ([]string, error) {
	packages, err := r.b.host.Packages(ctx, names)
	if err != nil {
		return nil, errors.Wrap(err, "could not look for packages")
	}

	var missing []string

	for _, pkg := range packages {
		if !pkg.Installed {
			missing = append(missing, pkg.Name)
		}
	}

	return missing, nil
}

// The first line of the list of packages to hand back says how far apt
// got with them.
const (
	// listInstalling is written before apt runs. A brrito that is killed
	// while apt runs leaves it, and then nothing says which of the packages
	// apt installed.
	listInstalling = "installing"
	// listInstalled is written once apt has installed every package.
	listInstalled = "installed"
)

// installPackages installs what the host build's script needs from apt and
// returns what hands it back: the packages that were not there, or were
// there for another package's sake, are marked as such again, so that apt
// autoremove takes the compiler and the headers once nothing needs them. A
// package someone installed by hand is left as it is.
//
// The names to hand back are written down beside the tree, before apt runs
// and again when it is done. A brrito that is killed during the build never
// hands them back, and the next build does it from the list. Nothing in
// state knows of them: a build may have no instance.
//
// The returned function is never nil, and hands back whatever an install
// that failed half way left.
func (r *run) installPackages(ctx context.Context, names []string) (func(context.Context) error, error) {
	none := func(context.Context) error { return nil }

	if len(names) == 0 {
		return none, nil
	}

	packages, err := r.b.host.Packages(ctx, names)
	if err != nil {
		return none, errors.Wrap(err, "could not look for the build's packages")
	}

	var ours []string

	fetch := false

	for _, pkg := range packages {
		if pkg.Installed && !pkg.Auto {
			continue
		}

		ours = append(ours, pkg.Name)
		fetch = fetch || !pkg.Installed
	}

	if len(ours) == 0 {
		r.note("the build's packages are installed: %s", strings.Join(names, ", "))

		return none, nil
	}

	if err := r.writePackageList(listInstalling, ours); err != nil {
		return none, err
	}

	handBack := func(ctx context.Context) error { return r.handBack(ctx, ours) }

	r.note("installing the build's packages: %s", strings.Join(ours, ", "))

	// Lists fetched a while ago may name versions the mirrors dropped.
	if fetch {
		if err := r.b.host.UpdatePackageLists(ctx); err != nil {
			return handBack, errors.Wrap(err, "could not install the build's packages")
		}
	}

	if err := r.b.host.InstallPackages(ctx, ours); err != nil {
		return handBack, errors.Wrap(err, "could not install the build's packages")
	}

	if err := r.writePackageList(listInstalled, ours); err != nil {
		return handBack, err
	}

	return handBack, nil
}

func (r *run) writePackageList(state string, names []string) error {
	content := state + "\n" + strings.Join(names, "\n") + "\n"

	if err := r.b.host.WriteFile(filepath.Join(r.b.workDir, packagesFile), []byte(content), fileMode); err != nil {
		return errors.Wrap(err, "could not write the list of the build's packages")
	}

	return nil
}

// handBack marks the packages of names that are installed by hand as
// installed for another's sake, and removes the list of them.
func (r *run) handBack(ctx context.Context, names []string) error {
	packages, err := r.b.host.Packages(ctx, names)
	if err != nil {
		return errors.Wrap(err, "could not hand the build's packages back to apt")
	}

	var held []string

	for _, pkg := range packages {
		if pkg.Installed && !pkg.Auto {
			held = append(held, pkg.Name)
		}
	}

	if len(held) > 0 {
		if err := r.b.host.MarkPackagesAuto(ctx, held); err != nil {
			return errors.Wrap(err, "could not hand the build's packages back to apt")
		}
	}

	return r.removePackageList()
}

func (r *run) removePackageList() error {
	if err := r.b.host.RemoveAll(filepath.Join(r.b.workDir, packagesFile)); err != nil {
		return errors.Wrap(err, "could not remove the list of the build's packages")
	}

	return nil
}

// handBackLeftover hands back the packages of a build that a killed brrito
// never finished.
//
// A list from before apt was done is not acted on. apt may have installed
// none of its packages, and one that is installed by hand by now may be the
// admin's own doing since, which brrito never marks for removal. Such a kill
// is rare beside one during the compile, and costs disk space alone: the
// log names the packages.
func (r *run) handBackLeftover(ctx context.Context) error {
	content, err := r.b.host.ReadFile(filepath.Join(r.b.workDir, packagesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return errors.Wrap(err, "could not read the list of the packages of the build before")
	}

	state, rest, _ := strings.Cut(string(content), "\n")

	names := slices.DeleteFunc(strings.Split(rest, "\n"), func(name string) bool {
		return !rxpPackage.MatchString(name)
	})

	if len(names) == 0 {
		return r.removePackageList()
	}

	if state != listInstalled {
		r.note("a build before this one was killed while apt installed its packages, and they are left as they are: %s", strings.Join(names, ", "))
		r.note("mark the ones nothing else needs with apt-mark auto, and apt autoremove takes them")

		return r.removePackageList()
	}

	return r.handBack(ctx, names)
}
