package host

import (
	"context"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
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
	"golang.org/x/sys/unix"
)

func TestLocal_Run(t *testing.T) {
	type args struct {
		cmd Command
	}
	tests := []struct {
		name     string
		args     args
		want     Result
		wantExit bool
		wantErr  bool
	}{
		{
			name: "ok",
			args: args{cmd: Command{Name: "sh", Args: []string{"-c", "echo out; echo err >&2"}}},
			want: Result{Stdout: "out\n", Stderr: "err\n"},
		},
		{
			name:     "non_zero_exit_keeps_result",
			args:     args{cmd: Command{Name: "sh", Args: []string{"-c", "echo out; echo err >&2; exit 3"}}},
			want:     Result{Stdout: "out\n", Stderr: "err\n", ExitCode: 3},
			wantExit: true,
			wantErr:  true,
		},
		{
			name: "env_is_added",
			args: args{cmd: Command{Name: "sh", Args: []string{"-c", `echo "$BRRITO_TEST_VALUE"`}, Env: []string{"BRRITO_TEST_VALUE=set"}}},
			want: Result{Stdout: "set\n"},
		},
		{
			name: "own_environment_is_kept",
			args: args{cmd: Command{Name: "sh", Args: []string{"-c", `test -n "$PATH"`}, Env: []string{"BRRITO_TEST_VALUE=set"}}},
		},
		{
			name: "dir",
			args: args{cmd: Command{Name: "pwd", Dir: "/"}},
			want: Result{Stdout: "/\n"},
		},
		{
			name: "user_gets_env_alone",
			args: args{cmd: Command{Name: "/usr/bin/env", User: currentUser(t), Env: []string{"BRRITO_TEST_VALUE=set"}}},
			want: Result{Stdout: "BRRITO_TEST_VALUE=set\n"},
		},
		{
			name: "user_with_no_env_gets_none",
			args: args{cmd: Command{Name: "/usr/bin/env", User: currentUser(t)}},
		},
		{
			name:    "unknown_user",
			args:    args{cmd: Command{Name: "true", User: "brrito-test-no-such-user"}},
			wantErr: true,
		},
		{
			name:    "command_not_found",
			args:    args{cmd: Command{Name: "brrito-test-no-such-command"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := NewLocal()

			got, err := l.Run(t.Context(), tt.args.cmd)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantErr, err != nil)

			exitErr, ok := errors.AsType[*ExitError](err)
			assert.Equal(t, tt.wantExit, ok)

			if tt.wantExit {
				assert.Equal(t, tt.want, exitErr.Result)
				assert.ErrorContains(t, err, "exited 3: err")
			}
		})
	}
}

func currentUser(t *testing.T) string {
	t.Helper()

	current, err := user.Current()
	require.NoError(t, err)

	return current.Username
}

// testUser is the user a test of a command run as a user switches to:
// BRRITO_TEST_USER, which CI sets for its run as root, or brrito's own.
func testUser(t *testing.T) string {
	t.Helper()

	if name := os.Getenv("BRRITO_TEST_USER"); name != "" {
		return name
	}

	return currentUser(t)
}

// sharedDir returns a directory that the test user can write in.
func sharedDir(t *testing.T) string {
	t.Helper()

	// t.TempDir is in a directory only brrito's own user can enter.
	dir, err := os.MkdirTemp("", "brrito-host-test-")
	require.NoError(t, err)

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// The user the test switches to writes in it.
	require.NoError(t, os.Chmod(dir, 0o777))

	return dir
}

// A user other than brrito's own needs root to switch to. CI runs this test as
// root, with BRRITO_TEST_USER naming a user it made with a group besides its
// own.
func TestLocal_Run_OtherUser(t *testing.T) {
	name := os.Getenv("BRRITO_TEST_USER")
	if os.Geteuid() != 0 || name == "" {
		t.Skip("needs root and BRRITO_TEST_USER to switch users")
	}

	other, err := user.Lookup(name)
	require.NoError(t, err)

	groups, err := other.GroupIds()
	require.NoError(t, err)
	require.NotEmpty(t, slices.DeleteFunc(slices.Clone(groups), func(g string) bool { return g == other.Gid }),
		"BRRITO_TEST_USER needs a group besides its own")

	l := NewLocal()

	got, err := l.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", "id -u; id -g; id -G"}, Dir: sharedDir(t), User: name})
	require.NoError(t, err)

	// The command runs as the user with the user's groups, and none of
	// root's.
	ids := strings.Split(strings.TrimSpace(got.Stdout), "\n")
	require.Len(t, ids, 3)
	assert.Equal(t, other.Uid, ids[0])
	assert.Equal(t, other.Gid, ids[1])

	want := slices.Compact(slices.Sorted(slices.Values(append(groups, other.Gid))))
	assert.Equal(t, want, slices.Sorted(slices.Values(strings.Fields(ids[2]))))
}

