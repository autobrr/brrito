package host

import (
	"context"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// defaultAptLockWait is how long apt waits for another apt or dpkg run
	// to finish. unattended-upgrades holds the lock for minutes on a fresh
	// machine.
	defaultAptLockWait = 10 * time.Minute
	// defaultAptRetry is the pause between two apt runs that found one of
	// apt's locks taken.
	defaultAptRetry = 2 * time.Second
	// defaultAptStates is where apt keeps which packages it installed for
	// another one's sake, as apt-mark(8) names it.
	defaultAptStates = "/var/lib/apt/extended_states"
)

// aptEnv has apt and dpkg ask nothing, and answer in the words brrito reads.
var aptEnv = []string{
	"LC_ALL=C",
	"DEBIAN_FRONTEND=noninteractive",
	"APT_LISTCHANGES_FRONTEND=none",
}

// Package is what dpkg and apt hold of one package.
type Package struct {
	Name string
	// Installed says dpkg has the package installed and configured. One
	// that an interrupted dpkg run left half done is not.
	Installed bool
	// Auto says apt holds the package as installed for another one's sake,
	// so that apt autoremove takes it once nothing depends on it. Only an
	// installed package is.
	Auto bool
}

// Packages asks dpkg and apt about packages, in the order of names. A name
// neither knows is a package that is not installed. A package counts for the
// machine's own architecture alone, which is the one apt installs a name
// without one for.
//
// apt's marks come from the file apt keeps them in. apt-mark showauto reads
// the same, and takes most of a second to load apt's cache for it, on every
// plan of every package.
func (l *Local) Packages(ctx context.Context, names []string) ([]Package, error) {
	// With no names, dpkg-query lists every package it knows.
	if len(names) == 0 {
		return nil, nil
	}

	res, err := l.Run(ctx, Command{Name: "dpkg", Args: []string{"--print-architecture"}, Env: aptEnv})
	if err != nil {
		return nil, errors.Wrap(err, "could not read packages: %s", strings.Join(names, ", "))
	}

	arch := strings.TrimSpace(res.Stdout)

	res, err = l.Run(ctx, Command{
		Name: "dpkg-query",
		Args: append([]string{"--show", `--showformat=${Package}\t${Architecture}\t${db:Status-Status}\n`, "--"}, names...),
		Env:  aptEnv,
	})
	// dpkg-query exits 1 when it knows nothing of a name, and lists the others all the same.
	if exitErr, ok := errors.AsType[*ExitError](err); err != nil && (!ok || exitErr.Result.ExitCode != 1) {
		return nil, errors.Wrap(err, "could not read packages: %s", strings.Join(names, ", "))
	}

	installed := parseInstalled(res.Stdout, arch)

	// apt writes the file once it marks a package, so a machine may not have it.
	states, err := l.ReadFile(l.aptStates)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Wrap(err, "could not read packages: %s", strings.Join(names, ", "))
	}

	auto := parseAuto(string(states), arch)

	packages := make([]Package, 0, len(names))
	for _, name := range names {
		packages = append(packages, Package{Name: name, Installed: installed[name], Auto: installed[name] && auto[name]})
	}

	return packages, nil
}

// parseInstalled reads what dpkg-query printed, a name, an architecture and a
// status per line, into the names that are installed for arch.
//
// A package that is installed for two architectures has a line for each. One
// for all architectures counts for arch. A package whose triggers are still
// to run is configured, and counts as installed too: dpkg reports that state
// during another apt run.
func parseInstalled(output, arch string) map[string]bool {
	installed := make(map[string]bool)

	for line := range strings.SplitSeq(output, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || (fields[1] != arch && fields[1] != "all") {
			continue
		}

		switch fields[2] {
		case "installed", "triggers-awaited", "triggers-pending":
			installed[fields[0]] = true
		}
	}

	return installed
}

// parseAuto reads apt's extended_states into the names it holds as installed
// for another one's sake on arch. The file has a stanza per package and
// architecture, and apt drops a package's stanza when it marks it as
// installed by hand. A package for all architectures stands under the
// machine's own.
func parseAuto(states, arch string) map[string]bool {
	auto := make(map[string]bool)

	for stanza := range strings.SplitSeq(states, "\n\n") {
		fields := make(map[string]string)

		for line := range strings.SplitSeq(stanza, "\n") {
			key, value, _ := strings.Cut(line, ":")
			fields[key] = strings.TrimSpace(value)
		}

		if fields["Auto-Installed"] == "1" && fields["Architecture"] == arch {
			auto[fields["Package"]] = true
		}
	}

	return auto
}

// UpdatePackageLists fetches what the distro's repos hold now, so that an
// install finds the versions the mirrors have and not the ones they had when
// the lists were fetched last.
//
// apt's lock timeout covers dpkg's lock and not the one on the lists, which
// another update holds, such as apt-daily on a machine that just booted. So
// an update that finds that lock taken is tried again until the same wait
// is over.
func (l *Local) UpdatePackageLists(ctx context.Context) error {
	err := l.retryLocked(ctx, func(wait time.Duration) error {
		_, err := l.Run(ctx, l.aptGet(wait, "update"))

		return err
	})
	if err != nil {
		return errors.Wrap(err, "could not update package lists")
	}

	return nil
}

