package host

import (
	"context"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/bale/pkg/errors"
)

const (
	// defaultAptLockWait is how long apt waits for another apt or dpkg run
	// to finish. unattended-upgrades holds the lock for minutes on a fresh
	// machine.
	defaultAptLockWait = 10 * time.Minute
	// defaultAptRetry is the pause between two updates that found the lock
	// on apt's lists taken.
	defaultAptRetry = 2 * time.Second
	// defaultAptStates is where apt keeps which packages it installed for
	// another one's sake, as apt-mark(8) names it.
	defaultAptStates = "/var/lib/apt/extended_states"
)

// aptEnv has apt and dpkg ask nothing, and answer in the words bale reads.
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
	deadline := time.Now().Add(l.aptLockWait)

	for {
		_, err := l.Run(ctx, l.aptGet("update"))
		if err == nil {
			return nil
		}

		if !lockTaken(err) || !time.Now().Before(deadline) {
			return errors.Wrap(err, "could not update package lists")
		}

		select {
		case <-ctx.Done():
			return errors.Wrap(ctx.Err(), "could not update package lists")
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
// dependency. It upgrades no package that is installed, and refuses an
// install that would remove one. apt asks nothing, and keeps a config file
// that the admin changed.
//
// The run goes on to its end whatever ctx says. apt that is killed takes the
// dpkg it runs with it, and dpkg cut off in the middle leaves a package half
// configured. apt then refuses every later run until someone runs dpkg
// --configure -a.
func (l *Local) InstallPackages(ctx context.Context, names []string) error {
	args := append([]string{
		"--yes",
		"--no-install-recommends",
		"--no-remove",
		"--no-upgrade",
		"-o", "Dpkg::Options::=--force-confdef",
		"-o", "Dpkg::Options::=--force-confold",
		"install", "--",
	}, names...)

	if _, err := l.Run(context.WithoutCancel(ctx), l.aptGet(args...)); err != nil {
		return errors.Wrap(err, "could not install packages: %s", strings.Join(names, ", "))
	}

	return nil
}

// MarkPackagesAuto marks installed packages as installed for another one's
// sake, so that apt autoremove takes them once nothing depends on them.
//
// apt-mark would do it without apt's lock, and an apt run that holds the
// lock writes its own marks over it when it ends. apt-get's markauto waits
// for the lock as an install does. apt-get no longer lists the command in
// its help, and every supported release still has it.
func (l *Local) MarkPackagesAuto(ctx context.Context, names []string) error {
	if _, err := l.Run(ctx, l.aptGet(append([]string{"markauto", "--"}, names...)...)); err != nil {
		return errors.Wrap(err, "could not mark packages as automatically installed: %s", strings.Join(names, ", "))
	}

	return nil
}

// aptGet is an apt-get command that waits for another apt run to finish, for
// as long as Local waits for one.
//
// Pattern-Only keeps apt-get to the names it is given. Without it, a name
// that is no package but holds a dot or a plus, as package names do, is taken
// as a regular expression: libjq. installs libjq1 and libjq-dev.
func (l *Local) aptGet(args ...string) Command {
	wait := "DPkg::Lock::Timeout=" + strconv.Itoa(int(l.aptLockWait/time.Second))

	return Command{
		Name: "apt-get",
		Args: append([]string{"-q", "-o", wait, "-o", "APT::Cmd::Pattern-Only=true"}, args...),
		Env:  aptEnv,
	}
}
