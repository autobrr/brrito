package resource

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ resource = (*Hook)(nil)

const testHookScript = "#!/bin/bash\ncurl --fail http://127.0.0.1:$PORT/\n"

var hookOwner = host.User{Name: "ze0s", UID: 1000, GID: 1000, Home: "/home/ze0s"}

func testScript() HookScript {
	return HookScript{Script: testHookScript, User: hookOwner, Timeout: time.Minute}
}

func newHookHost() *host.Fake {
	f := host.NewFake()
	f.AddUser(hookOwner)

	return f
}

func TestHook_Apply(t *testing.T) {
	f := newHookHost()
	h := NewHook(f, "post_install", HookScript{Script: testHookScript, User: hookOwner, Env: []string{"PORT=7878", "PASSWORD=hunter2"}, Timeout: time.Minute}, false)

	change, err := h.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionRun}, change)

	require.NoError(t, h.Apply(t.Context()))

	// The script runs with bash as the owner, with the environment the
	// recipe declares and no more.
	assert.Equal(t, []host.Command{{
		Name: "/bin/bash",
		Args: []string{"-c", testHookScript, "post_install"},
		Env:  []string{"HOME=/home/ze0s", "LC_ALL=C.UTF-8", "PATH=/usr/local/bin:/usr/bin:/bin", "PORT=7878", "PASSWORD=hunter2"},
		Dir:  "/home/ze0s",
		User: "ze0s",
	}}, f.Commands())

	change, err = h.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// State keeps nothing of a hook but its name, and nothing of its secrets.
	attrs, err := h.Attrs()
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(attrs))
}

func TestHook_Diff_Ran(t *testing.T) {
	f := newHookHost()
	h := NewHook(f, "post_install", testScript(), true)

	change, err := h.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
	assert.Empty(t, f.Commands())
}

// A script that fails says what it wrote to stderr, and not the script,
// which the command line holds.
func TestHook_Apply_Fails(t *testing.T) {
	f := newHookHost()
	f.OnRun(func(host.Command) (host.Result, error) {
		return host.Result{Stdout: "out\n", Stderr: "curl: (7) Failed to connect\n", ExitCode: 7}, nil
	})

	h := NewHook(f, "post_install", testScript(), false)

	err := h.Apply(t.Context())
	require.EqualError(t, err, "hook post_install exited 7: curl: (7) Failed to connect")

	change, err := h.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionRun}, change)
}

func TestHook_Apply_Timeout(t *testing.T) {
	f := newHookHost()

	var deadline time.Time

	h := NewHook(deadlineRecorder{f, &deadline}, "post_install", testScript(), false)

	before := time.Now()
	require.NoError(t, h.Apply(t.Context()))
	assert.WithinDuration(t, before.Add(time.Minute), deadline, 10*time.Second)
}

// A script that runs out of time is killed, which it exits of, and the error
// says what killed it.
func TestHook_Apply_Stopped(t *testing.T) {
	script := testScript()
	script.Timeout = 50 * time.Millisecond

	h := NewHook(untilDone{newHookHost()}, "post_install", script, false)
	require.EqualError(t, h.Apply(t.Context()), "hook post_install did not finish within 50ms")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := h.Apply(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualError(t, err, "hook post_install was stopped: context canceled")
}

// untilDone runs every command until its context ends, and then reports it
// killed, as host.Local does.
type untilDone struct {
	*host.Fake
}

func (u untilDone) Run(ctx context.Context, cmd host.Command) (host.Result, error) {
	<-ctx.Done()

	res := host.Result{ExitCode: -1}

	return res, &host.ExitError{Command: cmd, Result: res}
}

func TestHook_Output(t *testing.T) {
	h := NewHook(nil, "post_install", HookScript{Secrets: []string{"key", "", "keychain"}}, false)

	// A secret that holds another goes whole.
	assert.Equal(t, "got [secret] and [secret]", h.output("  got keychain and key\n"))

	// A secret goes as bash's trace quotes it, as JSON does, and as bash
	// quotes the JSON.
	h = NewHook(nil, "post_install", HookScript{Secrets: []string{`it's "a" \pw`}}, false)
	forms := []string{
		`it's "a" \pw`,
		`it'\''s "a" \pw`,
		`it\'s "a" \\pw`,
		`it's \"a\" \\pw`,
		`it'\''s \"a\" \\pw`,
		`it\'s \\"a\\" \\\\pw`,
	}
	assert.Equal(t, strings.TrimSuffix(strings.Repeat("[secret] ", len(forms)), " "), h.output(strings.Join(forms, " ")))

	// The end of a long stderr is what says what went wrong.
	long := h.output(strings.Repeat("a", 3000) + "é" + strings.Repeat("b", maxHookOutput-1))
	assert.Equal(t, "..."+strings.Repeat("b", maxHookOutput-1), long)
}

// deadlineRecorder keeps the deadline of the context a command runs with.
type deadlineRecorder struct {
	*host.Fake

	deadline *time.Time
}

func (d deadlineRecorder) Run(ctx context.Context, cmd host.Command) (host.Result, error) {
	*d.deadline, _ = ctx.Deadline()

	return d.Fake.Run(ctx, cmd)
}

func TestHook_Apply_UnknownUser(t *testing.T) {
	f := host.NewFake()
	h := NewHook(f, "post_install", testScript(), false)

	require.ErrorIs(t, h.Apply(t.Context()), host.ErrUserNotFound)
}

// A hook from state ran, and has no script to run again.
func TestLoadHook(t *testing.T) {
	h, err := LoadHook("post_install", []byte(`{}`))
	require.NoError(t, err)

	assert.Equal(t, KindHook, h.Kind())
	assert.Equal(t, "post_install", h.ID())
	assert.False(t, h.Stays(true))
	assert.False(t, h.Stays(false))

	change, err := h.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.EqualError(t, h.Apply(t.Context()), "hook post_install has no script to run")
	require.NoError(t, h.Delete(t.Context(), true))

	snapshot, err := h.Snapshot(t.Context())
	require.NoError(t, err)
	require.NoError(t, h.Restore(t.Context(), snapshot))
}