// retryLocked runs an apt command until it ends without finding one of
// apt's locks taken, or until Local has waited as long as it waits for one.
// run gets the time left of that wait. apt takes its locks before it changes
// anything, so a run that found one taken left the machine as it was.
func (l *Local) retryLocked(ctx context.Context, run func(wait time.Duration) error) error {
	deadline := time.Now().Add(l.aptLockWait)

	for {
		err := run(time.Until(deadline))
		if err == nil {
			return nil
		}

		if !lockTaken(err) || !time.Now().Before(deadline) {
			return err
		}

		select {
		case <-ctx.Done():
			return errors.Wrap(ctx.Err(), "gave up waiting for apt's lock")
		case <-time.After(l.aptRetry):
		}
	}
}

// lockTaken reports an apt run that ended because another held its lock.
func lockTaken(err error) bool {
	exitErr, ok := errors.AsType[*ExitError](err)

	return ok && strings.Contains(exitErr.Result.Stderr, "Could not get lock")
}

// InstallPackages installs packages from the distro's repos, and marks each
// as installed by hand, which also takes one that was there as another's
// dependency. A named package that is installed stays at its version, though
// apt upgrades a dependency that needs a newer one. apt refuses an install
// that would remove a package, asks nothing, and keeps a config file that
// the admin changed.
//
// Each name has to be a package of its own, which checkNames makes sure of
// first.
//
// Another apt run that only downloads holds the lock on apt's archives and
// not dpkg's, which apt's lock timeout covers. An install that finds that
// lock taken is tried again until the same wait is over.
//
// InstallPackages gives up when ctx ends only before apt starts. The run
// itself goes on to its end whatever ctx says. apt that is killed takes the
// dpkg it runs with it, and dpkg cut off in the middle leaves a package half
// configured. apt then refuses every later run until someone runs dpkg
// --configure -a.
func (l *Local) InstallPackages(ctx context.Context, names []string) error {
	if err := l.checkNames(ctx, names); err != nil {
		return errors.Wrap(err, "could not install packages: %s", strings.Join(names, ", "))
	}

	args := append([]string{
		"--yes",
		"--no-install-recommends",
		"--no-remove",
		"--no-upgrade",
		"-o", "Dpkg::Options::=--force-confdef",
		"-o", "Dpkg::Options::=--force-confold",
		"install", "--",
	}, names...)

	err := l.retryLocked(ctx, func(wait time.Duration) error {
		_, err := l.Run(context.WithoutCancel(ctx), l.aptGet(wait, args...))

		return err
	})
	if err != nil {
		return errors.Wrap(err, "could not install packages: %s", strings.Join(names, ", "))
	}

	return nil
}

// checkNames makes sure apt has a package of each name, in its lists or
// installed. apt-get installs another package for a name it reads as
// another's: one that provides it, such as libcurl4t64 for libcurl4 on
// releases since the 64-bit time move, and tree for tree+, a suffix that
// asks it to install tree. Packages would then never find the package by
// its name, and nothing would hand back the one apt installed.
//
// apt-cache show prints the record of each package it has, and nothing for
// such a name.
func (l *Local) checkNames(ctx context.Context, names []string) error {
	result, err := l.Run(ctx, Command{
		Name: "apt-cache",
		Args: append([]string{"-o", "APT::Cmd::Pattern-Only=true", "show", "--no-all-versions", "--"}, names...),
		Env:  aptEnv,
	})

	// apt-cache fails when it has none of them.
	if exitErr, ok := errors.AsType[*ExitError](err); ok && strings.Contains(exitErr.Result.Stderr, "No packages found") {
		err = nil
	}

	if err != nil {
		return errors.Wrap(err, "could not look up packages")
	}

	found := make(map[string]bool)

	// A record's fields start their lines, and a description's lines start
	// with a space.
	for line := range strings.Lines(result.Stdout) {
		if name, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "Package: "); ok {
			found[name] = true
		}
	}

	var missing []string

	for _, name := range names {
		if !found[name] {
			missing = append(missing, name)
		}
	}

	if len(missing) > 0 {
		return noPackage(missing)
	}

	return nil
}

// noPackage is the error for names apt has no package of.
func noPackage(names []string) error {
	return errors.New("apt has no package named %s, and a name that only other packages provide does not count", strings.Join(names, ", "))
}

// MarkPackagesAuto marks installed packages as installed for another one's
// sake, so that apt autoremove takes them once nothing depends on them.
//
// apt-mark would do it without apt's lock, and an apt run that holds the
// lock writes its own marks over it when it ends. apt-get's markauto waits
// for the lock as an install does. apt-get no longer lists the command in
// its help, and every supported release still has it.
func (l *Local) MarkPackagesAuto(ctx context.Context, names []string) error {
	if _, err := l.Run(ctx, l.aptGet(l.aptLockWait, append([]string{"markauto", "--"}, names...)...)); err != nil {
		return errors.Wrap(err, "could not mark packages as automatically installed: %s", strings.Join(names, ", "))
	}

	return nil
}

// aptGet is an apt-get command that waits up to wait for dpkg's lock.
//
// Pattern-Only stops apt-get from taking a name that is no package, but
// holds a dot or a plus as package names do, as a regular expression:
// libjq. installs libjq1 and libjq-dev. apt-get still reads other names as
// another's, which checkNames refuses before an install.
func (l *Local) aptGet(wait time.Duration, args ...string) Command {
	seconds := max(0, int(wait.Round(time.Second)/time.Second))

	return Command{
		Name: "apt-get",
		Args: append([]string{"-q", "-o", "DPkg::Lock::Timeout=" + strconv.Itoa(seconds), "-o", "APT::Cmd::Pattern-Only=true"}, args...),
		Env:  aptEnv,
	}
}
