package host

import (
	"context"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// envIsolatedConformance runs the suite of RunIsolated against Local as
// well, as root on a machine with systemd. It starts transient units named
// brrito-conformance-build.service. The e2e runs it in every distro it
// launches.
const envIsolatedConformance = "BRRITO_TEST_SYSTEMD"

// envNotIsolatedAllowed lets TestLocal_RunIsolated_Sandbox pass on a
// machine where systemd cannot isolate a unit, as long as the run refuses.
// The e2e sets it in a system container that may not nest, where that is
// up to the release.
const envNotIsolatedAllowed = "BRRITO_TEST_SYSTEMD_REFUSE"

const (
	testBuildUnit      = "brrito-conformance-build.service"
	testBuildContainer = "brrito-conformance-build"
	testShell          = "/bin/sh"
)

// isolatedMachine is the part of a host a build on the host needs.
type isolatedMachine interface {
	RunIsolated(ctx context.Context, run IsolatedRun) error

	Stat(name string) (FileInfo, error)
	Lstat(name string) (FileInfo, error)
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Chmod(name string, perm fs.FileMode) error
	Chown(name string, uid, gid int) error
	Symlink(target, name string) error
}

var (
	_ isolatedMachine = (*Local)(nil)
	_ isolatedMachine = (*Fake)(nil)
)

// script is a command of the suite: the shell script Local runs, and what
// the fake's command does in its place.
type script struct {
	sh   string
	fake FakeCommand
}

// conformIsolated runs fn against a Fake with a shell, and against Local
// when asked to. root is a directory every user can pass through, as a
// build's work directory needs.
func conformIsolated(t *testing.T, fn func(t *testing.T, h isolatedMachine, root string, play func(s script) []string)) {
	t.Helper()

	t.Run("fake", func(t *testing.T) {
		const root = "/var/cache/brrito"

		f := NewFake()
		require.NoError(t, f.MkdirAll("/bin", 0o755))
		require.NoError(t, f.WriteFile(testShell, nil, 0o755))
		require.NoError(t, f.MkdirAll(root, 0o755))

		fn(t, f, root, func(s script) []string {
			f.OnIsolated(s.fake)

			return []string{testShell, "-c", s.sh}
		})
	})

	t.Run("local", func(t *testing.T) {
		if os.Getenv(envIsolatedConformance) != "1" {
			t.Skipf("set %s=1 to run transient units on this machine, as root", envIsolatedConformance)
		}

		fn(t, NewLocal(), unitDir(t), func(s script) []string {
			return []string{testShell, "-c", s.sh}
		})
	})
}

// unitDir is a temporary directory a unit of its own sees, which none in
// /tmp is, and that other users pass through, which t.TempDir is not. It
// is in /var/cache, as a build's is.
func unitDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("/var/cache", "brrito-conformance-")
	require.NoError(t, err)

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	require.NoError(t, os.Chmod(dir, 0o755))

	return dir
}

// searchableTempDir is a temporary directory that every directory above
// lets other users through, for the tests whose systemd is a script and
// sees /tmp.
func searchableTempDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	for parent := dir; parent != os.TempDir(); parent = filepath.Dir(parent) {
		require.NoError(t, os.Chmod(parent, 0o755))
	}

	return dir
}

func TestConformance_Isolated(t *testing.T) {
	const literal = `a$$b ${HOME} $ \ \\ \n %n %% ; "q" 's'`

	conformIsolated(t, func(t *testing.T, h isolatedMachine, root string, play func(s script) []string) {
		dir := filepath.Join(root, "work")
		log := filepath.Join(root, "build.log")

		require.NoError(t, h.MkdirAll(filepath.Join(dir, "src"), 0o755))
		require.NoError(t, h.WriteFile(filepath.Join(dir, "src", "a"), []byte("one\n"), 0o644))
		// A file of another user's is root's too once the run ends.
		require.NoError(t, h.Chown(filepath.Join(dir, "src", "a"), 1000, 1000))
		require.NoError(t, h.WriteFile(log, []byte("before\n"), 0o644))

		build := script{
			sh: `echo out; echo err >&2; echo two >> src/a; mkdir out; echo built > out/file; ln -s /etc/hostname out/link; chmod 0777 out; chmod 0666 out/file; echo "$GREETING"; printf '%s\n' "$@"`,
			fake: func(context.Context, []string) (string, int) {
				data, err := h.ReadFile(filepath.Join(dir, "src", "a"))
				require.NoError(t, err)
				require.NoError(t, h.WriteFile(filepath.Join(dir, "src", "a"), append(data, "two\n"...), 0o644))
				require.NoError(t, h.Mkdir(filepath.Join(dir, "out"), 0o755))
				require.NoError(t, h.WriteFile(filepath.Join(dir, "out", "file"), []byte("built\n"), 0o644))
				require.NoError(t, h.Symlink("/etc/hostname", filepath.Join(dir, "out", "link")))
				require.NoError(t, h.Chmod(filepath.Join(dir, "out"), 0o777))
				require.NoError(t, h.Chmod(filepath.Join(dir, "out", "file"), 0o666))

				return "out\nerr\nhello world\n" + literal + "\n$HOME\n", 0
			},
		}

		run := IsolatedRun{
			Unit: testBuildUnit,
			// The arguments reach the script as they are, what systemd reads
			// in a unit's command line included.
			Command: append(play(build), "sh", literal, "$HOME"),
			Env:     []string{"GREETING=hello world"},
			Dir:     dir,
			Log:     log,
		}
		require.NoError(t, h.RunIsolated(t.Context(), run))

		// The output is appended to what the log held.
		data, err := h.ReadFile(log)
		require.NoError(t, err)
		assert.Equal(t, "before\nout\nerr\nhello world\n"+literal+"\n$HOME\n", string(data))

		data, err = h.ReadFile(filepath.Join(dir, "src", "a"))
		require.NoError(t, err)
		assert.Equal(t, "one\ntwo\n", string(data))

		data, err = h.ReadFile(filepath.Join(dir, "out", "file"))
		require.NoError(t, err)
		assert.Equal(t, "built\n", string(data))

		for _, name := range []string{"", "src", "src/a", "out", "out/file", "out/link"} {
			info, err := h.Lstat(filepath.Join(dir, name))
			require.NoError(t, err)
			assert.Equal(t, 0, info.UID, "owner of %s", name)
			assert.Equal(t, 0, info.GID, "group of %s", name)
		}

		// What the command left for others to write is theirs no more.
		info, err := h.Stat(filepath.Join(dir, "out"))
		require.NoError(t, err)
		assert.Equal(t, fs.ModeDir|0o755, info.Mode)

		info, err = h.Stat(filepath.Join(dir, "out", "file"))
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o644), info.Mode)

		// A second run of the same unit runs anew.
		again := script{sh: "echo again", fake: func(context.Context, []string) (string, int) { return "again\n", 0 }}
		run.Command = play(again)
		require.NoError(t, h.RunIsolated(t.Context(), run))

		data, err = h.ReadFile(log)
		require.NoError(t, err)
		assert.Equal(t, "before\nout\nerr\nhello world\n"+literal+"\n$HOME\nagain\n", string(data))
	})
}

