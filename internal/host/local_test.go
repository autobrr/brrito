package host

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/autobrr/bale/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
			args: args{cmd: Command{Name: "sh", Args: []string{"-c", `echo "$BALE_TEST_VALUE"`}, Env: []string{"BALE_TEST_VALUE=set"}}},
			want: Result{Stdout: "set\n"},
		},
		{
			name: "own_environment_is_kept",
			args: args{cmd: Command{Name: "sh", Args: []string{"-c", `test -n "$PATH"`}, Env: []string{"BALE_TEST_VALUE=set"}}},
		},
		{
			name: "dir",
			args: args{cmd: Command{Name: "pwd", Dir: "/"}},
			want: Result{Stdout: "/\n"},
		},
		{
			name:    "command_not_found",
			args:    args{cmd: Command{Name: "bale-test-no-such-command"}},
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

	_, err = l.LookupUser("bale-test-no-such-user")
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

// A holder writes its pid after it takes the lock, so a second bale can come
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
