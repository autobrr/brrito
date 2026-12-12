package host

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// envAptConformance runs the apt conformance suite against Local as well.
// The suite installs and marks real packages, so it is for a Debian or Ubuntu
// machine that it may change, run as root. The e2e runs it in every distro
// it launches.
const envAptConformance = "BRRITO_TEST_APT"

// The locks apt takes, as another apt run holds them.
const (
	dpkgLock     = "/var/lib/dpkg/lock-frontend"
	listsLock    = "/var/lib/apt/lists/lock"
	archivesLock = "/var/cache/apt/archives/lock"
)

// aptMachine is the part of a host that installs packages.
type aptMachine interface {
	Packages(ctx context.Context, names []string) ([]Package, error)
	UpdatePackageLists(ctx context.Context) error
	InstallPackages(ctx context.Context, names []string) error
	MarkPackagesAuto(ctx context.Context, names []string) error
}

var (
	_ aptMachine = (*Local)(nil)
	_ aptMachine = (*Fake)(nil)
)

// aptSubject is a host the suite runs against, and a way to take one of its
// apt locks the way another apt run does. hold returns what gives it back.
type aptSubject struct {
	host aptMachine
	hold func(t *testing.T, lock string) func()
}

// conformApt runs fn against Fake, with a mirror that offers what Debian and
// Ubuntu do of the packages the suite uses, and against Local when asked to.
func conformApt(t *testing.T, fn func(t *testing.T, s aptSubject)) {
	t.Helper()

	t.Run("fake", func(t *testing.T) {
		f := NewFake()
		f.AddMirrorPackage("jq", "libjq1")
		f.AddMirrorPackage("libjq1", "libonig5")
		f.AddMirrorPackage("libonig5")
		f.AddMirrorPackage("tree")

		fn(t, aptSubject{host: f, hold: func(_ *testing.T, lock string) func() {
			hold := map[string]func(bool){
				dpkgLock:     f.LockApt,
				listsLock:    f.LockAptLists,
				archivesLock: f.LockAptArchives,
			}[lock]

			hold(true)

			return func() { hold(false) }
		}})
	})

	t.Run("local", func(t *testing.T) {
		if os.Getenv(envAptConformance) != "1" {
			t.Skipf("set %s=1 to install real packages on this machine", envAptConformance)
		}

		// Short waits, so a held lock fails the suite's calls in seconds.
		l := NewLocal()
		l.aptLockWait = 3 * time.Second
		l.aptRetry = 200 * time.Millisecond

		fn(t, aptSubject{host: l, hold: holdLock})
	})
}

// holdLock takes the lock apt takes on a file. apt's locks are fcntl locks,
// which other processes see and flock does not take.
func holdLock(t *testing.T, name string) func() {
	t.Helper()

	// apt makes the archives' directory at its first download.
	require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o755))

	file, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o640)
	require.NoError(t, err)

	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	require.NoError(t, unix.FcntlFlock(file.Fd(), unix.F_SETLK, &lock))

	return func() {
		// Closing the file gives the lock back.
		assert.NoError(t, file.Close())
	}
}