func TestConformance_Isolated_Exit(t *testing.T) {
	conformIsolated(t, func(t *testing.T, h isolatedMachine, root string, play func(s script) []string) {
		dir := filepath.Join(root, "work")
		log := filepath.Join(root, "build.log")

		require.NoError(t, h.Mkdir(dir, 0o755))

		failing := script{
			sh: "echo failing; touch made; exit 3",
			fake: func(context.Context, []string) (string, int) {
				require.NoError(t, h.WriteFile(filepath.Join(dir, "made"), nil, 0o644))

				return "failing\n", 3
			},
		}

		err := h.RunIsolated(t.Context(), IsolatedRun{Unit: testBuildUnit, Command: play(failing), Dir: dir, Log: log})

		var exitErr *ExitError

		require.ErrorAs(t, err, &exitErr)
		assert.Equal(t, 3, exitErr.Result.ExitCode)
		assert.ErrorContains(t, err, "its output is in "+log)

		// The log was made, and the tree is root's after a failure too.
		data, err := h.ReadFile(log)
		require.NoError(t, err)
		assert.Equal(t, "failing\n", string(data))

		info, err := h.Stat(log)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o644), info.Mode)

		info, err = h.Stat(filepath.Join(dir, "made"))
		require.NoError(t, err)
		assert.Equal(t, 0, info.UID)

		// A failed unit is not left in the way of the next run.
		ok := script{sh: "true", fake: func(context.Context, []string) (string, int) { return "", 0 }}
		require.NoError(t, h.RunIsolated(t.Context(), IsolatedRun{Unit: testBuildUnit, Command: play(ok), Dir: dir, Log: log}))
	})
}

// A run that ctx ends stops its unit, and hands the tree back.
func TestConformance_Isolated_Canceled(t *testing.T) {
	tests := []struct {
		name string
		ctx  func(t *testing.T) context.Context
		want error
	}{
		{
			name: "canceled",
			ctx: func(t *testing.T) context.Context {
				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(2*time.Second, cancel)

				return ctx
			},
			want: context.Canceled,
		},
		{
			name: "deadline",
			ctx: func(t *testing.T) context.Context {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				t.Cleanup(cancel)

				return ctx
			},
			want: context.DeadlineExceeded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conformIsolated(t, func(t *testing.T, h isolatedMachine, root string, play func(s script) []string) {
				dir := filepath.Join(root, "work")
				log := filepath.Join(root, "build.log")

				require.NoError(t, h.Mkdir(dir, 0o755))

				hang := script{
					sh: "touch started; echo started; sleep 300",
					fake: func(ctx context.Context, _ []string) (string, int) {
						require.NoError(t, h.WriteFile(filepath.Join(dir, "started"), nil, 0o644))
						<-ctx.Done()

						return "started\n", 143
					},
				}

				start := time.Now()
				err := h.RunIsolated(tt.ctx(t), IsolatedRun{Unit: testBuildUnit, Command: play(hang), Dir: dir, Log: log})
				require.ErrorIs(t, err, tt.want)
				assert.Less(t, time.Since(start), time.Minute)

				data, err := h.ReadFile(log)
				require.NoError(t, err)
				assert.Equal(t, "started\n", string(data))

				info, err := h.Stat(filepath.Join(dir, "started"))
				require.NoError(t, err)
				assert.Equal(t, 0, info.UID)

				if l, ok := h.(*Local); ok {
					assertUnitGone(t, l, testBuildUnit)
				}
			})
		})
	}
}

func TestConformance_Isolated_Refused(t *testing.T) {
	conformIsolated(t, func(t *testing.T, h isolatedMachine, root string, play func(s script) []string) {
		dir := filepath.Join(root, "work")
		log := filepath.Join(root, "build.log")

		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.Symlink(dir, filepath.Join(root, "link")))
		require.NoError(t, h.Mkdir(filepath.Join(root, "private"), 0o700))
		require.NoError(t, h.Mkdir(filepath.Join(root, "private", "work"), 0o755))

		never := script{
			sh: "touch ran",
			fake: func(context.Context, []string) (string, int) {
				t.Error("the command ran")

				return "", 0
			},
		}
		command := play(never)

		tests := []struct {
			name string
			run  func(run *IsolatedRun)
			want error
		}{
			{name: "dir_missing", run: func(run *IsolatedRun) { run.Dir = filepath.Join(root, "missing") }, want: fs.ErrNotExist},
			{name: "dir_symlink", run: func(run *IsolatedRun) { run.Dir = filepath.Join(root, "link") }, want: syscall.ENOTDIR},
			{name: "dir_hidden", run: func(run *IsolatedRun) { run.Dir = filepath.Join(root, "private", "work") }, want: fs.ErrPermission},
			{name: "program_missing", run: func(run *IsolatedRun) { run.Command = []string{"/nonexistent/sh"} }, want: fs.ErrNotExist},
			{name: "program_dir", run: func(run *IsolatedRun) { run.Command = []string{"/bin"} }, want: fs.ErrPermission},
			{name: "log_dir_missing", run: func(run *IsolatedRun) { run.Log = filepath.Join(root, "missing", "build.log") }, want: fs.ErrNotExist},
			{name: "log_dir", run: func(run *IsolatedRun) { run.Log = filepath.Join(root, "private") }, want: ErrNotFile},
			{name: "dir_root", run: func(run *IsolatedRun) { run.Dir = "/" }},
			{name: "dir_relative", run: func(run *IsolatedRun) { run.Dir = "work" }},
			{name: "dir_unclean", run: func(run *IsolatedRun) { run.Dir = dir + "/" }},
			{name: "dir_space", run: func(run *IsolatedRun) { run.Dir = dir + " x" }},
			{name: "dir_percent", run: func(run *IsolatedRun) { run.Dir = dir + "%n" }},
			{name: "log_dollar", run: func(run *IsolatedRun) { run.Log = log + "$HOME" }},
			{name: "unit_name", run: func(run *IsolatedRun) { run.Unit = "brrito build.service" }},
			{name: "unit_type", run: func(run *IsolatedRun) { run.Unit = "brrito-build.socket" }},
			{name: "unit_not_brrito", run: func(run *IsolatedRun) { run.Unit = "nginx.service" }},
			{name: "log_in_dir", run: func(run *IsolatedRun) { run.Log = filepath.Join(dir, "build.log") }},
			{name: "no_command", run: func(run *IsolatedRun) { run.Command = nil }},
			{name: "program_relative", run: func(run *IsolatedRun) { run.Command = []string{"sh"} }},
			{name: "env_no_value", run: func(run *IsolatedRun) { run.Env = []string{"HOME"} }},
			{name: "env_name", run: func(run *IsolatedRun) { run.Env = []string{"A-B=1"} }},
			{name: "env_line_break", run: func(run *IsolatedRun) { run.Env = []string{"A=1\n2"} }},
			{name: "dir_tmp", run: func(run *IsolatedRun) { run.Dir = "/tmp" }},
			{name: "dir_in_tmp", run: func(run *IsolatedRun) { run.Dir = "/var/tmp/work" }},
			{name: "dir_in_home", run: func(run *IsolatedRun) { run.Dir = "/home/ze0s/work" }},
			{name: "program_in_root", run: func(run *IsolatedRun) { run.Command = []string{"/root/build.sh"} }},
			{name: "program_dollar", run: func(run *IsolatedRun) { run.Command = []string{"/bin/s$h"} }},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				run := IsolatedRun{Unit: testBuildUnit, Command: command, Dir: dir, Log: log}
				tt.run(&run)

				err := h.RunIsolated(t.Context(), run)
				require.Error(t, err)

				if tt.want != nil {
					require.ErrorIs(t, err, tt.want)
				}

				_, err = h.Stat(filepath.Join(dir, "ran"))
				require.ErrorIs(t, err, fs.ErrNotExist)

				_, err = h.Stat(log)
				require.ErrorIs(t, err, fs.ErrNotExist)
			})
		}

		// A run whose ctx has ended starts nothing.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err := h.RunIsolated(ctx, IsolatedRun{Unit: testBuildUnit, Command: command, Dir: dir, Log: log})
		require.ErrorIs(t, err, context.Canceled)
	})
}

