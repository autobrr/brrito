package host

import (
	"context"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/autobrr/brrito/pkg/errors"

	"golang.org/x/sys/unix"
)

// The two ways a build runs a recipe's script: as a transient unit of
// systemd, and in a container of a builder image. Both write the script's
// output to a log file, which never passes through brrito's memory, since a
// compile can print for half an hour. Neither gives the script a network.

// ErrNoImage reports an image a run needs that the machine's container
// storage does not hold. A run pulls nothing.
var ErrNoImage = errors.Sentinel("image is not in container storage")

// ErrKilled reports a command that a signal ended, such as the kernel's when
// the machine ran out of memory.
var ErrKilled = errors.Sentinel("killed by a signal")

// ErrNotIsolated reports a machine where systemd did not give a unit the
// sandbox it was asked for. In a system container that may not make a
// network namespace or mount over /run, systemd leaves out PrivateNetwork
// or TemporaryFileSystem and starts the unit anyway. RunIsolated then runs
// nothing.
var ErrNotIsolated = errors.Sentinel("systemd did not isolate the unit")

const (
	// buildPoll is how often RunIsolated asks systemd whether the unit ended.
	// A build takes minutes, and an end seen a second late costs nothing.
	defaultBuildPoll = time.Second

	// isolatedStopTimeout is the unit's TimeoutStopSec. It covers the wait
	// between SIGTERM and SIGKILL, and then the chown that hands the work
	// directory back to root, which systemd holds to the same limit.
	isolatedStopTimeout = 30 * time.Second

	// containerStopTime is how many seconds Podman waits for a container to
	// end on SIGTERM before it sends SIGKILL.
	containerStopTime = 10

	// cleanupTimeout bounds stopping a unit or removing a container once
	// the run's own context has ended.
	cleanupTimeout = 2 * time.Minute

	// defaultStateRetry is how long RunIsolated goes on asking systemd about
	// its unit when systemd does not answer. A daemon-reexec, which an
	// upgrade of systemd or of libc makes, closes systemd's socket for a
	// moment, and a build of half an hour must not fail on it.
	defaultStateRetry = 30 * time.Second

	systemdRun = "systemd-run"

	// fileCapabilities is the attribute that gives a program capabilities.
	fileCapabilities = "security.capability"

	// isolationCheck is the name the unit's check of its own sandbox runs
	// under, by which brrito finds it in systemctl show.
	isolationCheck = "brrito-isolation"

	// defaultMachineProcess is the process whose namespaces are the
	// machine's: systemd's, which a unit leaves unless it is isolated.
	defaultMachineProcess = "/proc/1"
)

// sandbox is what isolates a unit of RunIsolated, beyond the user of its own
// that DynamicUser gives it and the one path it may write.
var sandbox = []string{
	"PrivateNetwork=yes",
	"ProtectSystem=strict",
	"ProtectHome=yes",
	"TemporaryFileSystem=/run:ro",
}

// isolationScript runs in the unit before anything else, as the unit's user
// and in its sandbox, and fails the unit when the sandbox is not there:
// systemd 249 to 259 may each leave out a part of it in a system container
// without failing, and say so only in the journal. $1 and $2 are the
// machine's network and mount namespaces, $3 the unit's RuntimeDirectory,
// which is on the machine's /run, where TemporaryFileSystem puts a /run of
// the unit's own. It sets its own PATH, as the run's Env reaches it too,
// and a value it could not read fails it rather than differing. It exits
// isolationRefused for a sandbox that is not there, and anything else when
// it could not tell. It goes to systemd-run in single quotes, so it holds
// no single quote and no backslash, and its $ are doubled for systemd.
const isolationScript = `PATH=/usr/bin:/bin; ` +
	`n=$$(readlink /proc/self/ns/net) && m=$$(readlink /proc/self/ns/mnt) && ` +
	`r=$$(stat -c %d /run) && d=$$(stat -c %d /run/$$3) && [ -n "$$n" ] && [ -n "$$m" ] && [ -n "$$r" ] && [ -n "$$d" ] || exit 1; ` +
	`[ "$$n" != "$$1" ] || { echo "brrito: the network of the machine is not hidden" >&2; exit 3; }; ` +
	`[ "$$m" != "$$2" ] || { echo "brrito: the mounts of the machine are not hidden" >&2; exit 3; }; ` +
	`[ "$$r" != "$$d" ] || { echo "brrito: /run of the machine is not hidden" >&2; exit 3; }`