// A command run as a user that outlives its time is killed with all it
// started, and Run returns at once.
func TestLocal_Run_UserDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	dir := sharedDir(t)
	marker := filepath.Join(dir, "child")
	start := time.Now()

	// A Run that killed only the shell would wait out groupWaitDelay for the
	// child that holds the output open. A minute fails the test by far.
	l := NewLocal()
	l.groupWaitDelay = time.Minute

	_, err := l.Run(ctx, Command{
		Name: "/bin/sh",
		Args: []string{"-c", "sleep 30 & echo $! > " + marker + "; sleep 30"},
		Dir:  dir,
		User: testUser(t),
	})
	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)

	assertGone(t, marker)
}

// What a command run as a user leaves in the background ends with it, and
// holds Run up no longer than its wait for the output.
func TestLocal_Run_UserLeftovers(t *testing.T) {
	dir := sharedDir(t)
	marker := filepath.Join(dir, "child")
	start := time.Now()

	l := NewLocal()
	l.groupWaitDelay = 200 * time.Millisecond

	got, err := l.Run(t.Context(), Command{
		Name: "/bin/sh",
		Args: []string{"-c", "sleep 30 & echo $! > " + marker + "; echo done"},
		Dir:  dir,
		User: testUser(t),
	})
	require.NoError(t, err)
	assert.Equal(t, "done\n", got.Stdout)
	assert.Less(t, time.Since(start), 5*time.Second)

	assertGone(t, marker)
}

// A kill of brrito kills a command it runs as a user. The test runs itself
// again as the brrito to kill, with BRRITO_TEST_DIES_WITH naming the file for
// the command's pid.
func TestLocal_Run_DiesWithBrrito(t *testing.T) {
	if marker := os.Getenv("BRRITO_TEST_DIES_WITH"); marker != "" {
		_, _ = NewLocal().Run(t.Context(), Command{
			Name: "/bin/sh",
			Args: []string{"-c", "echo $$ > " + marker + "; sleep 30"},
			Dir:  filepath.Dir(marker),
			User: testUser(t),
		})

		return
	}

	marker := filepath.Join(sharedDir(t), "command")

	//nolint:gosec // G204: the test binary runs itself.
	brrito := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLocal_Run_DiesWithBrrito$")
	brrito.Env = append(os.Environ(), "BRRITO_TEST_DIES_WITH="+marker)
	require.NoError(t, brrito.Start())

	require.Eventually(t, func() bool {
		data, err := os.ReadFile(marker)

		return err == nil && strings.HasSuffix(string(data), "\n")
	}, 10*time.Second, 20*time.Millisecond)

	require.NoError(t, brrito.Process.Kill())
	_ = brrito.Wait()

	assertGone(t, marker)

	// The sleep the command started outlives it, as ownGroup says.
	data, err := os.ReadFile(marker)
	require.NoError(t, err)

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	require.NoError(t, err)

	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// assertGone checks that the process whose pid is in the file has ended.
func assertGone(t *testing.T, pidFile string) {
	t.Helper()

	data, err := os.ReadFile(pidFile)
	require.NoError(t, err)

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	require.NoError(t, err)

	// A killed child is a zombie until init reaps it, so the check is its
	// state, not its existence.
	assert.Eventually(t, func() bool {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return true
		}

		fields := strings.Fields(string(stat))

		return len(fields) > 2 && fields[2] == "Z"
	}, 5*time.Second, 20*time.Millisecond)
}

func TestLocal_Run_Canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	l := NewLocal()

	_, err := l.Run(ctx, Command{Name: "sleep", Args: []string{"60"}})
	assert.ErrorIs(t, err, context.Canceled)

	_, ok := errors.AsType[*ExitError](err)
	assert.False(t, ok)
}

