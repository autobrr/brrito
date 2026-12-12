package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The signal tests run the test binary again as a helper process. It sets up
// notifyContext as brrito does, and once that is canceled it stands in for an
// undo: it keeps writing to stdout until a write fails or a signal ends it.
const notifyHelperEnv = "BRRITO_NOTIFY_HELPER"

func TestNotifyContext_Helper(t *testing.T) {
	if os.Getenv(notifyHelperEnv) == "" {
		t.Skip("the helper process of TestNotifyContext")
	}

	ctx, stop := notifyContext()
	defer stop()

	fmt.Fprintln(os.Stdout, "ready")

	<-ctx.Done()

	fmt.Fprintln(os.Stderr, "canceled")

	for {
		if _, err := fmt.Fprintln(os.Stdout, "undoing"); err != nil {
			fmt.Fprintln(os.Stderr, "write failed:", err)

			return
		}

		time.Sleep(10 * time.Millisecond)
	}
}

type notifyHelper struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr *bufio.Scanner
}

// startNotifyHelper starts the helper and returns once its signals are set up.
func startNotifyHelper(t *testing.T) *notifyHelper {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	//nolint:gosec // G204: it runs this test binary again, as the helper.
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNotifyContext_Helper$")
	cmd.Env = append(os.Environ(), notifyHelperEnv+"=1")

	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)

	stderr, err := cmd.StderrPipe()
	require.NoError(t, err)

	require.NoError(t, cmd.Start())

	ready := bufio.NewReader(stdout)

	line, err := ready.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "ready\n", line)

	return &notifyHelper{cmd: cmd, stdout: stdout, stderr: bufio.NewScanner(stderr)}
}

// says reads the helper's stderr up to its next line.
func (h *notifyHelper) says(t *testing.T) string {
	t.Helper()

	require.True(t, h.stderr.Scan(), "the helper ended without a word")

	return h.stderr.Text()
}

func (h *notifyHelper) signal(t *testing.T, sig os.Signal) {
	t.Helper()

	require.NoError(t, h.cmd.Process.Signal(sig))
}

// A closed SSH session sends a hangup. It has to cancel, so the apply undoes
// what it changed, and not end brrito in the middle of it.
func TestNotifyContext_Hangup(t *testing.T) {
	h := startNotifyHelper(t)
	go func() { _, _ = io.Copy(io.Discard, h.stdout) }()

	h.signal(t, syscall.SIGHUP)
	assert.Equal(t, "canceled", h.says(t))

	require.NoError(t, h.cmd.Process.Kill())
	_ = h.cmd.Wait()
}

// A second Ctrl-C ends brrito at once, while the first one's undo runs.
func TestNotifyContext_SecondSignal(t *testing.T) {
	// A process keeps a signal ignored that it was started with ignored, as
	// a background job of a script is.
	if signal.Ignored(os.Interrupt) {
		t.Skip("the tests run with SIGINT ignored, and so would the helper")
	}

	h := startNotifyHelper(t)
	go func() { _, _ = io.Copy(io.Discard, h.stdout) }()

	h.signal(t, os.Interrupt)
	assert.Equal(t, "canceled", h.says(t))

	h.signal(t, os.Interrupt)

	exitErr, ok := errors.AsType[*exec.ExitError](h.cmd.Wait())
	require.True(t, ok, "the helper ended on its own")

	status, ok := exitErr.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	assert.True(t, status.Signaled())
	assert.Equal(t, syscall.SIGINT, status.Signal())
}

// brrito piped into head loses its stdout early. The writes after that fail,
// and the undo goes on.
func TestNotifyContext_ClosedStdout(t *testing.T) {
	h := startNotifyHelper(t)
	require.NoError(t, h.stdout.Close())

	h.signal(t, syscall.SIGTERM)
	assert.Equal(t, "canceled", h.says(t))
	assert.Contains(t, h.says(t), "write failed: write /dev/stdout: broken pipe")

	_ = h.cmd.Wait()

	// Under -cover the helper exits 2, since the test binary cannot write its
	// coverage report to the closed stdout either. What counts is that no
	// signal ended it.
	require.NotNil(t, h.cmd.ProcessState)

	status, ok := h.cmd.ProcessState.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	assert.False(t, status.Signaled(), "the helper was ended by %s", status.Signal())
}