// hiddenPaths are what the unit of RunIsolated sees as something else: its
// own empty /tmp and /var/tmp, from the PrivateTmp that DynamicUser implies,
// and nothing where ProtectHome hides homes. A work directory or a program
// there is not found in the unit, which fails before it runs anything.
var hiddenPaths = []string{"/tmp", "/var/tmp", "/home", "/root", "/run/user"}

// Characters a path, a unit or a container name may hold here. systemd-run
// splits a property's value at whitespace and reads quotes, a backslash, a
// percent sign and a dollar sign in it, and the names go into those values.
var (
	buildPathPattern = regexp.MustCompile(`^/[A-Za-z0-9._+@/-]*$`)
	// A run stops a unit or removes a container of its name first, so the
	// name is one of brrito's and no unit or container of the admin's.
	unitNamePattern      = regexp.MustCompile(`^brrito-[A-Za-z0-9_.-]*\.service$`)
	containerNamePattern = regexp.MustCompile(`^brrito-[A-Za-z0-9_.-]*$`)
	envNamePattern       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	pinnedImagePattern   = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)

	// isolationFailed is the end of the check's line in systemctl show when
	// it found the sandbox missing. Its own exit code tells that from a
	// check that could not run, which systemd ends with one of 200 and up.
	isolationFailed = regexp.MustCompile(`; code=exited ; status=3 }$`)
)

// IsolatedRun is a command run as a transient unit of systemd: as a user
// systemd makes for the run alone, with no network but loopback, and with
// every path read-only but Dir. Home directories are hidden from it, its
// /tmp is its own, and so is its /run, which holds the sockets of the
// machine's services: systemd-resolved's alone would let it resolve names
// through the network it does not have. The unit checks its sandbox before
// the command runs, and a machine where systemd leaves part of it out runs
// nothing.
type IsolatedRun struct {
	// Unit names the transient unit, such as brrito-build.service. It starts
	// with brrito-. A unit of that name left by a run brrito did not see
	// end, because brrito was killed, is stopped first.
	Unit string
	// Command is the program, by its absolute path, and its arguments. The
	// arguments reach the program as they are, as RunIsolated escapes what
	// systemd would read in them.
	Command []string
	// Env holds variables as KEY=value, added to the few systemd gives a
	// service, such as PATH and USER. brrito's own environment does not
	// reach the command, and systemd sets no HOME for a dynamic user.
	Env []string
	// Dir is the working directory and the one path the command can write.
	// It and everything in it belong to the run's user while the command
	// runs, and to root again once it ends, however it ends, with no mode
	// bit that lets others write or that sets an id. Every directory above
	// it must be searchable by other users, and it cannot be in /tmp,
	// /var/tmp or a home, which the unit does not see. Nothing in it may
	// have a hard link, which would hand the run a file outside it.
	Dir string
	// Log is the file the command's output and errors are appended to. It
	// is created when missing, and cannot be in Dir: systemd opens it as
	// root, and would follow a symlink the command put there.
	Log string
}

// ContainerRun is a command run as root in a container of an image, with
// Dir mounted at the same path.
type ContainerRun struct {
	// Container names the container. It starts with brrito-. A container of
	// that name left by a run brrito did not see end is removed first.
	Container string
	// Image is the image's reference with its digest. It must be in the
	// machine's container storage already: a run never pulls.
	Image string
	// Command is the program inside the image, by its absolute path, and its
	// arguments. It replaces the image's entrypoint and command.
	Command []string
	// Env holds variables as KEY=value, added to the image's own.
	Env []string
	// Dir is mounted read-write at the same path in the container, where it
	// is the working directory. It is the only path of the machine the
	// container sees. Once the command ends, it and everything in it belong
	// to root with no mode bit that lets others write or that sets an id:
	// root in the container can make a program setuid root on the machine.
	Dir string
	// Network puts the container on the host's network, as M3 runs an app's
	// container, which needs no firewall tool. A build runs with no network
	// but loopback. The setup before it, which installs the builder's
	// packages from the image's package manager, runs with it.
	Network bool
	// Log is the file the command's output and errors are appended to. It
	// is created when missing, and cannot be in Dir.
	Log string
}