func TestLocal_LookupUser(t *testing.T) {
	current, err := user.Current()
	require.NoError(t, err)

	l := NewLocal()

	got, err := l.LookupUser(current.Username)
	require.NoError(t, err)
	assert.Equal(t, current.Username, got.Name)
	assert.Equal(t, current.HomeDir, got.Home)

	_, err = l.LookupUser("brrito-test-no-such-user")
	assert.ErrorIs(t, err, ErrUserNotFound)
}

func TestLocal_Lock_NamesHolder(t *testing.T) {
	name := filepath.Join(t.TempDir(), "lock")

	// A holder that was killed left its pid, and it is longer than this one's.
	require.NoError(t, os.WriteFile(name, []byte("12345678901234\n"), 0o600))

	l := NewLocal()

	unlock, err := l.Lock(name)
	require.NoError(t, err)

	_, err = l.Lock(name)
	require.ErrorIs(t, err, ErrLocked)
	assert.ErrorContains(t, err, "held by pid: "+strconv.Itoa(os.Getpid())+":")

	require.NoError(t, unlock())

	// The pid goes with the lock.
	data, err := os.ReadFile(name)
	require.NoError(t, err)
	assert.Empty(t, data)
}

// A holder writes its pid after it takes the lock, so a second brrito can come
// in between and finds no pid yet.
func TestLocal_Lock_HolderUnknown(t *testing.T) {
	name := filepath.Join(t.TempDir(), "lock")

	file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)

	t.Cleanup(func() { _ = file.Close() })

	require.NoError(t, syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))

	_, err = NewLocal().Lock(name)
	require.ErrorIs(t, err, ErrLocked)
	assert.ErrorContains(t, err, "held by pid: unknown:")
}

func TestLocal_PortFree(t *testing.T) {
	l := NewLocal()

	var config net.ListenConfig

	// Only loopback holds the port, and the check still has to see it.
	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	port := listener.Addr().(*net.TCPAddr).Port

	free, err := l.PortFree(t.Context(), port)
	require.NoError(t, err)
	assert.False(t, free)

	require.NoError(t, listener.Close())

	free, err = l.PortFree(t.Context(), port)
	require.NoError(t, err)
	assert.True(t, free)
}

func TestLocal_HTTPStatus(t *testing.T) {
	l := NewLocal()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))

	status, err := l.HTTPStatus(t.Context(), server.URL+"/healthz")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)

	// An app that answers with an error is still an app that answers.
	status, err = l.HTTPStatus(t.Context(), server.URL+"/other")
	require.NoError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, status)

	server.Close()

	_, err = l.HTTPStatus(t.Context(), server.URL+"/healthz")
	require.ErrorIs(t, err, syscall.ECONNREFUSED)
	assert.ErrorContains(t, err, "could not reach: "+server.URL+"/healthz")
}

func TestLocal_DialSocket(t *testing.T) {
	l := NewLocal()

	socket := filepath.Join(t.TempDir(), "rpc.socket")

	err := l.DialSocket(t.Context(), socket)
	require.ErrorIs(t, err, syscall.ENOENT)
	assert.ErrorContains(t, err, "could not reach socket: "+socket)

	var config net.ListenConfig

	listener, err := config.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)

	// The kernel takes the connection for a program that listens, whether
	// or not it has got to accepting it.
	require.NoError(t, l.DialSocket(t.Context(), socket))

	// A program that was killed leaves its socket behind, with nobody on it.
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	require.NoError(t, listener.Close())

	require.ErrorIs(t, l.DialSocket(t.Context(), socket), syscall.ECONNREFUSED)
}

// A program that is not on the machine is told apart from one that ran and
// failed: the caller may have nothing to run it for.
func TestLocal_Run_NoProgram(t *testing.T) {
	_, err := NewLocal().Run(t.Context(), Command{Name: filepath.Join(t.TempDir(), "no-such-program")})
	require.ErrorIs(t, err, fs.ErrNotExist)

	_, exited := errors.AsType[*ExitError](err)
	assert.False(t, exited)
}

// A pipe at the name does not hold OpenRegular up, as it would an open that
// waits for a writer.
func TestLocal_OpenRegular_Pipe(t *testing.T) {
	name := filepath.Join(t.TempDir(), "pipe")
	require.NoError(t, unix.Mkfifo(name, 0o600))

	_, _, err := NewLocal().OpenRegular(name)
	require.ErrorIs(t, err, ErrNotFile)
}