// assertUnitGone fails the test when systemd still holds the unit.
func assertUnitGone(t *testing.T, l *Local, unit string) {
	t.Helper()

	state, err := l.transientState(t.Context(), unit)
	require.NoError(t, err)
	assert.False(t, state.loaded, "unit %s is still loaded: %+v", unit, state)
}

// TestLocal_RunIsolated_Sandbox holds the unit to what the host builder
// promises: a user of its own, no network, nothing writable but the work
// directory.
func TestLocal_RunIsolated_Sandbox(t *testing.T) {
	if os.Getenv(envIsolatedConformance) != "1" {
		t.Skipf("set %s=1 to run transient units on this machine, as root", envIsolatedConformance)
	}

	l := NewLocal()
	root := unitDir(t)
	dir := filepath.Join(root, "work")
	log := filepath.Join(root, "build.log")

	require.NoError(t, os.Mkdir(dir, 0o755))

	sandbox := `
id -u > uid
tail -n +3 /proc/net/dev | cut -d: -f1 | tr -d ' ' > net
for path in /etc/brrito-escaped /usr/brrito-escaped ` + root + `/escaped; do
	touch "$path" 2>/dev/null && echo "$path" >> wrote
done
ls /root >/dev/null 2>&1 && echo /root >> read
echo "$HOME" > home
touch /tmp/private /var/tmp/private
ls -A /run > run
`

	err := l.RunIsolated(t.Context(), IsolatedRun{
		Unit:    testBuildUnit,
		Command: []string{testShell, "-c", sandbox},
		Dir:     dir,
		Log:     log,
	})
	if errors.Is(err, ErrNotIsolated) && os.Getenv(envNotIsolatedAllowed) == "1" {
		said, readErr := os.ReadFile(log)
		require.NoError(t, readErr)
		t.Logf("systemd could not isolate the unit here, and the run refused: %v: %s", err, said)
		assert.NoFileExists(t, filepath.Join(dir, "uid"))
		assertUnitGone(t, l, testBuildUnit)

		return
	}

	require.NoError(t, err)

	read := func(name string) string {
		t.Helper()

		data, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			return ""
		}

		require.NoError(t, err)

		return strings.TrimSpace(string(data))
	}

	assert.NotEqual(t, "0", read("uid"))
	assert.NotEmpty(t, read("uid"))
	assert.Equal(t, "lo", read("net"))
	assert.Empty(t, read("wrote"))
	assert.Empty(t, read("read"))
	assert.Empty(t, read("home"))

	// /run is the unit's own, with no socket of the machine's services in
	// it. systemd 249 and 252 leave a directory of their own there.
	for entry := range strings.SplitSeq(read("run"), "\n") {
		assert.Contains(t, []string{"brrito-conformance-build", "systemd"}, entry)
	}

	// The unit's /tmp and /var/tmp were its own.
	assert.NoFileExists(t, "/tmp/private")
	assert.NoFileExists(t, "/var/tmp/private")

	data, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Empty(t, string(data))

	assertUnitGone(t, l, testBuildUnit)
}

// A unit that systemd leaves without part of its sandbox, as it does in a
// system container that may not make a network namespace or mount over
// /run, runs nothing. The check of the sandbox keeps its own PATH, which a
// run's PATH with no readlink in it would otherwise pass.
func TestLocal_RunIsolated_NotIsolated(t *testing.T) {
	if os.Getenv(envIsolatedConformance) != "1" {
		t.Skipf("set %s=1 to run transient units on this machine, as root", envIsolatedConformance)
	}

	run := func(t *testing.T, l *Local) (string, string, error) {
		t.Helper()

		root := unitDir(t)
		dir := filepath.Join(root, "work")
		log := filepath.Join(root, "build.log")

		require.NoError(t, os.Mkdir(dir, 0o755))

		return dir, log, l.RunIsolated(t.Context(), IsolatedRun{
			Unit:    testBuildUnit,
			Command: []string{testShell, "-c", ": > ran"},
			Env:     []string{"PATH=/opt/brrito-none"},
			Dir:     dir,
			Log:     log,
		})
	}

	t.Run("whole", func(t *testing.T) {
		dir, _, err := run(t, NewLocal())
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(dir, "ran"))
	})

	for _, left := range []string{"PrivateNetwork=yes", "TemporaryFileSystem=/run:ro"} {
		t.Run(strings.Split(left, "=")[0], func(t *testing.T) {
			l := NewLocal()
			l.sandbox = slices.DeleteFunc(slices.Clone(sandbox), func(property string) bool { return property == left })

			dir, log, err := run(t, l)
			require.ErrorIs(t, err, ErrNotIsolated)
			assert.NotContains(t, err.Error(), "journalctl")
			assert.NoFileExists(t, filepath.Join(dir, "ran"))

			data, err := os.ReadFile(log)
			require.NoError(t, err)
			assert.Contains(t, string(data), "is not hidden")

			assertUnitGone(t, l, testBuildUnit)
		})
	}
}

// A unit left by a brrito that was killed is stopped by the next run of the
// same unit, and one that does not stop on SIGTERM is killed.
func TestLocal_RunIsolated_Leftover(t *testing.T) {
	if os.Getenv(envIsolatedConformance) != "1" {
		t.Skipf("set %s=1 to run transient units on this machine, as root", envIsolatedConformance)
	}

	l := NewLocal()
	root := unitDir(t)
	dir := filepath.Join(root, "work")
	log := filepath.Join(root, "build.log")

	require.NoError(t, os.Mkdir(dir, 0o755))

	// The leftover holds on through SIGTERM, as a build stuck in a child
	// can, and leaves a pid to look for. Its stop timeout is short, for the
	// test's sake: systemd waits for the one of the unit, and a unit
	// RunIsolated made has 30 seconds.
	const leftoverStop = 5 * time.Second

	// It goes to systemd-run as it is, where $$$$ is the shell's $$.
	leftover := `trap '' TERM; echo $$$$ > pid; sleep 300 & wait; sleep 300`

	_, err := l.Run(t.Context(), Command{Name: systemdRun, Args: []string{
		"--unit=" + testBuildUnit, "--quiet", "--property=DynamicUser=yes", "--property=WorkingDirectory=" + dir,
		"--property=TimeoutStopSec=" + strconv.Itoa(int(leftoverStop.Seconds())),
		"--property=ReadWritePaths=" + dir, "--property=ExecStartPre=+/bin/chmod 0777 " + dir,
		"--", testShell, "-c", leftover,
	}})
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = l.Run(context.WithoutCancel(t.Context()), Command{Name: "systemctl", Args: []string{"stop", testBuildUnit}})
	})

	// The shell makes the file before it writes to it.
	var pid []byte

	require.Eventually(t, func() bool {
		pid, _ = os.ReadFile(filepath.Join(dir, "pid"))

		return strings.TrimSpace(string(pid)) != ""
	}, 10*time.Second, 100*time.Millisecond)

	start := time.Now()
	require.NoError(t, l.RunIsolated(t.Context(), IsolatedRun{
		Unit:    testBuildUnit,
		Command: []string{testShell, "-c", "echo after"},
		Dir:     dir,
		Log:     log,
	}))

	// The stop waited for SIGKILL.
	assert.GreaterOrEqual(t, time.Since(start), leftoverStop)

	n, err := strconv.Atoi(strings.TrimSpace(string(pid)))
	require.NoError(t, err)

	_, err = os.Stat("/proc/" + strconv.Itoa(n))
	require.ErrorIs(t, err, fs.ErrNotExist)

	data, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, "after\n", string(data))

	assertUnitGone(t, l, testBuildUnit)
}