// RunIsolated runs a command as a transient unit and waits for it to end.
// A command that exits non-zero returns an *ExitError, one a signal ended
// an error that matches ErrKilled. Its output is in the log either way. A
// unit systemd did not isolate returns an error that matches
// ErrNotIsolated, before the command runs.
//
// The unit's ExecStopPost hands the tree back to root, and so does brrito
// once the unit is gone, which also takes away what the command left to
// other users. The unit's is for a brrito that was killed, and brrito's for
// an ExecStopPost that failed or ran out of time.
//
// When ctx ends, the unit is stopped: SIGTERM, then SIGKILL to whatever is
// left of it 30 seconds later. A deadline on ctx is also the unit's
// RuntimeMaxSec, so systemd stops it when brrito is gone. A unit whose
// brrito was killed without a deadline runs to its end, and the next run of
// the same unit stops it.
//
// It needs no D-Bus: systemd-run --wait and --pipe do, so it polls the
// unit's state over systemd's own socket instead.
func (l *Local) RunIsolated(ctx context.Context, run IsolatedRun) (err error) {
	if err := run.check(); err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	if err := l.checkIsolated(run); err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	if err := l.endUnit(ctx, run.Unit); err != nil {
		return errors.Wrap(err, "could not stop earlier unit: %s", run.Unit)
	}

	args, err := l.systemdRunArgs(ctx, run)
	if err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	// Whatever happens from here, the unit ends and leaves nothing loaded,
	// and the tree is root's. A tree the unit may still write is not walked.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()

		if endErr := l.endUnit(cleanup, run.Unit); endErr != nil {
			err = errors.Join(err, errors.Wrap(endErr, "could not stop unit: %s", run.Unit))

			return
		}

		if handErr := l.handBack(run.Dir); handErr != nil {
			err = errors.Join(err, handErr)
		}
	}()

	if _, err := l.Run(ctx, Command{Name: systemdRun, Args: args}); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return errors.Wrap(ctxErr, "could not run in unit: %s", run.Unit)
		}

		// A unit that systemd made and could not start says so in its state,
		// and why in the journal. systemd-run says neither with --quiet.
		if state, stateErr := l.transientState(ctx, run.Unit); stateErr == nil && state.active == UnitFailed {
			_, err = state.outcome(run)
			// The check of the sandbox says in the log what it found.
			if state.notIsolated {
				return err
			}
		}

		return errors.Wrap(err, "could not start unit %s, journalctl --unit=%s says why", run.Unit, run.Unit)
	}

	return l.waitUnit(ctx, run)
}

// waitUnit waits for the command of a unit RunIsolated started to end, or
// for ctx to.
func (l *Local) waitUnit(ctx context.Context, run IsolatedRun) error {
	ticker := time.NewTicker(l.buildPoll)
	defer ticker.Stop()

	var unanswered time.Time

	for {
		state, err := l.transientState(ctx, run.Unit)

		switch {
		case ctx.Err() != nil:
			return errors.Wrap(ctx.Err(), "could not run in unit: %s", run.Unit)
		case err != nil && unanswered.IsZero():
			unanswered = time.Now()
		case err != nil && time.Since(unanswered) > l.stateRetry:
			return err
		case err == nil:
			unanswered = time.Time{}

			if done, err := state.outcome(run); done {
				return err
			}
		}

		select {
		case <-ctx.Done():
			return errors.Wrap(ctx.Err(), "could not run in unit: %s", run.Unit)
		case <-ticker.C:
		}
	}
}

// transientState is what systemd says of a unit RunIsolated started.
type transientState struct {
	loaded bool
	active string
	sub    string
	result string
	// code says how the command ended, in waitid's terms: 1 it exited, 2 a
	// signal killed it, 3 one killed it and it dumped core. 0 is a command
	// that never ran. status is the exit status or the signal.
	code   int
	status int
	// notIsolated is the unit's check of its sandbox failing.
	notIsolated bool
}

// What ExecMainCode holds, from waitid.
const (
	cldExited = 1
	cldKilled = 2
	cldDumped = 3
)

// outcome says whether the command ended, and how.
func (s transientState) outcome(run IsolatedRun) (bool, error) {
	command := Command{Name: run.Command[0], Args: run.Command[1:]}

	switch {
	// RemainAfterExit keeps a unit whose command succeeded as active and
	// exited, until the stop that hands the directory back.
	case s.active == UnitActive && s.sub == "exited":
		return true, nil
	case s.active == UnitFailed:
		switch s.code {
		case cldExited:
			err := &ExitError{Command: command, Result: Result{ExitCode: s.status}}

			return true, errors.Wrap(err, "command of unit %s failed, its output is in %s", run.Unit, run.Log)
		case cldKilled, cldDumped:
			return true, errors.Wrap(ErrKilled, "command '%s' of unit %s ended by signal %d with result %s, its output is in %s",
				command, run.Unit, s.status, s.result, run.Log)
		default:
			if s.notIsolated {
				return true, errors.Wrap(ErrNotIsolated, "unit %s was not given its sandbox, so its command did not run, %s says which part it lacks",
					run.Unit, run.Log)
			}

			return true, errors.New("unit %s failed with result %s before its command ran", run.Unit, s.result)
		}
	// Nothing of brrito's stops the unit before the command ends, and a unit
	// whose command ended stays loaded.
	case !s.loaded || s.active == UnitInactive:
		return true, errors.New("unit %s was stopped before its command ended", run.Unit)
	default:
		return false, nil
	}
}