func assertPackages(t *testing.T, h aptMachine, want ...Package) {
	t.Helper()

	names := make([]string, 0, len(want))
	for _, p := range want {
		names = append(names, p.Name)
	}

	got, err := h.Packages(t.Context(), names)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// requireNoPackage checks that an install refused names apt has no package
// of, before it ran apt-get.
func requireNoPackage(t *testing.T, err error, names string) {
	t.Helper()

	require.ErrorContains(t, err, "apt has no package named "+names+",")

	_, ran := errors.AsType[*ExitError](err)
	assert.False(t, ran, "apt-get ran: %v", err)
}

// requireAptFailed checks that apt ran and gave up, as it does before it
// changes anything.
func requireAptFailed(t *testing.T, err error, stderr string) {
	t.Helper()

	exitErr, ok := errors.AsType[*ExitError](err)
	require.True(t, ok, "not an exit error: %v", err)
	assert.Equal(t, 100, exitErr.Result.ExitCode)
	assert.Contains(t, exitErr.Result.Stderr, stderr)
}

func TestConformance_Apt(t *testing.T) {
	conformApt(t, func(t *testing.T, s aptSubject) {
		ctx := t.Context()
		h := s.host

		var (
			jq       = Package{Name: "jq"}
			libjq1   = Package{Name: "libjq1"}
			libonig5 = Package{Name: "libonig5"}
			tree     = Package{Name: "tree"}
			unknown  = Package{Name: "brrito-no-such-package"}
		)

		// The suite has nothing to show on a machine that has them.
		assertPackages(t, h, jq, libjq1, libonig5, tree, unknown)

		require.NoError(t, h.UpdatePackageLists(ctx))

		// Every name is checked before anything changes.
		err := h.InstallPackages(ctx, []string{"tree", unknown.Name})
		requireNoPackage(t, err, unknown.Name)
		assertPackages(t, h, tree)

		// A name is a name, and never a pattern for others, nor another
		// package with what apt reads into a suffix: tree+ asks for tree.
		err = h.InstallPackages(ctx, []string{"libjq.", "tree+"})
		requireNoPackage(t, err, "libjq., tree+")
		assertPackages(t, h, jq, libjq1, libonig5, tree)

		// What jq depends on comes in marked as installed for its sake.
		require.NoError(t, h.InstallPackages(ctx, []string{"jq"}))
		assertPackages(t, h,
			Package{Name: "jq", Installed: true},
			Package{Name: "libjq1", Installed: true, Auto: true},
			Package{Name: "libonig5", Installed: true, Auto: true},
			tree,
		)

		// Installing a dependency by name marks it as installed by hand.
		require.NoError(t, h.InstallPackages(ctx, []string{"libjq1"}))
		assertPackages(t, h,
			Package{Name: "libjq1", Installed: true},
			Package{Name: "libonig5", Installed: true, Auto: true},
		)

		require.NoError(t, h.MarkPackagesAuto(ctx, []string{"jq", "libjq1"}))
		assertPackages(t, h,
			Package{Name: "jq", Installed: true, Auto: true},
			Package{Name: "libjq1", Installed: true, Auto: true},
		)

		require.NoError(t, h.InstallPackages(ctx, []string{"jq"}))
		assertPackages(t, h,
			Package{Name: "jq", Installed: true},
			Package{Name: "libjq1", Installed: true, Auto: true},
		)

		// A package that is not installed can be marked, and stays as it was.
		require.NoError(t, h.MarkPackagesAuto(ctx, []string{"tree"}))
		assertPackages(t, h, tree)

		err = h.MarkPackagesAuto(ctx, []string{unknown.Name})
		requireAptFailed(t, err, "Couldn't find package "+unknown.Name)

		// While another apt run holds dpkg's lock, an install and a mark
		// change nothing. An update takes another lock.
		release := s.hold(t, dpkgLock)

		requireAptFailed(t, h.InstallPackages(ctx, []string{"tree"}), "Unable to acquire the dpkg frontend lock")
		requireAptFailed(t, h.MarkPackagesAuto(ctx, []string{"jq"}), "Unable to acquire the dpkg frontend lock")
		require.NoError(t, h.UpdatePackageLists(ctx))

		release()

		assertPackages(t, h, Package{Name: "jq", Installed: true}, tree)

		// Another run that downloads holds the archives' lock, which apt
		// does not wait for, and the install tries again until its wait is
		// over.
		release = s.hold(t, archivesLock)
		requireAptFailed(t, h.InstallPackages(ctx, []string{"tree"}), "Could not get lock "+archivesLock)
		assertPackages(t, h, tree)
		release()

		release = s.hold(t, listsLock)
		requireAptFailed(t, h.UpdatePackageLists(ctx), "Could not get lock "+listsLock)
		release()

		// An install and a query whose caller gave up do not start.
		canceled, cancel := context.WithCancel(ctx)
		cancel()

		require.ErrorIs(t, h.InstallPackages(canceled, []string{"tree"}), context.Canceled)
		assertPackages(t, h, tree)

		_, err = h.Packages(canceled, []string{"tree"})
		require.ErrorIs(t, err, context.Canceled)

		require.NoError(t, h.InstallPackages(ctx, []string{"tree"}))
		assertPackages(t, h, Package{Name: "tree", Installed: true})
	})
}

func TestFake_Apt_Lists(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	f.AddMirrorPackage("tree")

	// apt knows what its lists held when it fetched them last.
	err := f.InstallPackages(ctx, []string{"tree"})
	requireNoPackage(t, err, "tree")

	require.NoError(t, f.UpdatePackageLists(ctx))

	f.AddMirrorPackage("jq")
	requireNoPackage(t, f.InstallPackages(ctx, []string{"jq"}), "jq")

	require.NoError(t, f.InstallPackages(ctx, []string{"tree"}))
	assertPackages(t, f, Package{Name: "tree", Installed: true})

	// An installed package is known without lists, as dpkg knows it.
	f.PutPackage("bash", false)
	require.NoError(t, f.MarkPackagesAuto(ctx, []string{"bash"}))
	assertPackages(t, f, Package{Name: "bash", Installed: true, Auto: true})

	f.RemovePackage("bash")
	assertPackages(t, f, Package{Name: "bash"})

	assert.NoError(t, f.UpdatePackageLists(ctx))

	canceled, cancel := context.WithCancel(ctx)
	cancel()

	assert.ErrorIs(t, f.UpdatePackageLists(canceled), context.Canceled)
	assert.ErrorIs(t, f.MarkPackagesAuto(canceled, []string{"tree"}), context.Canceled)

	got, err := f.Packages(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestFake_Apt_KeepsMark(t *testing.T) {
	f := NewFake()
	ctx := t.Context()

	f.AddMirrorPackage("jq", "libjq1")
	f.AddMirrorPackage("libjq1")
	require.NoError(t, f.UpdatePackageLists(ctx))

	// A dependency that is installed by hand stays so.
	f.PutPackage("libjq1", false)
	require.NoError(t, f.InstallPackages(ctx, []string{"jq"}))
	assertPackages(t, f, Package{Name: "jq", Installed: true}, Package{Name: "libjq1", Installed: true})
}

func TestParseInstalled(t *testing.T) {
	output := strings.Join([]string{
		"jq\tamd64\tinstalled",
		"tree\tamd64\tconfig-files",
		"nano\tamd64\tnot-installed",
		"libfoo\tamd64\thalf-configured",
		"libbar\tamd64\tunpacked",
		"libicu72\tamd64\ttriggers-pending",
		"libc-bin\tamd64\ttriggers-awaited",
		"ca-certificates\tall\tinstalled",
		// One line per architecture. A package of another one is not the
		// one apt installs for the name alone.
		"libonig5\ti386\tinstalled",
		"libmulti\tamd64\tinstalled",
		"libmulti\ti386\tconfig-files",
		"libgone\tamd64\tconfig-files",
		"libgone\ti386\tinstalled",
		"",
	}, "\n")

	assert.Equal(t, map[string]bool{
		"jq":              true,
		"libicu72":        true,
		"libc-bin":        true,
		"ca-certificates": true,
		"libmulti":        true,
	}, parseInstalled(output, "amd64"))
}

// aptStates is extended_states as apt writes it.
const aptStates = `Package: tzdata
Architecture: amd64
Auto-Installed: 1

Package: libonig5
Architecture: i386
Auto-Installed: 1

Package: libjq1
Architecture: amd64
Auto-Installed: 1

Package: libold
Architecture: amd64
Auto-Installed: 1

Package: tree
Architecture: amd64
Auto-Installed: 0
`

func TestParseAuto(t *testing.T) {
	assert.Equal(t, map[string]bool{"tzdata": true, "libjq1": true, "libold": true}, parseAuto(aptStates, "amd64"))
	assert.Equal(t, map[string]bool{"libonig5": true}, parseAuto(aptStates, "i386"))
	assert.Empty(t, parseAuto("", "amd64"))
}

// aptTools puts dpkg, dpkg-query, apt-get and apt-cache of the test's own
// first in PATH. Each one logs its arguments and its locale to calls, prints
// <tool>.out and <tool>.err from dir, and exits with <tool>.exit. A tool
// whose <tool>.fails holds a number fails that many times and then exits 0.
func aptTools(t *testing.T) (dir string, calls func() []string) {
	t.Helper()

	dir = t.TempDir()

	script := `#!/bin/sh
tool=$(basename "$0")
dir=` + dir + `
{
	printf '%s' "$tool"
	for arg in "$@"; do printf ' %s' "$arg"; done
	printf ' LC_ALL=%s DEBIAN_FRONTEND=%s APT_LISTCHANGES_FRONTEND=%s\n' "$LC_ALL" "$DEBIAN_FRONTEND" "$APT_LISTCHANGES_FRONTEND"
} >> "$dir/calls"
[ -e "$dir/$tool.sleep" ] && sleep "$(cat "$dir/$tool.sleep")" && touch "$dir/$tool.done"
[ -e "$dir/$tool.out" ] && cat "$dir/$tool.out"
if [ -e "$dir/$tool.fails" ]; then
	n=$(cat "$dir/$tool.fails")
	[ "$n" -eq 0 ] && exit 0
	echo $((n - 1)) > "$dir/$tool.fails"
fi
[ -e "$dir/$tool.err" ] && cat "$dir/$tool.err" >&2
exit "$(cat "$dir/$tool.exit" 2>/dev/null || echo 0)"
`
	for _, tool := range []string{"dpkg", "dpkg-query", "apt-get", "apt-cache"} {
		//nolint:gosec // G306: a program has to be executable.
		require.NoError(t, os.WriteFile(filepath.Join(dir, tool), []byte(script), 0o700))
	}

	t.Setenv("PATH", dir+":/usr/bin:/bin")

	return dir, func() []string {
		data, err := os.ReadFile(filepath.Join(dir, "calls"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		require.NoError(t, err)

		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
}

// testLocal is a Local that reads apt's marks from states in dir.
func testLocal(t *testing.T, dir, states string) *Local {
	t.Helper()

	l := NewLocal()
	l.aptStates = filepath.Join(dir, "extended_states")

	require.NoError(t, os.WriteFile(l.aptStates, []byte(states), 0o600))

	return l
}

// answer makes a tool print out and err and exit with code.
func answer(t *testing.T, dir, tool, out, err string, code int) {
	t.Helper()

	require.NoError(t, os.WriteFile(filepath.Join(dir, tool+".out"), []byte(out), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, tool+".err"), []byte(err), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, tool+".exit"), []byte(strconv.Itoa(code)), 0o600))
}

func TestLocal_Packages(t *testing.T) {
	dir, calls := aptTools(t)

	answer(t, dir, "dpkg", "amd64\n", "", 0)
	answer(t, dir, "dpkg-query", "jq\tamd64\tinstalled\nlibjq1\tamd64\tinstalled\ntzdata\tall\tinstalled\nlibonig5\ti386\tinstalled\n"+
		"libold\tamd64\tconfig-files\ntree\tamd64\tinstalled\n", "dpkg-query: no packages found matching brrito-no-such\n", 1)

	got, err := testLocal(t, dir, aptStates).Packages(t.Context(), []string{"jq", "libjq1", "tzdata", "libonig5", "libold", "tree", "brrito-no-such"})
	require.NoError(t, err)

	// libonig5 is there for i386 alone. libold keeps the mark of an install
	// that dpkg took away behind apt's back, and is no package installed for
	// another's sake.
	assert.Equal(t, []Package{
		{Name: "jq", Installed: true},
		{Name: "libjq1", Installed: true, Auto: true},
		{Name: "tzdata", Installed: true, Auto: true},
		{Name: "libonig5"},
		{Name: "libold"},
		{Name: "tree", Installed: true},
		{Name: "brrito-no-such"},
	}, got)

	assert.Equal(t, []string{
		"dpkg --print-architecture LC_ALL=C DEBIAN_FRONTEND=noninteractive APT_LISTCHANGES_FRONTEND=none",
		`dpkg-query --show --showformat=${Package}\t${Architecture}\t${db:Status-Status}\n -- jq libjq1 tzdata libonig5 libold tree brrito-no-such LC_ALL=C DEBIAN_FRONTEND=noninteractive APT_LISTCHANGES_FRONTEND=none`,
	}, calls())
}

// A machine on which apt never marked a package has no extended_states.
func TestLocal_Packages_NoStates(t *testing.T) {
	dir, _ := aptTools(t)

	answer(t, dir, "dpkg", "amd64\n", "", 0)
	answer(t, dir, "dpkg-query", "jq\tamd64\tinstalled\n", "", 0)

	l := NewLocal()
	l.aptStates = filepath.Join(dir, "extended_states")

	got, err := l.Packages(t.Context(), []string{"jq"})
	require.NoError(t, err)
	assert.Equal(t, []Package{{Name: "jq", Installed: true}}, got)
}

func TestLocal_Packages_Errors(t *testing.T) {
	tests := []struct {
		name    string
		fail    func(t *testing.T, dir string, l *Local)
		wantErr string
	}{
		{
			name:    "dpkg_fails",
			fail:    func(t *testing.T, dir string, _ *Local) { t.Helper(); answer(t, dir, "dpkg", "", "broken\n", 2) },
			wantErr: "broken",
		},
		{
			name:    "dpkg_query_fails",
			fail:    func(t *testing.T, dir string, _ *Local) { t.Helper(); answer(t, dir, "dpkg-query", "", "broken\n", 2) },
			wantErr: "broken",
		},
		{
			// It fails to start, which is no exit code at all.
			name: "dpkg_query_does_not_run",
			fail: func(t *testing.T, dir string, _ *Local) {
				t.Helper()
				//nolint:gosec // G306: a program has to be executable.
				require.NoError(t, os.WriteFile(filepath.Join(dir, "dpkg-query"), []byte("#!/brrito/no/such/shell\n"), 0o700))
			},
			wantErr: "could not run command: dpkg-query",
		},
		{
			name: "states_unreadable",
			fail: func(t *testing.T, dir string, l *Local) {
				t.Helper()
				l.aptStates = dir
			},
			wantErr: "is a directory",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, _ := aptTools(t)
			answer(t, dir, "dpkg", "amd64\n", "", 0)
			answer(t, dir, "dpkg-query", "jq\tamd64\tinstalled\n", "", 0)

			l := testLocal(t, dir, aptStates)
			tt.fail(t, dir, l)

			_, err := l.Packages(t.Context(), []string{"jq"})
			require.ErrorContains(t, err, "could not read packages: jq")
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestLocal_Packages_None(t *testing.T) {
	_, calls := aptTools(t)

	got, err := NewLocal().Packages(t.Context(), nil)
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Empty(t, calls())
}

// TestLocal_AptGet pins the apt commands Local runs. What apt makes of them
// is for the conformance suite to show on a real machine.
func TestLocal_AptGet(t *testing.T) {
	const (
		prefix = "apt-get -q -o DPkg::Lock::Timeout=600 -o APT::Cmd::Pattern-Only=true "
		env    = " LC_ALL=C DEBIAN_FRONTEND=noninteractive APT_LISTCHANGES_FRONTEND=none"
	)

	tests := []struct {
		name    string
		call    func(ctx context.Context, l *Local) error
		want    []string
		wantErr string
	}{
		{
			name:    "update",
			call:    func(ctx context.Context, l *Local) error { return l.UpdatePackageLists(ctx) },
			want:    []string{prefix + "update"},
			wantErr: "could not update package lists",
		},
		{
			name: "install",
			call: func(ctx context.Context, l *Local) error { return l.InstallPackages(ctx, []string{"jq", "tree"}) },
			want: []string{
				"apt-cache -o APT::Cmd::Pattern-Only=true show --no-all-versions -- jq tree",
				prefix + "--yes --no-install-recommends --no-remove --no-upgrade " +
					"-o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold install -- jq tree",
			},
			wantErr: "could not install packages: jq, tree",
		},
		{
			name:    "mark_auto",
			call:    func(ctx context.Context, l *Local) error { return l.MarkPackagesAuto(ctx, []string{"jq", "tree"}) },
			want:    []string{prefix + "markauto -- jq tree"},
			wantErr: "could not mark packages as automatically installed: jq, tree",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, calls := aptTools(t)
			answer(t, dir, "apt-cache", aptCacheShow, "", 0)

			require.NoError(t, tt.call(t.Context(), NewLocal()))

			want := make([]string, 0, len(tt.want))
			for _, call := range tt.want {
				want = append(want, call+env)
			}

			assert.Equal(t, want, calls())

			answer(t, dir, "apt-get", "", "E: broken\n", 100)

			err := tt.call(t.Context(), NewLocal())
			requireAptFailed(t, err, "E: broken")
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// aptCacheShow is apt-cache show for jq and tree, as it prints them.
const aptCacheShow = `Package: jq
Version: 1.7.1-3build1
Description-en: lightweight and flexible command-line JSON processor
 jq is like sed for JSON data.

Package: tree
Version: 2.1.1-2
Description-en: displays an indented directory tree, in color
 Tree is a recursive directory listing program.

`

// An install refuses a name apt has no package of before apt-get runs.
func TestLocal_InstallPackages_Names(t *testing.T) {
	tests := []struct {
		name    string
		names   []string
		stdout  string
		stderr  string
		code    int
		wantErr string
	}{
		{
			// apt-cache prints nothing for a name only others provide.
			name:    "virtual",
			names:   []string{"jq", "libcurl4"},
			stdout:  "Package: jq\nVersion: 1.7.1-3build1\n\n",
			wantErr: "apt has no package named libcurl4,",
		},
		{
			// A description's line is no field.
			name:    "description",
			names:   []string{"jq", "tree"},
			stdout:  "Package: jq\nDescription-en: jq\n Package: tree\n\n",
			wantErr: "apt has no package named tree,",
		},
		{
			name:    "none",
			names:   []string{"tree+", "brrito-no-such"},
			stderr:  "N: Unable to locate package tree+\nE: No packages found\n",
			code:    100,
			wantErr: "apt has no package named tree+, brrito-no-such,",
		},
		{
			name:    "apt_cache_fails",
			names:   []string{"jq"},
			stderr:  "E: The package cache file is corrupted\n",
			code:    100,
			wantErr: "could not look up packages: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, calls := aptTools(t)
			answer(t, dir, "apt-cache", tt.stdout, tt.stderr, tt.code)

			err := NewLocal().InstallPackages(t.Context(), tt.names)
			require.ErrorContains(t, err, "could not install packages: "+strings.Join(tt.names, ", "))
			assert.ErrorContains(t, err, tt.wantErr)
			assert.Len(t, calls(), 1, "apt-get ran")
		})
	}
}

// An install whose caller gave up does not start.
func TestLocal_InstallPackages_Canceled(t *testing.T) {
	_, calls := aptTools(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, NewLocal().InstallPackages(ctx, []string{"jq"}), context.Canceled)
	assert.Empty(t, calls())
}

func TestLocal_InstallPackages_RunsToItsEnd(t *testing.T) {
	dir, _ := aptTools(t)
	answer(t, dir, "apt-cache", aptCacheShow, "", 0)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "apt-get.sleep"), []byte("0.5"), 0o600))

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	require.NoError(t, NewLocal().InstallPackages(ctx, []string{"jq"}))
	assert.FileExists(t, filepath.Join(dir, "apt-get.done"))
}

// TestLocal_Lock covers the locks apt does not wait for: the lists' for an
// update, and the archives' for an install.
func TestLocal_Lock(t *testing.T) {
	calls := []struct {
		name   string
		locked string
		call   func(ctx context.Context, l *Local) error
	}{
		{
			name:   "update",
			locked: "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 1203 (apt-get)\n",
			call:   func(ctx context.Context, l *Local) error { return l.UpdatePackageLists(ctx) },
		},
		{
			name:   "install",
			locked: "E: Could not get lock /var/cache/apt/archives/lock. It is held by process 1203 (apt-get)\n",
			call:   func(ctx context.Context, l *Local) error { return l.InstallPackages(ctx, []string{"jq"}) },
		},
	}

	tests := []struct {
		name    string
		fails   int
		other   bool
		wait    time.Duration
		wantErr string
		// wantCalls is the number of tries, or the least of them when
		// atLeast is set: when the wait ends depends on the machine.
		wantCalls int
		atLeast   bool
	}{
		{
			name:      "lock_given_back",
			fails:     2,
			wait:      time.Minute,
			wantCalls: 3,
		},
		{
			name:      "lock_held_past_the_wait",
			fails:     1000,
			wait:      300 * time.Millisecond,
			wantErr:   "Could not get lock",
			wantCalls: 2,
			atLeast:   true,
		},
		{
			// Only the lock is worth another try.
			name:      "other_error",
			fails:     1000,
			other:     true,
			wait:      time.Minute,
			wantErr:   "does not have a Release file",
			wantCalls: 1,
		},
	}
	for _, c := range calls {
		for _, tt := range tests {
			t.Run(c.name+"/"+tt.name, func(t *testing.T) {
				dir, calls := aptTools(t)
				answer(t, dir, "apt-cache", aptCacheShow, "", 0)

				stderr := c.locked
				if tt.other {
					stderr = "E: The repository 'http://example.com stable Release' does not have a Release file.\n"
				}

				answer(t, dir, "apt-get", "", stderr, 100)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "apt-get.fails"), []byte(strconv.Itoa(tt.fails)), 0o600))

				l := &Local{aptLockWait: tt.wait, aptRetry: 50 * time.Millisecond}

				err := c.call(t.Context(), l)
				if tt.wantErr == "" {
					assert.NoError(t, err)
				} else {
					assert.ErrorContains(t, err, tt.wantErr)
				}

				var tries []string

				for _, call := range calls() {
					if strings.HasPrefix(call, "apt-get ") {
						tries = append(tries, call)
					}
				}

				if tt.atLeast {
					assert.GreaterOrEqual(t, len(tries), tt.wantCalls)
				} else {
					assert.Len(t, tries, tt.wantCalls)
				}
			})
		}
	}
}

// Each try waits for dpkg's lock only as long as is left of the wait, and
// never less than not at all.
func TestLocal_AptGet_Wait(t *testing.T) {
	l := NewLocal()

	assert.Contains(t, l.aptGet(90*time.Second, "update").Args, "DPkg::Lock::Timeout=90")
	assert.Contains(t, l.aptGet(1400*time.Millisecond, "update").Args, "DPkg::Lock::Timeout=1")
	assert.Contains(t, l.aptGet(-3*time.Second, "update").Args, "DPkg::Lock::Timeout=0")
}

// A caller that gives up while brrito waits to try again ends the wait.
func TestLocal_Lock_Canceled(t *testing.T) {
	calls := map[string]func(ctx context.Context, l *Local) error{
		"update":  func(ctx context.Context, l *Local) error { return l.UpdatePackageLists(ctx) },
		"install": func(ctx context.Context, l *Local) error { return l.InstallPackages(ctx, []string{"jq"}) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			dir, calls := aptTools(t)
			answer(t, dir, "apt-cache", aptCacheShow, "", 0)
			answer(t, dir, "apt-get", "", "E: Could not get lock /var/lib/apt/lists/lock.\n", 100)

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()

			l := &Local{aptLockWait: time.Minute, aptRetry: time.Minute}

			start := time.Now()
			err := call(ctx, l)

			assert.ErrorIs(t, err, context.DeadlineExceeded)
			assert.Less(t, time.Since(start), 10*time.Second)
			assert.Len(t, slices.DeleteFunc(calls(), func(call string) bool { return !strings.HasPrefix(call, "apt-get ") }), 1)
		})
	}
}