// TestLocal_RunIsolated_Commands pins what Local asks of systemd-run and
// systemctl, and what it makes of each state, with programs of the test's
// own as the only ones in PATH.
func TestLocal_RunIsolated_Commands(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	state := filepath.Join(bin, "state")

	// systemctl show prints the state file, and a stop turns a unit that
	// ran into one that is gone, as systemd does.
	systemctl := `#!/bin/sh
echo "systemctl $*" >> ` + calls + `
case "$1" in
show) cat ` + state + ` 2>/dev/null || echo LoadState=not-found ;;
stop|reset-failed) rm -f ` + state + ` ;;
esac
`
	systemdRun := `#!/bin/sh
echo "systemd-run $*" >> ` + calls + `
[ -e ` + state + `.next ] && mv ` + state + `.next ` + state + `
exit 0
`
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemctl"), []byte(systemctl), 0o755))
	//nolint:gosec // G306: as above.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemd-run"), []byte(systemdRun), 0o755))
	// The shell's own programs stay, after the test's.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	l := NewLocal()
	l.buildPoll = time.Millisecond
	// The test's systemd is a script, which sees /tmp, and the test is not
	// root to hand the tree to.
	l.hiddenPaths = nil
	l.buildOwner = os.Getuid()
	l.machineProcess = "/proc/self"

	root := searchableTempDir(t)
	dir := filepath.Join(root, "work")
	log := filepath.Join(root, "build.log")

	require.NoError(t, os.Mkdir(dir, 0o755))

	run := IsolatedRun{
		Unit:    "brrito-build.service",
		Command: []string{testShell, "-c", "make -j4 % $HOME"},
		Env:     []string{"HOME=" + dir, "MAKEFLAGS=-j4 V=1"},
		Dir:     dir,
		Log:     log,
	}

	ends := func(next string) {
		t.Helper()

		require.NoError(t, os.WriteFile(state+".next", []byte(next), 0o600))
		require.NoError(t, os.RemoveAll(calls))
	}

	called := func() []string {
		t.Helper()

		data, err := os.ReadFile(calls)
		require.NoError(t, err)

		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}

	const show = "systemctl show --property=LoadState,ActiveState,SubState,Result,ExecMainCode,ExecMainStatus,ExecStartPre brrito-build.service"

	network, err := os.Readlink("/proc/self/ns/net")
	require.NoError(t, err)
	mounts, err := os.Readlink("/proc/self/ns/mnt")
	require.NoError(t, err)

	ends("LoadState=loaded\nActiveState=active\nSubState=exited\nResult=success\nExecMainCode=1\nExecMainStatus=0\n")
	require.NoError(t, l.RunIsolated(t.Context(), run))
	assert.Equal(t, []string{
		// Nothing was left of an earlier run.
		show,
		"systemd-run --unit=brrito-build.service --quiet --description=brrito: sh --property=Type=exec " +
			"--property=DynamicUser=yes --property=PrivateNetwork=yes --property=ProtectSystem=strict --property=ProtectHome=yes " +
			"--property=TemporaryFileSystem=/run:ro " +
			"--property=ReadWritePaths=" + dir + " --property=WorkingDirectory=" + dir + " --property=RuntimeDirectory=brrito-build " +
			"--property=ExecStartPre=/bin/sh -c '" + isolationScript + "' brrito-isolation " + network + " " + mounts + " brrito-build " +
			"--property=ExecStartPre=+/bin/chown -R --reference=/run/brrito-build " + dir + " " +
			"--property=ExecStopPost=+/bin/chown -R 0:0 " + dir + " --property=RemainAfterExit=yes --property=TimeoutStopSec=30 " +
			"--property=StandardInput=null --property=StandardOutput=append:" + log + " " +
			"--setenv=HOME=" + dir + " --setenv=MAKEFLAGS=-j4 V=1 -- " + testShell + " -c make -j4 % $$HOME",
		show,
		// The stop that hands the tree back to root.
		show,
		"systemctl stop brrito-build.service",
		show,
	}, called())

	// A deadline on ctx is the unit's too, rounded up.
	ends("LoadState=loaded\nActiveState=active\nSubState=exited\n")

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Minute)
	defer cancel()

	require.NoError(t, l.RunIsolated(ctx, run))
	assert.Contains(t, called()[1], " --property=RuntimeMaxSec=5400 --setenv=")

	// A command that exited non-zero.
	ends("LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainCode=1\nExecMainStatus=2\n")

	err = l.RunIsolated(t.Context(), run)

	var exitErr *ExitError

	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 2, exitErr.Result.ExitCode)
	assert.Equal(t, "command of unit brrito-build.service failed, its output is in "+log+": command '"+testShell+" -c make -j4 % $HOME' exited 2", err.Error())
	assert.Equal(t, []string{show, called()[1], show, show, "systemctl reset-failed brrito-build.service"}, called())

	// One a signal ended.
	ends("LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=oom-kill\nExecMainCode=2\nExecMainStatus=9\n")

	err = l.RunIsolated(t.Context(), run)
	require.ErrorIs(t, err, ErrKilled)
	assert.ErrorContains(t, err, "ended by signal 9 with result oom-kill")

	// One that never ran, because the chown before it failed.
	ends("LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainCode=0\nExecMainStatus=0\n")

	err = l.RunIsolated(t.Context(), run)
	require.ErrorContains(t, err, "unit brrito-build.service failed with result exit-code before its command ran")

	// One whose check found no sandbox, which systemd lists before the
	// chown.
	ends("LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainCode=0\nExecMainStatus=0\n" +
		"ExecStartPre={ path=/bin/sh ; argv[]=/bin/sh -c [ ... ] brrito-isolation net:[1] mnt:[2] brrito-build ; ignore_errors=no ; " +
		"start_time=[n/a] ; stop_time=[n/a] ; pid=7 ; code=exited ; status=3 }\n" +
		"ExecStartPre={ path=/bin/chown ; argv[]=/bin/chown -R ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }\n")

	err = l.RunIsolated(t.Context(), run)
	require.ErrorIs(t, err, ErrNotIsolated)
	require.ErrorContains(t, err, "unit brrito-build.service was not given its sandbox, so its command did not run, "+log+" says which part it lacks")

	// One whose check could not run, which systemd says with its own code,
	// is not that either.
	ends("LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainCode=0\nExecMainStatus=0\n" +
		"ExecStartPre={ path=/bin/sh ; argv[]=/bin/sh -c [ ... ] brrito-isolation net:[1] mnt:[2] brrito-build ; ignore_errors=no ; " +
		"start_time=[n/a] ; stop_time=[n/a] ; pid=7 ; code=exited ; status=226 }\n")

	err = l.RunIsolated(t.Context(), run)
	require.NotErrorIs(t, err, ErrNotIsolated)
	require.ErrorContains(t, err, "before its command ran")

	// One whose check passed and whose chown failed is not that.
	ends("LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainCode=0\nExecMainStatus=0\n" +
		"ExecStartPre={ path=/bin/sh ; argv[]=/bin/sh -c [ ... ] brrito-isolation net:[1] mnt:[2] brrito-build ; ignore_errors=no ; " +
		"start_time=[n/a] ; stop_time=[n/a] ; pid=7 ; code=exited ; status=0 }\n" +
		"ExecStartPre={ path=/bin/chown ; argv[]=/bin/chown -R ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=8 ; code=exited ; status=1 }\n")

	err = l.RunIsolated(t.Context(), run)
	require.NotErrorIs(t, err, ErrNotIsolated)
	require.ErrorContains(t, err, "before its command ran")

	// One someone else stopped.
	ends("LoadState=not-found\nActiveState=inactive\n")

	err = l.RunIsolated(t.Context(), run)
	require.ErrorContains(t, err, "unit brrito-build.service was stopped before its command ended")

	// A unit of the name that is still there is stopped before the run.
	require.NoError(t, os.WriteFile(state, []byte("LoadState=loaded\nActiveState=active\nSubState=running\n"), 0o600))
	ends("LoadState=loaded\nActiveState=active\nSubState=exited\n")
	require.NoError(t, l.RunIsolated(t.Context(), run))
	assert.Equal(t, []string{show, "systemctl stop brrito-build.service", show}, called()[:3])

	// systemd-run that fails says why.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\necho 'Unknown assignment' >&2\nexit 1\n"), 0o755)) //nolint:gosec // G306: as above.

	err = l.RunIsolated(t.Context(), run)
	require.ErrorContains(t, err, "could not start unit brrito-build.service, journalctl --unit=brrito-build.service says why")
	require.ErrorContains(t, err, "Unknown assignment")

	// One that made the unit and could not start it gives the unit's state,
	// as --quiet leaves out what it says.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\nprintf 'LoadState=loaded\\nActiveState=failed\\nExecMainCode=1\\nExecMainStatus=226\\n' > "+state+"\nexit 1\n"), 0o755)) //nolint:gosec // G306: as above.

	err = l.RunIsolated(t.Context(), run)
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 226, exitErr.Result.ExitCode)
	require.ErrorContains(t, err, "journalctl --unit=brrito-build.service says why")

	// A tree with a hard link is refused: the chown would give the run the
	// file's other name too.
	require.NoError(t, os.WriteFile(filepath.Join(root, "outside"), nil, 0o600))
	require.NoError(t, os.Link(filepath.Join(root, "outside"), filepath.Join(dir, "inside")))

	err = l.RunIsolated(t.Context(), run)
	require.ErrorContains(t, err, "has another name")
	require.NoError(t, os.Remove(filepath.Join(dir, "inside")))

	// Paths the unit does not see are refused.
	l.hiddenPaths = hiddenPaths

	err = l.RunIsolated(t.Context(), run)
	require.ErrorContains(t, err, "which a unit of its own does not see: "+dir)
}