func (l *Local) transientState(ctx context.Context, unit string) (transientState, error) {
	res, err := l.Run(ctx, Command{
		Name: "systemctl",
		Args: []string{"show", "--property=LoadState,ActiveState,SubState,Result,ExecMainCode,ExecMainStatus,ExecStartPre", unit},
	})
	if err != nil {
		return transientState{}, errors.Wrap(err, "could not read state of unit: %s", unit)
	}

	var state transientState

	for line := range strings.SplitSeq(res.Stdout, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")

		switch key {
		case "LoadState":
			state.loaded = value == "loaded"
		case "ActiveState":
			state.active = value
		case "SubState":
			state.sub = value
		case "Result":
			state.result = value
		case "ExecMainCode":
			state.code, _ = strconv.Atoi(value)
		case "ExecMainStatus":
			state.status, _ = strconv.Atoi(value)
		case "ExecStartPre":
			// One line for each command, such as { path=/bin/sh ;
			// argv[]=/bin/sh -c ... brrito-isolation ... ; code=exited ;
			// status=3 }.
			if strings.Contains(value, " "+isolationCheck+" ") {
				state.notIsolated = isolationFailed.MatchString(value)
			}
		}
	}

	return state, nil
}

// EndIsolated stops a unit of RunIsolated that a killed brrito left running,
// and has systemd forget it. It does nothing when systemd holds no unit of
// the name. RunIsolated does the same before it starts one, which is too
// late for a caller that fills the work directory first: the unit left
// behind may still write there.
func (l *Local) EndIsolated(ctx context.Context, unit string) error {
	if !unitNamePattern.MatchString(unit) {
		return errors.New("could not stop unit: unit name is not one a run can take: '%s'", unit)
	}

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not stop unit: %s", unit)
	}

	if err := l.endUnit(ctx, unit); err != nil {
		return errors.Wrap(err, "could not stop unit: %s", unit)
	}

	return nil
}

// EndContainer removes a container of RunContainer that a killed brrito
// left running, as EndIsolated stops a unit. It does nothing when no
// container has the name, and returns an error that matches ErrNoPodman on
// a machine without Podman, which has no container either.
func (l *Local) EndContainer(ctx context.Context, name string) error {
	if !containerNamePattern.MatchString(name) {
		return errors.New("could not remove container: container name is not one a run can take: '%s'", name)
	}

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not remove container: %s", name)
	}

	if err := l.removeContainer(ctx, name); err != nil {
		return errors.Wrap(err, "could not remove container: %s", name)
	}

	return nil
}

// endUnit stops a unit RunIsolated started and has systemd forget it. It
// does nothing for a unit systemd does not hold. It asks again while
// systemd does not answer, as waitUnit does.
func (l *Local) endUnit(ctx context.Context, unit string) error {
	start := time.Now()

	for {
		err := l.endUnitOnce(ctx, unit)
		if err == nil || time.Since(start) > l.stateRetry {
			return err
		}

		select {
		case <-ctx.Done():
			return err
		case <-time.After(l.buildPoll):
		}
	}
}

func (l *Local) endUnitOnce(ctx context.Context, unit string) error {
	state, err := l.transientState(ctx, unit)
	if err != nil || !state.loaded {
		return err
	}

	// A stop waits for the unit's ExecStopPost, which hands the directory
	// back to root.
	if state.active != UnitInactive && state.active != UnitFailed {
		if err := l.StopUnit(ctx, unit); err != nil {
			return err
		}

		if state, err = l.transientState(ctx, unit); err != nil || !state.loaded {
			return err
		}
	}

	// A unit that failed stays until this, and one that ended well goes by
	// itself.
	if state.active == UnitFailed {
		return l.ResetFailedUnit(ctx, unit)
	}

	return nil
}

