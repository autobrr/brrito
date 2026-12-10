package host

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/autobrr/bale/pkg/errors"
)

// What apt says when it gives up on a lock: on dpkg's once it waited its
// time, and on the lists' at once.
const (
	fakeDpkgLocked  = "E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?\n"
	fakeListsLocked = "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 1 (apt-get)\n"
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
// dependency of another package when auto is set.
func (f *Fake) PutPackage(name string, auto bool) {
	f.m.Lock()
	defer f.m.Unlock()

	f.packages[name] = &fakePackage{auto: auto}
}

// RemovePackage takes a package away, as an admin's apt-get remove does.
func (f *Fake) RemovePackage(name string) {
	f.m.Lock()
	defer f.m.Unlock()

	delete(f.packages, name)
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

// InstallPackages runs whatever ctx says, as it does on Local.
func (f *Fake) InstallPackages(_ context.Context, names []string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := f.checkApt("install", names); err != nil {
		return errors.Wrap(err, "could not install packages: %s", strings.Join(names, ", "))
	}

	for _, name := range names {
		f.install(name)
		f.packages[name].auto = false
	}

	return nil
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
}

func (f *Fake) MarkPackagesAuto(ctx context.Context, names []string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not mark packages as automatically installed: %s", strings.Join(names, ", "))
	}

	if err := f.checkApt("markauto", names); err != nil {
		return errors.Wrap(err, "could not mark packages as automatically installed: %s", strings.Join(names, ", "))
	}

	for _, name := range names {
		if p := f.packages[name]; p != nil {
			p.auto = true
		}
	}

	return nil
}

// checkApt fails an install or a mark the way apt does before it changes
// anything: on dpkg's lock, and on a name it knows nothing of. apt knows a
// package that is installed, or that its lists hold.
func (f *Fake) checkApt(command string, names []string) error {
	args := append([]string{command, "--"}, names...)

	if f.dpkgLocked {
		return aptFailed(args, fakeDpkgLocked)
	}

	for _, name := range names {
		if _, listed := f.lists[name]; listed || f.packages[name] != nil {
			continue
		}

		// The two commands word it differently.
		if command == "markauto" {
			return aptFailed(args, "E: Couldn't find package "+name+"\n")
		}

		return aptFailed(args, "E: Unable to locate package "+name+"\n")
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