// A running unit whose ctx ends is stopped.
func TestLocal_RunIsolated_CommandsCanceled(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")

	systemctl := `#!/bin/sh
echo "systemctl $*" >> ` + calls + `
[ "$1" = show ] && printf 'LoadState=loaded\nActiveState=active\nSubState=running\n'
exit 0
`
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemctl"), []byte(systemctl), 0o755))
	//nolint:gosec // G306: as above.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	t.Setenv("PATH", bin)

	l := NewLocal()
	l.buildPoll = 10 * time.Millisecond
	l.hiddenPaths = nil
	l.buildOwner = os.Getuid()
	l.machineProcess = "/proc/self"

	root := searchableTempDir(t)
	dir := filepath.Join(root, "work")

	require.NoError(t, os.Mkdir(dir, 0o755))

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	err := l.RunIsolated(ctx, IsolatedRun{Unit: "brrito-build.service", Command: []string{testShell}, Dir: dir, Log: filepath.Join(root, "log")})
	require.ErrorIs(t, err, context.DeadlineExceeded)

	data, err := os.ReadFile(calls)
	require.NoError(t, err)
	assert.Contains(t, string(data), "systemctl stop brrito-build.service\n")
}

func TestFake_RunIsolated(t *testing.T) {
	f := NewFake()
	require.NoError(t, f.MkdirAll("/bin", 0o755))
	require.NoError(t, f.WriteFile(testShell, nil, 0o755))
	require.NoError(t, f.MkdirAll("/var/cache/brrito/work", 0o755))

	run := IsolatedRun{Unit: testBuildUnit, Command: []string{testShell, "build.sh"}, Dir: "/var/cache/brrito/work", Log: "/var/cache/brrito/log"}

	// Without a handler the command does nothing and succeeds.
	require.NoError(t, f.RunIsolated(t.Context(), run))

	var got []string

	f.OnIsolated(func(_ context.Context, command []string) (string, int) {
		got = command

		return "x\n", 0
	})
	require.NoError(t, f.RunIsolated(t.Context(), run))
	assert.Equal(t, []string{testShell, "build.sh"}, got)
	assert.Equal(t, []IsolatedRun{run, run}, f.IsolatedRuns())

	// A refused run is not recorded.
	run.Dir = "/var/cache/brrito/missing"
	require.Error(t, f.RunIsolated(t.Context(), run))
	assert.Len(t, f.IsolatedRuns(), 2)
}

// containerMachine is the part of a host a build in a container needs.
type containerMachine interface {
	RunContainer(ctx context.Context, run ContainerRun) error
	PullImage(ctx context.Context, reference string) error

	Stat(name string) (FileInfo, error)
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Chmod(name string, perm fs.FileMode) error
}

var (
	_ containerMachine = (*Local)(nil)
	_ containerMachine = (*Fake)(nil)
)

// conformContainer runs fn against a Fake that has Podman and a registry
// with the test's image, and against Local when asked to, as conformPodman
// does. Neither has the image until the test pulls it.
func conformContainer(t *testing.T, fn func(t *testing.T, h containerMachine, root string, play func(s script) []string)) {
	t.Helper()

	t.Run("fake", func(t *testing.T) {
		const root = "/var/cache/brrito"

		f := NewFake()
		f.PutPackage(fakePodmanPackage, false)
		f.OfferImage(testImage)
		require.NoError(t, f.MkdirAll(root, 0o755))

		fn(t, f, root, func(s script) []string {
			f.OnContainer(s.fake)

			return []string{testShell, "-c", s.sh}
		})
	})

	t.Run("local", func(t *testing.T) {
		if os.Getenv(envPodmanConformance) != "1" {
			t.Skipf("set %s=1 to pull an image and run containers on this machine", envPodmanConformance)
		}

		l := NewLocal()

		_, _ = l.Run(t.Context(), Command{Name: l.podman, Args: []string{"rmi", "--force", testImage}})

		fn(t, l, t.TempDir(), func(s script) []string {
			return []string{testShell, "-c", s.sh}
		})
	})
}