// systemdRunArgs is the command line of systemd-run for the run.
//
// DynamicUser gives the command a user that exists while the unit does,
// and implies PrivateTmp, RemoveIPC, NoNewPrivileges and RestrictSUIDSGID.
// No other user can write the work directory, and systemd does not hand it
// over as it does the directories of StateDirectory and the like, which it
// keeps under /var/lib/private and the like. So the unit does it itself:
// ExecStartPre with + runs as root, outside the sandbox, and gives the tree
// to the owner of the unit's RuntimeDirectory, which systemd makes for the
// dynamic user. ExecStopPost gives it back to root, after every process of
// the unit is gone, so no file outlives the user that owned it. chown -R
// changes a symlink itself and follows none.
//
// RemainAfterExit keeps a unit whose command succeeded until RunIsolated
// has seen it, and stops it. A unit whose command failed stays failed until
// a reset. Neither is collected before brrito reads how it ended.
//
// The first ExecStartPre is the check of the sandbox, which runs in it, so
// the tree is handed over only to a unit that is isolated.
func (l *Local) systemdRunArgs(ctx context.Context, run IsolatedRun) ([]string, error) {
	runtimeDir := strings.TrimSuffix(run.Unit, serviceSuffix)

	network, err := os.Readlink(filepath.Join(l.machineProcess, "ns", "net"))
	if err != nil {
		return nil, errors.Wrap(err, "could not read the machine's network namespace")
	}

	mounts, err := os.Readlink(filepath.Join(l.machineProcess, "ns", "mnt"))
	if err != nil {
		return nil, errors.Wrap(err, "could not read the machine's mount namespace")
	}

	args := []string{
		"--unit=" + run.Unit,
		"--quiet",
		"--description=brrito: " + path.Base(run.Command[0]),
		// exec makes the start fail when the program cannot be run.
		"--property=Type=exec",
		"--property=DynamicUser=yes",
	}

	for _, property := range l.sandbox {
		args = append(args, "--property="+property)
	}

	args = append(args,
		"--property=ReadWritePaths="+run.Dir,
		"--property=WorkingDirectory="+run.Dir,
		"--property=RuntimeDirectory="+runtimeDir,
		"--property=ExecStartPre=/bin/sh -c '"+isolationScript+"' "+isolationCheck+" "+network+" "+mounts+" "+runtimeDir,
		"--property=ExecStartPre=+/bin/chown -R --reference=/run/"+runtimeDir+" "+run.Dir,
		"--property=ExecStopPost=+/bin/chown -R 0:0 "+run.Dir,
		"--property=RemainAfterExit=yes",
		"--property=TimeoutStopSec="+strconv.Itoa(int(isolatedStopTimeout.Seconds())),
		// Errors go where the output goes, as StandardError inherits it.
		"--property=StandardInput=null",
		"--property=StandardOutput=append:"+run.Log,
	)

	if deadline, ok := ctx.Deadline(); ok {
		seconds, err := secondsUntil(deadline)
		if err != nil {
			return nil, err
		}

		args = append(args, "--property=RuntimeMaxSec="+strconv.Itoa(seconds))
	}

	// systemd reads no specifiers and no variables in a value of --setenv.
	for _, env := range run.Env {
		args = append(args, "--setenv="+env)
	}

	args = append(args, "--", run.Command[0])

	for _, arg := range run.Command[1:] {
		args = append(args, escapeExecArg(arg))
	}

	return args, nil
}

// escapeExecArg keeps systemd from reading an argument of a transient
// unit's command. Every systemd brrito supports, 249 to 259, turns $$ into
// $, and expands ${NAME} and a word that is $NAME, in the arguments
// systemd-run hands it. It leaves backslashes, quotes and specifiers there
// as they are.
func escapeExecArg(arg string) string {
	return strings.ReplaceAll(arg, "$", "$$")
}

// secondsUntil rounds the time to a deadline up to whole seconds, so that
// the backstop systemd or Podman holds ends no earlier than ctx does.
func secondsUntil(deadline time.Time) (int, error) {
	left := time.Until(deadline)
	if left <= 0 {
		return 0, context.DeadlineExceeded
	}

	return int(math.Ceil(left.Seconds())), nil
}

// check holds a run to what the call can pass to systemd as it is.
func (run IsolatedRun) check() error {
	if !unitNamePattern.MatchString(run.Unit) {
		return errors.New("unit name is not one a run can take: '%s'", run.Unit)
	}

	if err := checkCommand(run.Command); err != nil {
		return err
	}

	// systemd-run looks the program up itself, by the name it is given, so
	// the program's path is not escaped and must need no escape.
	if err := checkBuildPath(run.Command[0]); err != nil {
		return err
	}

	if err := checkEnv(run.Env); err != nil {
		return err
	}

	return checkDirAndLog(run.Dir, run.Log)
}

