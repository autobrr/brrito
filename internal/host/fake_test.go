package host

import (
	"context"
	"syscall"
	"testing"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFake_Run(t *testing.T) {
	enable := Command{Name: "systemctl", Args: []string{"enable", "brrito-autobrr.service"}}
	isActive := Command{Name: "systemctl", Args: []string{"is-active", "brrito-autobrr.service"}}

	f := NewFake()

	// Without a handler every command succeeds with no output.
	got, err := f.Run(t.Context(), enable)
	require.NoError(t, err)
	assert.Equal(t, Result{}, got)

	f.OnRun(func(cmd Command) (Result, error) {
		if cmd.String() == isActive.String() {
			return Result{Stdout: "inactive\n", ExitCode: 3}, nil
		}

		return Result{}, errors.New("unexpected command: %s", cmd)
	})

	got, err = f.Run(t.Context(), isActive)
	assert.Equal(t, Result{Stdout: "inactive\n", ExitCode: 3}, got)

	exitErr, ok := errors.AsType[*ExitError](err)
	require.True(t, ok)
	assert.Equal(t, got, exitErr.Result)

	_, err = f.Run(t.Context(), enable)
	assert.ErrorContains(t, err, "unexpected command: systemctl enable brrito-autobrr.service")

	assert.Equal(t, []Command{enable, isActive, enable}, f.Commands())
}

// A command run as a user needs one the machine has, as on a real one.
func TestFake_Run_User(t *testing.T) {
	f := NewFake()

	cmd := Command{Name: "true", User: "ze0s"}

	_, err := f.Run(t.Context(), cmd)
	require.ErrorIs(t, err, ErrUserNotFound)

	f.AddUser(User{Name: "ze0s", UID: 1000, GID: 1000, Home: "/home/ze0s"})

	_, err = f.Run(t.Context(), cmd)
	require.NoError(t, err)
}

func TestFake_Run_Canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	f := NewFake()

	_, err := f.Run(ctx, Command{Name: "true"})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestFake_LookupUser(t *testing.T) {
	want := User{Name: "ze0s", UID: 1000, GID: 1000, Home: "/home/ze0s"}

	f := NewFake()
	f.AddUser(want)

	got, err := f.LookupUser("ze0s")
	require.NoError(t, err)
	assert.Equal(t, want, got)

	_, err = f.LookupUser("nobody")
	assert.ErrorIs(t, err, ErrUserNotFound)
}

func TestFake_RelativePath(t *testing.T) {
	f := NewFake()

	assert.ErrorIs(t, f.WriteFile("config.toml", nil, 0o644), errRelative)
	assert.ErrorIs(t, f.MkdirAll("a/b", 0o755), errRelative)

	_, err := f.Stat("config.toml")
	assert.ErrorIs(t, err, errRelative)
}

func TestFake_Root(t *testing.T) {
	f := NewFake()

	info, err := f.Stat("/")
	require.NoError(t, err)
	assert.True(t, info.IsDir())

	assert.Error(t, f.Remove("/"))
	assert.Error(t, f.RemoveAll("/"))
	assert.Error(t, f.WriteFile("/", nil, 0o644))
	assert.NoError(t, f.MkdirAll("/", 0o755))
}

func TestFake_OwnedByRoot(t *testing.T) {
	f := NewFake()

	require.NoError(t, f.Mkdir("/etc", 0o755))
	require.NoError(t, f.WriteFile("/etc/file", []byte("x"), 0o644))

	for _, name := range []string{"/etc", "/etc/file"} {
		info, err := f.Stat(name)
		require.NoError(t, err)
		assert.Zero(t, info.UID, name)
		assert.Zero(t, info.GID, name)
	}
}

func TestFake_PortFree(t *testing.T) {
	f := NewFake()

	free, err := f.PortFree(t.Context(), 7474)
	require.NoError(t, err)
	assert.True(t, free)

	f.OccupyPort(7474)

	free, err = f.PortFree(t.Context(), 7474)
	require.NoError(t, err)
	assert.False(t, free)
}

func TestFake_HTTPStatus(t *testing.T) {
	f := NewFake()

	_, err := f.HTTPStatus(t.Context(), "http://127.0.0.1:7474/healthz")
	require.ErrorIs(t, err, syscall.ECONNREFUSED)

	f.OnHTTP(func(url string) (int, error) {
		assert.Equal(t, "http://127.0.0.1:7474/healthz", url)

		return 200, nil
	})

	status, err := f.HTTPStatus(t.Context(), "http://127.0.0.1:7474/healthz")
	require.NoError(t, err)
	assert.Equal(t, 200, status)
}

func TestFake_ServeDir(t *testing.T) {
	f := NewFake()
	f.OnHTTP(func(string) (int, error) { return 503, nil })
	f.ServeDir("http://127.0.0.1/files/", "/srv/files")
	f.ServeDir("http://127.0.0.1/files/sub/", "/srv/other")

	require.NoError(t, f.MkdirAll("/srv/files/sub", 0o755))
	require.NoError(t, f.MkdirAll("/srv/other", 0o755))
	require.NoError(t, f.WriteFile("/srv/files/there", []byte("x"), 0o644))
	require.NoError(t, f.WriteFile("/srv/files/sub/hidden", []byte("x"), 0o644))
	require.NoError(t, f.WriteFile("/srv/other/elsewhere", []byte("x"), 0o644))
	require.NoError(t, f.WriteFile("/srv/secret", []byte("x"), 0o600))

	for url, want := range map[string]int{
		"http://127.0.0.1/files/there":         200,
		"http://127.0.0.1/files/there?q=1":     200,
		"http://127.0.0.1/files/%74here":       200,
		"http://127.0.0.1/files/missing":       404,
		"http://127.0.0.1/files/sub":           404,
		"http://127.0.0.1/files/../secret":     404,
		"http://127.0.0.1/files/sub/elsewhere": 200,
		"http://127.0.0.1/files/sub/hidden":    404,
		"http://127.0.0.1/other":               503,
	} {
		status, err := f.HTTPStatus(t.Context(), url)
		require.NoError(t, err, url)
		assert.Equal(t, want, status, url)
	}

	f.ServeDir("http://127.0.0.1/files/", "")

	status, err := f.HTTPStatus(t.Context(), "http://127.0.0.1/files/there")
	require.NoError(t, err)
	assert.Equal(t, 503, status)
}

func TestFake_DialSocket(t *testing.T) {
	f := NewFake()

	const socket = "/home/alice/.config/rtorrent/rpc.socket"

	require.ErrorIs(t, f.DialSocket(t.Context(), socket), syscall.ENOENT)

	f.ListenSocket(socket)
	require.NoError(t, f.DialSocket(t.Context(), socket))

	f.CloseSocket(socket)
	require.ErrorIs(t, f.DialSocket(t.Context(), socket), syscall.ENOENT)
}