func TestConformance_Podman_RunContainer(t *testing.T) {
	const literal = `a$$b ${HOME} $ \ \\ \n %n ; "q" 's'`

	conformContainer(t, func(t *testing.T, h containerMachine, root string, play func(s script) []string) {
		dir := filepath.Join(root, "work")
		log := filepath.Join(root, "build.log")

		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.WriteFile(log, []byte("before\n"), 0o644))

		build := script{
			sh: `echo out; echo err >&2; mkdir out; echo built > out/file; chmod 4777 out/file; tail -n +3 /proc/net/dev | cut -d: -f1 | tr -d ' '; echo "$GREETING"; printf '%s\n' "$1"`,
			fake: func(context.Context, []string) (string, int) {
				require.NoError(t, h.Mkdir(filepath.Join(dir, "out"), 0o755))
				require.NoError(t, h.WriteFile(filepath.Join(dir, "out", "file"), []byte("built\n"), 0o644))
				require.NoError(t, h.Chmod(filepath.Join(dir, "out", "file"), 0o777))

				return "out\nerr\nlo\nhello world\n" + literal + "\n", 0
			},
		}

		run := ContainerRun{
			Container: testBuildContainer,
			Image:     testImage,
			Command:   append(play(build), "sh", literal),
			Env:       []string{"GREETING=hello world"},
			Dir:       dir,
			Log:       log,
		}

		// A run pulls nothing.
		require.ErrorIs(t, h.RunContainer(t.Context(), run), ErrNoImage)

		_, err := h.Stat(filepath.Join(dir, "out"))
		require.ErrorIs(t, err, fs.ErrNotExist)

		require.NoError(t, h.PullImage(t.Context(), testImage))
		require.NoError(t, h.RunContainer(t.Context(), run))

		// The output is appended, and the network is loopback alone.
		data, err := h.ReadFile(log)
		require.NoError(t, err)
		assert.Equal(t, "before\nout\nerr\nlo\nhello world\n"+literal+"\n", string(data))

		data, err = h.ReadFile(filepath.Join(dir, "out", "file"))
		require.NoError(t, err)
		assert.Equal(t, "built\n", string(data))

		// Root in the container made a program setuid root on the machine.
		// It is a plain file of root's once the run ends.
		info, err := h.Stat(filepath.Join(dir, "out", "file"))
		require.NoError(t, err)
		assert.Equal(t, 0, info.UID)
		assert.Equal(t, fs.FileMode(0o755), info.Mode)

		failing := script{
			sh:   "echo failing; exit 3",
			fake: func(context.Context, []string) (string, int) { return "failing\n", 3 },
		}
		run.Command = play(failing)

		err = h.RunContainer(t.Context(), run)

		var exitErr *ExitError

		require.ErrorAs(t, err, &exitErr)
		assert.Equal(t, 3, exitErr.Result.ExitCode)

		data, err = h.ReadFile(log)
		require.NoError(t, err)
		assert.Equal(t, "before\nout\nerr\nlo\nhello world\n"+literal+"\nfailing\n", string(data))
	})
}

// A run that ctx ends removes its container.
func TestConformance_Podman_RunContainer_Canceled(t *testing.T) {
	conformContainer(t, func(t *testing.T, h containerMachine, root string, play func(s script) []string) {
		dir := filepath.Join(root, "work")
		log := filepath.Join(root, "build.log")

		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.PullImage(t.Context(), testImage))

		// A shell as the container's first process ignores SIGTERM and
		// SIGINT, as a build's script does.
		hang := script{
			sh: "touch started; echo started; sleep 300",
			fake: func(ctx context.Context, _ []string) (string, int) {
				require.NoError(t, h.WriteFile(filepath.Join(dir, "started"), nil, 0o644))
				<-ctx.Done()

				return "started\n", 137
			},
		}

		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(3*time.Second, cancel)

		start := time.Now()
		err := h.RunContainer(ctx, ContainerRun{Container: testBuildContainer, Image: testImage, Command: play(hang), Dir: dir, Log: log})
		require.ErrorIs(t, err, context.Canceled)
		assert.Less(t, time.Since(start), time.Minute)

		_, err = h.Stat(filepath.Join(dir, "started"))
		require.NoError(t, err)

		if l, ok := h.(*Local); ok {
			_, err := l.Run(t.Context(), Command{Name: l.podman, Args: []string{"container", "exists", testBuildContainer}})

			var exitErr *ExitError

			require.ErrorAs(t, err, &exitErr, "the container is still there")
			assert.Equal(t, 1, exitErr.Result.ExitCode)
		}
	})
}

func TestConformance_Podman_RunContainer_Refused(t *testing.T) {
	conformContainer(t, func(t *testing.T, h containerMachine, root string, play func(s script) []string) {
		dir := filepath.Join(root, "work")
		log := filepath.Join(root, "build.log")

		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.PullImage(t.Context(), testImage))

		never := script{
			sh: "touch ran",
			fake: func(context.Context, []string) (string, int) {
				t.Error("the command ran")

				return "", 0
			},
		}
		command := play(never)

		tests := []struct {
			name string
			run  func(run *ContainerRun)
			want error
		}{
			{name: "dir_missing", run: func(run *ContainerRun) { run.Dir = filepath.Join(root, "missing") }, want: fs.ErrNotExist},
			{name: "log_dir_missing", run: func(run *ContainerRun) { run.Log = filepath.Join(root, "missing", "log") }, want: fs.ErrNotExist},
			{name: "log_dir", run: func(run *ContainerRun) { run.Log = root }, want: ErrNotFile},
			{name: "no_image", run: func(run *ContainerRun) { run.Image = noImage }, want: ErrNoImage},
			{name: "image_tag", run: func(run *ContainerRun) { run.Image = testRepository + ":v1.92.0" }},
			{name: "name", run: func(run *ContainerRun) { run.Container = "-x" }},
			{name: "name_not_brrito", run: func(run *ContainerRun) { run.Container = "autobrr" }},
			{name: "log_in_dir", run: func(run *ContainerRun) { run.Log = filepath.Join(dir, "build.log") }},
			{name: "dir_root", run: func(run *ContainerRun) { run.Dir = "/" }},
			{name: "dir_colon", run: func(run *ContainerRun) { run.Dir = dir + ":/etc" }},
			{name: "program_relative", run: func(run *ContainerRun) { run.Command = []string{"sh"} }},
			{name: "env_no_value", run: func(run *ContainerRun) { run.Env = []string{"PATH"} }},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				run := ContainerRun{Container: testBuildContainer, Image: testImage, Command: command, Dir: dir, Log: log}
				tt.run(&run)

				err := h.RunContainer(t.Context(), run)
				require.Error(t, err)

				if tt.want != nil {
					require.ErrorIs(t, err, tt.want)
				}

				_, err = h.Stat(filepath.Join(dir, "ran"))
				require.ErrorIs(t, err, fs.ErrNotExist)

				_, err = h.Stat(log)
				require.ErrorIs(t, err, fs.ErrNotExist)
			})
		}
	})
}