// check holds a run to what the call can pass to Podman as it is.
func (run ContainerRun) check() error {
	if !containerNamePattern.MatchString(run.Container) {
		return errors.New("container name is not one a run can take: '%s'", run.Container)
	}

	if !pinnedImagePattern.MatchString(run.Image) {
		return errors.New("image is not pinned by digest: '%s'", run.Image)
	}

	if err := checkCommand(run.Command); err != nil {
		return err
	}

	if err := checkEnv(run.Env); err != nil {
		return err
	}

	return checkDirAndLog(run.Dir, run.Log)
}

func checkDirAndLog(dir, log string) error {
	if err := checkBuildPath(dir); err != nil {
		return err
	}

	if err := checkBuildPath(log); err != nil {
		return err
	}

	if log == dir || strings.HasPrefix(log, dir+"/") {
		return errors.New("log is in the work directory, where the command could put a symlink in its place: %s", log)
	}

	return nil
}

func checkCommand(command []string) error {
	if len(command) == 0 {
		return errors.New("command is empty")
	}

	if !path.IsAbs(command[0]) || path.Clean(command[0]) != command[0] {
		return errors.New("program is not an absolute path: '%s'", command[0])
	}

	for _, arg := range command {
		if strings.ContainsRune(arg, 0) {
			return errors.New("argument holds a NUL: '%s'", arg)
		}
	}

	return nil
}

func checkEnv(env []string) error {
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")

		switch {
		case !ok || !envNamePattern.MatchString(name):
			return errors.New("variable is not KEY=value: '%s'", entry)
		case strings.ContainsAny(value, "\x00\n"):
			return errors.New("value of variable holds a NUL or a line break: %s", name)
		}
	}

	return nil
}

// checkBuildPath refuses a path that is not absolute and clean, one with a
// character systemd-run would read, and the root, which a recursive chown
// must never be given.
func checkBuildPath(name string) error {
	if name == "/" || path.Clean(name) != name || !buildPathPattern.MatchString(name) {
		return errors.New("path is not one a run can take: '%s'", name)
	}

	return nil
}

// buildFS is what the checks before a run need of the machine.
type buildFS interface {
	Stat(name string) (FileInfo, error)
	Lstat(name string) (FileInfo, error)
}

// checkWorkDir requires dir to be a directory and not a symlink, since
// systemd and Podman would follow one, and chown -R would not.
func checkWorkDir(h buildFS, dir string) error {
	info, err := h.Lstat(dir)
	if err != nil {
		return err //nolint:wrapcheck // The callers wrap it with the unit or the container.
	}

	if !info.IsDir() {
		return errors.Wrap(syscall.ENOTDIR, "work directory: %s", dir)
	}

	return nil
}

// checkSearchable requires every directory above dir to let other users
// through. A dynamic user is another user, and systemd fails the unit on
// the way into its working directory otherwise.
func checkSearchable(h buildFS, dir string) error {
	for parent := path.Dir(dir); ; parent = path.Dir(parent) {
		info, err := h.Stat(parent)
		if err != nil {
			return err //nolint:wrapcheck // As in checkWorkDir.
		}

		if info.Mode.Perm()&0o001 == 0 {
			return errors.Wrap(fs.ErrPermission, "directory is not searchable by other users: %s", parent)
		}

		if parent == "/" {
			return nil
		}
	}
}

// checkLog requires the log's directory to be there, and the log to be a
// regular file when it is.
func checkLog(h buildFS, log string) error {
	if _, err := h.Stat(path.Dir(log)); err != nil {
		return err //nolint:wrapcheck // As in checkWorkDir.
	}

	info, err := h.Lstat(log)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err //nolint:wrapcheck // As in checkWorkDir.
	case !info.Mode.IsRegular():
		return errors.Wrap(ErrNotFile, "log: %s", log)
	default:
		return nil
	}
}

// checkProgram requires the program to be a regular file that other users
// may run, as the dynamic user is another user.
func checkProgram(h buildFS, program string) error {
	info, err := h.Stat(program)
	if err != nil {
		return err //nolint:wrapcheck // As in checkWorkDir.
	}

	if !info.Mode.IsRegular() || info.Mode.Perm()&0o001 == 0 {
		return errors.Wrap(fs.ErrPermission, "program is not one other users can run: %s", program)
	}

	return nil
}

// checkVisible refuses a path the unit of RunIsolated does not see.
func checkVisible(hidden []string, name string) error {
	for _, dir := range hidden {
		if name == dir || strings.HasPrefix(name, dir+"/") {
			return errors.New("path is in %s, which a unit of its own does not see: %s", dir, name)
		}
	}

	return nil
}

