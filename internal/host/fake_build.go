package host

import (
	"context"
	"io/fs"
	"slices"
	"syscall"

	"github.com/autobrr/brrito/pkg/errors"
)

// FakeCommand plays a command that RunIsolated or RunContainer runs on the
// fake. It runs without the fake's lock, so it can write into the fake's
// tree what the command would make, and it can wait for ctx to end, as a
// long build does. It returns the command's output, which is appended to
// the log, and its exit code.
type FakeCommand func(ctx context.Context, command []string) (output string, exitCode int)

// OnIsolated sets what the commands RunIsolated runs do. Without it they
// print nothing and exit 0.
func (f *Fake) OnIsolated(fn FakeCommand) {
	f.m.Lock()
	defer f.m.Unlock()

	f.onIsolated = fn
}

// OnContainer sets what the commands RunContainer runs do. Without it they
// print nothing and exit 0.
func (f *Fake) OnContainer(fn FakeCommand) {
	f.m.Lock()
	defer f.m.Unlock()

	f.onContainer = fn
}

// IsolatedRuns returns every run RunIsolated started, in order.
func (f *Fake) IsolatedRuns() []IsolatedRun {
	f.m.Lock()
	defer f.m.Unlock()

	return slices.Clone(f.isolatedRuns)
}

// ContainerRuns returns every run RunContainer started, in order.
func (f *Fake) ContainerRuns() []ContainerRun {
	f.m.Lock()
	defer f.m.Unlock()

	return slices.Clone(f.containerRuns)
}

// RunIsolated runs the command through OnIsolated. As on Local, the work
// directory and everything in it belong to root once the command ends.
func (f *Fake) RunIsolated(ctx context.Context, run IsolatedRun) error {
	if err := run.check(); err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	f.m.Lock()
	err := f.checkIsolated(run)
	onIsolated := f.onIsolated

	if err == nil {
		f.isolatedRuns = append(f.isolatedRuns, run)
	}
	f.m.Unlock()

	if err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	output, code := play(ctx, onIsolated, run.Command)

	f.m.Lock()
	defer f.m.Unlock()

	f.chownTree(run.Dir)

	if err := f.appendLog(run.Log, output); err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not run in unit: %s", run.Unit)
	}

	if code != 0 {
		err := &ExitError{Command: Command{Name: run.Command[0], Args: run.Command[1:]}, Result: Result{ExitCode: code}}

		return errors.Wrap(err, "command of unit %s failed, its output is in %s", run.Unit, run.Log)
	}

	return nil
}

// RunContainer runs the command through OnContainer, on a fake that has
// Podman and the image.
func (f *Fake) RunContainer(ctx context.Context, run ContainerRun) error {
	if err := run.check(); err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	f.m.Lock()
	err := f.checkContainer(run)
	onContainer := f.onContainer

	if err == nil {
		f.containerRuns = append(f.containerRuns, run)
	}
	f.m.Unlock()

	if err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	output, code := play(ctx, onContainer, run.Command)

	f.m.Lock()
	defer f.m.Unlock()

	if err := f.appendLog(run.Log, output); err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not run in container: %s", run.Container)
	}

	if code != 0 {
		err := &ExitError{Command: Command{Name: run.Command[0], Args: run.Command[1:]}, Result: Result{ExitCode: code}}

		return errors.Wrap(err, "command of container %s failed, its output is in %s", run.Container, run.Log)
	}

	return nil
}

func play(ctx context.Context, fn FakeCommand, command []string) (string, int) {
	if fn == nil {
		return "", 0
	}

	return fn(ctx, slices.Clone(command))
}

// fakeFS lets the checks before a run read the tree while the fake's lock
// is held.
type fakeFS struct{ f *Fake }

func (fs fakeFS) Stat(name string) (FileInfo, error) {
	at, err := fs.f.existing(name, true)
	if err != nil {
		return FileInfo{}, errors.Wrap(err, "could not stat: %s", name)
	}

	return at.node.info(), nil
}

func (fs fakeFS) Lstat(name string) (FileInfo, error) {
	at, err := fs.f.existing(name, false)
	if err != nil {
		return FileInfo{}, errors.Wrap(err, "could not stat: %s", name)
	}

	return at.node.info(), nil
}

func (f *Fake) checkIsolated(run IsolatedRun) error {
	h := fakeFS{f}

	if err := checkVisible(hiddenPaths, run.Dir); err != nil {
		return err
	}

	if err := checkVisible(hiddenPaths, run.Command[0]); err != nil {
		return err
	}

	if err := checkWorkDir(h, run.Dir); err != nil {
		return err
	}

	if err := checkSearchable(h, run.Dir); err != nil {
		return err
	}

	if err := checkProgram(h, run.Command[0]); err != nil {
		return err
	}

	return checkLog(h, run.Log)
}

func (f *Fake) checkContainer(run ContainerRun) error {
	h := fakeFS{f}

	if err := checkWorkDir(h, run.Dir); err != nil {
		return err
	}

	if err := checkLog(h, run.Log); err != nil {
		return err
	}

	if !f.hasPodman() {
		return ErrNoPodman
	}

	if _, ok := f.images[imageKey(run.Image)]; !ok {
		return errors.Wrap(ErrNoImage, "image: %s", run.Image)
	}

	return nil
}

// chownTree gives dir and everything below it to root, as the unit's
// ExecStopPost does. It follows no symlink.
func (f *Fake) chownTree(dir string) {
	at, err := f.existing(dir, false)
	if err != nil {
		return
	}

	var walk func(n *node)

	walk = func(n *node) {
		n.uid, n.gid = 0, 0

		if n.isSymlink() {
			return
		}

		for _, child := range n.children {
			walk(child)
		}
	}

	walk(at.node)
}

// appendLog appends to the log as systemd and podman do, creating it as a
// file of root's that others may read.
func (f *Fake) appendLog(name, output string) error {
	at, err := f.lookup(name, true)
	if err != nil {
		return errors.Wrap(err, "could not open log: %s", name)
	}

	if at.node == nil {
		if at.dir == nil {
			return errors.Wrap(syscall.ENOENT, "could not open log: %s", name)
		}

		at.node = &node{mode: 0o644}
		at.dir.children[at.base] = at.node
	}

	if !at.node.mode.IsRegular() {
		return errors.Wrap(fs.ErrInvalid, "could not open log: %s", name)
	}

	// A write elsewhere puts a new node in place and never changes data, so
	// a stream that Open returned keeps what the file held. This keeps it so.
	at.node.data = append(slices.Clip(at.node.data), output...)

	return nil
}