// TestLocal_RunContainer_Commands pins the commands Local runs, with a
// podman of the test's own.
func TestLocal_RunContainer_Commands(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	status := filepath.Join(bin, "status")

	podman := `#!/bin/sh
echo "$*" >> ` + calls + `
case "$1" in
run) echo "output of run"; [ -e ` + status + ` ] && exit "$(cat ` + status + `)" ;;
esac
exit 0
`
	l := NewLocal()
	l.podman = filepath.Join(bin, "podman")
	l.buildOwner = os.Getuid()

	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(l.podman, []byte(podman), 0o700))

	root := t.TempDir()
	dir := filepath.Join(root, "work")
	log := filepath.Join(root, "build.log")

	require.NoError(t, os.Mkdir(dir, 0o700))

	run := ContainerRun{
		Container: "brrito-build",
		Image:     testImage,
		Command:   []string{"/bin/sh", "-c", "apk add $PACKAGES"},
		Env:       []string{"PACKAGES=g++ make"},
		Dir:       dir,
		Network:   true,
		Log:       log,
	}

	called := func() []string {
		t.Helper()

		data, err := os.ReadFile(calls)
		require.NoError(t, err)
		require.NoError(t, os.Remove(calls))

		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}

	require.NoError(t, l.RunContainer(t.Context(), run))
	assert.Equal(t, []string{
		"image exists " + testImage,
		"rm --force --ignore --time=10 brrito-build",
		"run --rm --name=brrito-build --pull=never --log-driver=none --user=0:0 --volume=" + dir + ":" + dir + ":Z --workdir=" + dir +
			" --entrypoint=/bin/sh --network=host --env=PACKAGES=g++ make " + testImage + " -c apk add $PACKAGES",
	}, called())

	// The output went to the log, which was made 0644.
	data, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, "output of run\n", string(data))

	info, err := os.Stat(log)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o644), info.Mode().Perm())

	// A build has no network, and a deadline is the container's too.
	run.Network = false

	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()

	require.NoError(t, l.RunContainer(ctx, run))
	assert.Contains(t, called()[2], " --network=none --timeout=3600 --env=")

	// The container's exit status is the command's.
	require.NoError(t, os.WriteFile(status, []byte("3"), 0o600))

	err = l.RunContainer(t.Context(), run)

	var exitErr *ExitError

	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 3, exitErr.Result.ExitCode)
	assert.Equal(t, "command of container brrito-build failed, its output is in "+log+": command '/bin/sh -c apk add $PACKAGES' exited 3", err.Error())

	data, err = os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, "output of run\noutput of run\noutput of run\n", string(data))

	// No Podman is its own error.
	l.podman = filepath.Join(bin, "missing")
	require.ErrorIs(t, l.RunContainer(t.Context(), run), ErrNoPodman)
}

// A run whose ctx ends removes the container, which a kill of podman run
// alone would leave running.
func TestLocal_RunContainer_CommandsCanceled(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")

	podman := `#!/bin/sh
echo "$*" >> ` + calls + `
[ "$1" = run ] && exec sleep 300
exit 0
`
	l := NewLocal()
	l.podman = filepath.Join(bin, "podman")
	l.buildOwner = os.Getuid()

	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(l.podman, []byte(podman), 0o700))

	root := t.TempDir()
	dir := filepath.Join(root, "work")

	require.NoError(t, os.Mkdir(dir, 0o700))

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := l.RunContainer(ctx, ContainerRun{Container: "brrito-build", Image: testImage, Command: []string{"/bin/sh"}, Dir: dir, Log: filepath.Join(root, "log")})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 10*time.Second)

	data, err := os.ReadFile(calls)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	assert.Equal(t, "rm --force --ignore --time=10 brrito-build", lines[len(lines)-1])
}

func TestFake_RunContainer(t *testing.T) {
	f := NewFake()
	require.NoError(t, f.MkdirAll("/var/cache/brrito/work", 0o755))

	run := ContainerRun{Container: "brrito-build", Image: testImage, Command: []string{testShell}, Dir: "/var/cache/brrito/work", Log: "/var/cache/brrito/log"}

	require.ErrorIs(t, f.RunContainer(t.Context(), run), ErrNoPodman)

	f.PutPackage(fakePodmanPackage, false)
	f.PutImage(testImage)
	require.NoError(t, f.RunContainer(t.Context(), run))
	assert.Equal(t, []ContainerRun{run}, f.ContainerRuns())

	f.DropImage(testImage)
	require.ErrorIs(t, f.RunContainer(t.Context(), run), ErrNoImage)
	assert.Len(t, f.ContainerRuns(), 1)
}

// A systemd that does not answer for a moment, as during a daemon-reexec,
// costs a run nothing, and one that never answers again ends it.
func TestLocal_RunIsolated_SystemdBusy(t *testing.T) {
	bin := t.TempDir()
	count := filepath.Join(bin, "count")

	// show fails from its second call to its fifth, as systemd's socket
	// refuses connections while it executes itself again.
	systemctl := `#!/bin/sh
[ "$1" = show ] || exit 0
n=$(($(cat ` + count + ` 2>/dev/null || echo 0) + 1))
echo $n > ` + count + `
[ $n -ge 2 ] && [ $n -le ${FAILS:-5} ] && { echo 'Failed to connect to bus: Connection refused' >&2; exit 1; }
[ $n -ge 2 ] && { printf 'LoadState=loaded\nActiveState=active\nSubState=exited\n'; exit 0; }
echo LoadState=not-found
`
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemctl"), []byte(systemctl), 0o755))
	//nolint:gosec // G306: as above.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	l := NewLocal()
	l.buildPoll = time.Millisecond
	l.hiddenPaths = nil
	l.buildOwner = os.Getuid()
	l.machineProcess = "/proc/self"

	root := searchableTempDir(t)
	dir := filepath.Join(root, "work")

	require.NoError(t, os.Mkdir(dir, 0o755))

	run := IsolatedRun{Unit: "brrito-build.service", Command: []string{testShell}, Dir: dir, Log: filepath.Join(root, "log")}

	require.NoError(t, l.RunIsolated(t.Context(), run))

	// One that stays silent past the retry fails the run.
	require.NoError(t, os.Remove(count))
	t.Setenv("FAILS", "1000000")

	l.stateRetry = 50 * time.Millisecond

	err := l.RunIsolated(t.Context(), run)
	require.ErrorContains(t, err, "Connection refused")
}