func (l *Local) checkIsolated(run IsolatedRun) error {
	if err := checkVisible(l.hiddenPaths, run.Dir); err != nil {
		return err
	}

	if err := checkVisible(l.hiddenPaths, run.Command[0]); err != nil {
		return err
	}

	if err := checkWorkDir(l, run.Dir); err != nil {
		return err
	}

	if err := checkSearchable(l, run.Dir); err != nil {
		return err
	}

	if err := checkProgram(l, run.Command[0]); err != nil {
		return err
	}

	if err := checkLog(l, run.Log); err != nil {
		return err
	}

	return checkHardLinks(run.Dir)
}

// checkHardLinks refuses a tree with a file that has another name. The
// chown that hands the tree to the run's user changes the file, and so
// whatever other name it has outside the tree. The kernel keeps the run
// from making a hard link of its own to a file it does not own.
func checkHardLinks(dir string) error {
	//nolint:wrapcheck // Each error the walk returns is wrapped inside it.
	return filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return errors.Wrap(cause(err), "could not read work directory: %s", name)
		}

		if entry.IsDir() {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return errors.Wrap(cause(err), "could not read work directory: %s", name)
		}

		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 {
			return errors.New("file in the work directory has another name, which the run would be given too: %s", name)
		}

		return nil
	})
}

// handBack makes everything in dir root's, and takes from it the mode bits
// that let other users write and that set an id, and file capabilities. A
// build can leave all of them, on purpose or not, and the tree is in
// /var/cache, where every user passes through, until the store takes what
// it needs. os.Root keeps every change inside the tree, whatever a symlink
// in it says.
func (l *Local) handBack(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.Wrap(cause(err), "could not hand work directory back to root: %s", dir)
	}

	defer func() { _ = root.Close() }()

	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if err := root.Lchown(name, l.buildOwner, l.buildOwner); err != nil {
			return cause(err)
		}

		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return errors.Wrap(cause(err), "could not stat: %s", name)
		}

		mode := info.Mode()
		perm := mode.Perm() &^ 0o022

		if perm != mode.Perm() || mode&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			if err := root.Chmod(name, perm); err != nil {
				return cause(err)
			}
		}

		if mode.IsRegular() {
			return dropCapabilities(root, name)
		}

		return nil
	})
	if err != nil {
		return errors.Wrap(cause(err), "could not hand work directory back to root: %s", dir)
	}

	return nil
}

// dropCapabilities takes file capabilities from a regular file. chown
// drops them already, and this says so plainly.
func dropCapabilities(root *os.Root, name string) error {
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return cause(err)
	}

	defer func() { _ = file.Close() }()

	fd := int(file.Fd())

	if _, err := unix.Fgetxattr(fd, fileCapabilities, nil); err != nil {
		return nil //nolint:nilerr // No capabilities, or no attributes at all.
	}

	if err := unix.Fremovexattr(fd, fileCapabilities); err != nil {
		return errors.Wrap(err, "could not remove capabilities: %s", name)
	}

	return nil
}

// systemBusSocket is where sd-bus finds D-Bus's system bus when
// DBUS_SYSTEM_BUS_ADDRESS names none.
const systemBusSocket = "/run/dbus/system_bus_socket"

// SystemBusUnit is the socket unit of the dbus package, which opens the bus
// and starts the daemon at its first use. Debian's package starts neither
// when it is installed, so a machine that just got dbus has no bus until
// the next boot, or until this unit starts.
const SystemBusUnit = "dbus.socket"

// SystemBus reports whether the machine has D-Bus's system bus. RunContainer
// needs it: a plain podman run as root asks systemd for the container's
// scope over D-Bus, and without the bus crun fails with "cannot open
// sd-bus" and exit 127. A unit made from a Quadlet file needs no bus.
//
// It looks for the socket of each address DBUS_SYSTEM_BUS_ADDRESS gives, or
// of the default one, and does not connect to it: a socket that a stopped
// dbus.socket left behind counts as a bus. An address that is no unix path
// counts as one too, since there is nothing to look at.
func (l *Local) SystemBus() (bool, error) {
	address := os.Getenv("DBUS_SYSTEM_BUS_ADDRESS")
	if address == "" {
		address = "unix:path=" + systemBusSocket
	}

	// sd-bus tries the addresses in turn.
	for one := range strings.SplitSeq(address, ";") {
		rest, ok := strings.CutPrefix(one, "unix:path=")
		if !ok {
			return true, nil
		}

		// Keys may follow the path.
		socket, _, _ := strings.Cut(rest, ",")

		info, err := os.Stat(socket)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, errors.Wrap(cause(err), "could not look for the system bus: %s", socket)
		}

		if err == nil && info.Mode()&fs.ModeSocket != 0 {
			return true, nil
		}
	}

	return false, nil
}

