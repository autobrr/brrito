// Package host is the machine brrito acts on. Local is the real one, and Fake is
// an in-memory stand-in with the same behavior for tests.
//
// Engine code reaches the machine through one of them and never through os,
// os/exec or os/user, so every resource can be tested without a machine.
//
// A missing path fails with an error that matches fs.ErrNotExist, and an
// existing one in the way with an error that matches fs.ErrExist.
package host

import (
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// ErrUserNotFound reports a user name the host does not know.
var ErrUserNotFound = errors.Sentinel("user not found")

// ErrNoAddress reports a machine with no route to other machines, and so no
// address they reach it at.
var ErrNoAddress = errors.Sentinel("no address")

// ErrLocked reports a lock that another holder has.
var ErrLocked = errors.Sentinel("locked")

// ErrNotFile is returned by OpenRegular for what is no regular file: a
// symlink, a directory, a pipe or a device.
var ErrNotFile = errors.Sentinel("not a regular file")

var errRelative = errors.Sentinel("path is not absolute")

// FileInfo describes a file, a directory or a symlink.
type FileInfo struct {
	// Mode holds the type bits and the permission bits.
	Mode fs.FileMode
	Size int64
	UID  int
	GID  int
}

func (i FileInfo) IsDir() bool {
	return i.Mode.IsDir()
}

func (i FileInfo) IsSymlink() bool {
	return i.Mode&fs.ModeSymlink != 0
}

type User struct {
	Name string
	UID  int
	GID  int
	Home string
	// Comment is the free text the host keeps about the user, which is a
	// person's full name or what a service user is for.
	Comment string
}

type Command struct {
	Name string
	Args []string
	// Env holds extra variables as KEY=value, added to brrito's own environment.
	// A command with a User gets Env alone.
	Env []string
	// Dir is the working directory. Empty means brrito's own.
	Dir string
	// User runs the command as this user, with its groups, in a process
	// group of its own, which ends with the command and with ctx. A process
	// that leaves the group, through setsid or a shell's job control, runs
	// on. Empty means brrito's own user.
	User string
}

func (c Command) String() string {
	return strings.Join(append([]string{c.Name}, c.Args...), " ")
}

// Result is what a command left behind.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// ExitError reports a command that ran and exited non-zero. Run returns it
// together with the Result, so a caller can treat an exit code as an answer.
// RunIsolated and RunContainer return it with the exit code alone, since
// the output is in their log.
type ExitError struct {
	Command Command
	Result  Result
}

func (e *ExitError) Error() string {
	stderr := strings.TrimSpace(e.Result.Stderr)

	// A command whose output went to a log has none here.
	if stderr == "" {
		return fmt.Sprintf("command '%s' exited %d", e.Command, e.Result.ExitCode)
	}

	return fmt.Sprintf("command '%s' exited %d: %s", e.Command, e.Result.ExitCode, stderr)
}

// cause drops the operation and path that os errors carry, because every
// wrap in this package names both already.
func cause(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}

	if linkErr, ok := errors.AsType[*os.LinkError](err); ok {
		return linkErr.Err
	}

	return err
}