func TestFake_Run_Killed(t *testing.T) {
	f := NewFake()
	require.NoError(t, f.MkdirAll("/bin", 0o755))
	require.NoError(t, f.WriteFile(testShell, nil, 0o755))
	require.NoError(t, f.MkdirAll("/var/cache/brrito/work", 0o755))
	f.PutPackage(fakePodmanPackage, false)
	f.PutImage(testImage)

	killed := func(context.Context, []string) (string, int) { return "", -9 }
	f.OnIsolated(killed)
	f.OnContainer(killed)

	// A signal is ErrKilled from a unit, and 128 and the signal from Podman,
	// as on Local.
	err := f.RunIsolated(t.Context(), IsolatedRun{Unit: testBuildUnit, Command: []string{testShell}, Dir: "/var/cache/brrito/work", Log: "/var/cache/brrito/log"})
	require.ErrorIs(t, err, ErrKilled)

	err = f.RunContainer(t.Context(), ContainerRun{Container: testBuildContainer, Image: testImage, Command: []string{testShell}, Dir: "/var/cache/brrito/work", Log: "/var/cache/brrito/log"})

	var exitErr *ExitError

	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 137, exitErr.Result.ExitCode)

	// A run whose ctx ended starts nothing and is not recorded.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, f.RunIsolated(ctx, IsolatedRun{Unit: testBuildUnit, Command: []string{testShell}, Dir: "/var/cache/brrito/work", Log: "/var/cache/brrito/log"}), context.Canceled)
	require.ErrorIs(t, f.RunContainer(ctx, ContainerRun{Container: testBuildContainer, Image: testImage, Command: []string{testShell}, Dir: "/var/cache/brrito/work", Log: "/var/cache/brrito/log"}), context.Canceled)
	assert.Len(t, f.IsolatedRuns(), 1)
	assert.Len(t, f.ContainerRuns(), 1)
}

// A build's caller ends what a killed brrito left before it fills the work
// directory, which is before RunIsolated or RunContainer would.
func TestEnd_Refused(t *testing.T) {
	machines := map[string]interface {
		EndIsolated(ctx context.Context, unit string) error
		EndContainer(ctx context.Context, name string) error
	}{"fake": NewFake(), "local": NewLocal()}

	for name, h := range machines {
		t.Run(name, func(t *testing.T) {
			// A name that is not brrito's could be a unit or a container of
			// the machine's.
			require.ErrorContains(t, h.EndIsolated(t.Context(), "nginx.service"), "not one a run can take")
			require.ErrorContains(t, h.EndContainer(t.Context(), "nginx"), "not one a run can take")

			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			require.ErrorIs(t, h.EndIsolated(ctx, "brrito-build.service"), context.Canceled)
			require.ErrorIs(t, h.EndContainer(ctx, "brrito-build"), context.Canceled)
		})
	}
}

func TestFake_End(t *testing.T) {
	f := NewFake()

	require.NoError(t, f.EndIsolated(t.Context(), "brrito-build.service"))
	require.ErrorIs(t, f.EndContainer(t.Context(), "brrito-build"), ErrNoPodman)

	f.PutPackage(fakePodmanPackage, false)
	require.NoError(t, f.EndContainer(t.Context(), "brrito-build"))

	assert.Equal(t, []string{"brrito-build.service", "brrito-build"}, f.Ended())
}

// TestLocal_End_Commands pins what Local asks of systemctl and Podman to
// end a leftover, with scripts of the test's own in their place.
func TestLocal_End_Commands(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")

	// A unit that is active until it is stopped, and failed from then on.
	systemctl := `#!/bin/sh
echo "systemctl $*" >> ` + calls + `
case "$1" in
show) if grep -q "systemctl stop" ` + calls + `; then printf 'LoadState=loaded\nActiveState=failed\nSubState=failed\n'; else printf 'LoadState=loaded\nActiveState=active\nSubState=running\n'; fi ;;
esac
exit 0
`
	podman := "#!/bin/sh\necho \"podman $*\" >> " + calls + "\n"

	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemctl"), []byte(systemctl), 0o755))
	//nolint:gosec // G306: as above.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "podman"), []byte(podman), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	l := NewLocal()
	l.podman = filepath.Join(bin, "podman")

	require.NoError(t, l.EndIsolated(t.Context(), "brrito-build.service"))
	require.NoError(t, l.EndContainer(t.Context(), "brrito-build"))

	data, err := os.ReadFile(calls)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 5)
	assert.Contains(t, lines[0], "systemctl show")
	assert.Contains(t, lines[1], "systemctl stop brrito-build.service")
	assert.Contains(t, lines[2], "systemctl show")
	assert.Contains(t, lines[3], "systemctl reset-failed brrito-build.service")
	assert.Equal(t, "podman rm --force --ignore --time=10 brrito-build", lines[4])

	// A machine without Podman has no container.
	l.podman = filepath.Join(bin, "none")
	require.ErrorIs(t, l.EndContainer(t.Context(), "brrito-build"), ErrNoPodman)
}

// A unit a killed brrito left compiling is stopped by EndIsolated, with
// every process of it gone, before its tree is touched.
func TestLocal_EndIsolated_Leftover(t *testing.T) {
	if os.Getenv(envIsolatedConformance) != "1" {
		t.Skipf("set %s=1 to run transient units on this machine, as root", envIsolatedConformance)
	}

	l := NewLocal()
	dir := unitDir(t)

	_, err := l.Run(t.Context(), Command{Name: systemdRun, Args: []string{
		"--unit=" + testBuildUnit, "--quiet", "--property=WorkingDirectory=" + dir,
		"--", testShell, "-c", `echo $$$$ > pid; sleep 300`,
	}})
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = l.Run(context.WithoutCancel(t.Context()), Command{Name: "systemctl", Args: []string{"stop", testBuildUnit}})
	})

	// The shell makes the file before it writes to it.
	var pid string

	require.Eventually(t, func() bool {
		content, _ := os.ReadFile(filepath.Join(dir, "pid"))
		pid = strings.TrimSpace(string(content))

		return pid != ""
	}, 10*time.Second, 100*time.Millisecond)

	require.NoError(t, l.EndIsolated(t.Context(), testBuildUnit))

	n, err := strconv.Atoi(pid)
	require.NoError(t, err)

	_, err = os.Stat("/proc/" + strconv.Itoa(n))
	require.ErrorIs(t, err, fs.ErrNotExist)

	assertUnitGone(t, l, testBuildUnit)

	// With no unit of the name there is nothing to do.
	require.NoError(t, l.EndIsolated(t.Context(), testBuildUnit))
}

// SystemBus looks for the socket the environment names, as sd-bus does.
func TestLocal_SystemBus(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "system_bus_socket")

	listener, err := new(net.ListenConfig).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)

	t.Cleanup(func() { _ = listener.Close() })

	// A file that is no socket is no bus.
	plain := filepath.Join(dir, "plain")
	require.NoError(t, os.WriteFile(plain, nil, 0o600))

	tests := []struct {
		name    string
		address string
		want    bool
	}{
		{name: "there", address: "unix:path=" + socket, want: true},
		{name: "keys_after_the_path", address: "unix:path=" + socket + ",guid=0123", want: true},
		{name: "missing", address: "unix:path=" + filepath.Join(dir, "missing")},
		{name: "no_socket", address: "unix:path=" + plain},
		{name: "second_of_two", address: "unix:path=" + filepath.Join(dir, "missing") + ";unix:path=" + socket, want: true},
		// Nothing to look at, so the bus is taken to be there.
		{name: "not_a_path", address: "tcp:host=localhost,port=1234", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", tt.address)

			got, err := NewLocal().SystemBus()
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFake_SystemBus(t *testing.T) {
	f := NewFake()

	bus, err := f.SystemBus()
	require.NoError(t, err)
	assert.True(t, bus)

	f.DropSystemBus()

	bus, err = f.SystemBus()
	require.NoError(t, err)
	assert.False(t, bus)
}
