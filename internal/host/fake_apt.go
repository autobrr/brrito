package host

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// What apt says when it gives up on a lock: on dpkg's once it waited its
// time, and on the lists' and the archives' at once.
const (
	fakeDpkgLocked     = "E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?\n"
	fakeListsLocked    = "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 1 (apt-get)\n"
	fakeArchivesLocked = "E: Could not get lock /var/cache/apt/archives/lock. It is held by process 1 (apt-get)\n"
)

// fakePackage is an installed package as the fake dpkg and apt hold it.
type fakePackage struct {
	auto bool
}

// AddMirrorPackage makes the distro's mirrors offer a package, with the
// packages it depends on. apt knows it from the next update on.
func (f *Fake) AddMirrorPackage(name string, depends ...string) {
	f.m.Lock()
	defer f.m.Unlock()

	f.mirror[name] = depends
}

// PutPackage installs a package as another tool did: by hand, or as the
// dependency of another package when auto is set. A package that was not
// installed sets up the units it ships.
func (f *Fake) PutPackage(name string, auto bool) {
	f.m.Lock()
	defer f.m.Unlock()

	_, installed := f.packages[name]
	f.packages[name] = &fakePackage{auto: auto}

	if !installed {
		f.installUnits(name)
	}
}

// RemovePackage takes a package away, as an admin's apt-get remove does.
func (f *Fake) RemovePackage(name string) {
	f.m.Lock()
	defer f.m.Unlock()

	delete(f.packages, name)
	f.removeUnits(name)
}

// LockApt makes another apt run hold dpkg's lock, or let go of it. While it
// holds the lock, every install and every mark fails, as one does on Local
// once it waited its time.
func (f *Fake) LockApt(held bool) {
	f.m.Lock()
	defer f.m.Unlock()

	f.dpkgLocked = held
}

// LockAptLists makes another update hold the lock on apt's lists, or let
// go of it. While it holds the lock, an update fails.
func (f *Fake) LockAptLists(held bool) {
	f.m.Lock()
	defer f.m.Unlock()

	f.listsLocked = held
}

// LockAptArchives makes another apt run that downloads hold the lock on
// apt's archives, or let go of it. While it holds the lock, an install that
// has a package to download fails, as one does on Local once it waited its
// time.
func (f *Fake) LockAptArchives(held bool) {
	f.m.Lock()
	defer f.m.Unlock()

	f.archivesLocked = held
}

func (f *Fake) Packages(ctx context.Context, names []string) ([]Package, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, errors.Wrap(err, "could not read packages: %s", strings.Join(names, ", "))
	}

	if len(names) == 0 {
		return nil, nil
	}

	packages := make([]Package, 0, len(names))

	for _, name := range names {
		p := Package{Name: name}

		if installed := f.packages[name]; installed != nil {
			p.Installed = true
			p.Auto = installed.auto
		}

		packages = append(packages, p)
	}

	return packages, nil
}

func (f *Fake) UpdatePackageLists(ctx context.Context) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not update package lists")
	}

	if f.listsLocked {
		return errors.Wrap(aptFailed([]string{"update"}, fakeListsLocked), "could not update package lists")
	}

	f.lists = maps.Clone(f.mirror)

	return nil
}

// InstallPackages gives up when ctx ends before apt starts, and refuses a
// name apt has no package of, as it does on Local.
func (f *Fake) InstallPackages(ctx context.Context, names []string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := f.checkInstall(ctx, names); err != nil {
		return errors.Wrap(err, "could not install packages: %s", strings.Join(names, ", "))
	}

	for _, name := range names {
		f.install(name)
		f.packages[name].auto = false
	}

	return nil
}

// checkInstall fails an install before it changes anything: on a name apt
// has no package of, on dpkg's lock, and on the archives' lock when there
// is a package to download.
func (f *Fake) checkInstall(ctx context.Context, names []string) error {
	if err := ctx.Err(); err != nil {
		return err //nolint:wrapcheck // InstallPackages wraps it.
	}

	var missing []string

	for _, name := range names {
		if !f.known(name) {
			missing = append(missing, name)
		}
	}

	if len(missing) > 0 {
		return noPackage(missing)
	}

	args := append([]string{"install", "--"}, names...)

	if f.dpkgLocked {
		return aptFailed(args, fakeDpkgLocked)
	}

	if f.archivesLocked && slices.ContainsFunc(names, func(name string) bool { return f.packages[name] == nil }) {
		return aptFailed(args, fakeArchivesLocked)
	}

	return nil
}

// known says apt knows a package: it is installed, or its lists hold it.
func (f *Fake) known(name string) bool {
	_, listed := f.lists[name]

	return listed || f.packages[name] != nil
}

// install installs a package and what it depends on, the dependencies marked
// as such. An installed package keeps its mark.
func (f *Fake) install(name string) {
	if f.packages[name] != nil {
		return
	}

	f.packages[name] = &fakePackage{auto: true}

	for _, dependency := range f.lists[name] {
		f.install(dependency)
	}

	f.installUnits(name)
}

func (f *Fake) MarkPackagesAuto(ctx context.Context, names []string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not mark packages as automatically installed: %s", strings.Join(names, ", "))
	}

	if err := f.checkMark(names); err != nil {
		return errors.Wrap(err, "could not mark packages as automatically installed: %s", strings.Join(names, ", "))
	}

	for _, name := range names {
		if p := f.packages[name]; p != nil {
			p.auto = true
		}
	}

	return nil
}

// checkMark fails a mark the way apt does before it changes anything: on
// dpkg's lock, and on a name it knows nothing of.
func (f *Fake) checkMark(names []string) error {
	args := append([]string{"markauto", "--"}, names...)

	if f.dpkgLocked {
		return aptFailed(args, fakeDpkgLocked)
	}

	for _, name := range names {
		if !f.known(name) {
			return aptFailed(args, "E: Couldn't find package "+name+"\n")
		}
	}

	return nil
}

// aptFailed is the error of an apt-get run that exited 100.
func aptFailed(args []string, stderr string) error {
	return &ExitError{
		Command: Command{Name: "apt-get", Args: slices.Clone(args)},
		Result:  Result{Stderr: stderr, ExitCode: 100},
	}
}