// RunContainer runs a command in a container of an image and waits for it
// to end. A command that exits non-zero returns an *ExitError. Podman exits
// 125 for an error of its own, which is in the log with the output, and
// 128 and the signal for a command a signal ended, the kernel's when the
// machine ran out of memory included.
//
// When ctx ends, the container is removed: SIGTERM, then SIGKILL ten
// seconds later. A kill of podman run alone would leave it running. A
// deadline on ctx is also the container's --timeout, so Podman ends it when
// brrito is gone.
func (l *Local) RunContainer(ctx context.Context, run ContainerRun) error {
	if err := run.check(); err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	if err := checkWorkDir(l, run.Dir); err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	if err := checkLog(l, run.Log); err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	exists, err := l.ImageExists(ctx, run.Image)
	if err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	if !exists {
		return errors.Wrap(ErrNoImage, "could not run in container %s: %s", run.Container, run.Image)
	}

	if err := l.removeContainer(ctx, run.Container); err != nil {
		return errors.Wrap(err, "could not remove earlier container: %s", run.Container)
	}

	args, err := run.podmanArgs(ctx)
	if err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	log, err := os.OpenFile(run.Log, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return errors.Wrap(cause(err), "could not open log: %s", run.Log)
	}

	defer func() { _ = log.Close() }()

	//nolint:gosec // G204: running the caller's command is what RunContainer is for.
	c := exec.CommandContext(ctx, l.podman, args...)
	// A file and not a buffer: podman writes to the log itself.
	c.Stdout = log
	c.Stderr = log
	c.Cancel = func() error {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()

		// Best effort: the kill below ends podman run either way, and the
		// next run of the same name removes what is left.
		_ = l.removeContainer(cleanup, run.Container)

		return c.Process.Kill()
	}

	err = c.Run()

	// The container is gone by now, also after a cancel, which removed it.
	if handErr := l.handBack(run.Dir); handErr != nil {
		return errors.Join(containerErr(ctx, run, err), handErr)
	}

	return containerErr(ctx, run, err)
}

// containerErr is what RunContainer makes of how podman run ended.
func containerErr(ctx context.Context, run ContainerRun, err error) error {
	switch {
	case ctx.Err() != nil:
		return errors.Wrap(ctx.Err(), "could not run in container: %s", run.Container)
	case err == nil:
		return nil
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		err := &ExitError{
			Command: Command{Name: run.Command[0], Args: run.Command[1:]},
			Result:  Result{ExitCode: exitErr.ExitCode()},
		}

		return errors.Wrap(err, "command of container %s failed, its output is in %s", run.Container, run.Log)
	}

	if errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(ErrNoPodman, "could not run in container: %s", run.Container)
	}

	return errors.Wrap(err, "could not run in container: %s", run.Container)
}

// podmanArgs is the command line of podman for the run.
//
// The log driver is none, since Podman would otherwise keep the output a
// second time, in the journal on most machines. The output still reaches
// podman run, which is attached. The volume's Z relabels it for SELinux, and
// does nothing on a machine without it.
func (run ContainerRun) podmanArgs(ctx context.Context) ([]string, error) {
	args := []string{
		"run", "--rm",
		"--name=" + run.Container,
		"--pull=never",
		"--log-driver=none",
		"--user=0:0",
		"--volume=" + run.Dir + ":" + run.Dir + ":Z",
		"--workdir=" + run.Dir,
		"--entrypoint=" + run.Command[0],
	}

	if run.Network {
		args = append(args, "--network=host")
	} else {
		args = append(args, "--network=none")
	}

	if deadline, ok := ctx.Deadline(); ok {
		seconds, err := secondsUntil(deadline)
		if err != nil {
			return nil, err
		}

		args = append(args, "--timeout="+strconv.Itoa(seconds))
	}

	for _, env := range run.Env {
		args = append(args, "--env="+env)
	}

	return append(append(args, run.Image), run.Command[1:]...), nil
}

// removeContainer stops and removes a container. It does nothing when no
// container has the name.
func (l *Local) removeContainer(ctx context.Context, name string) error {
	_, err := l.Run(ctx, Command{
		Name: l.podman,
		Args: []string{"rm", "--force", "--ignore", "--time=" + strconv.Itoa(containerStopTime), name},
	})

	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return ErrNoPodman
	default:
		return err
	}
}
