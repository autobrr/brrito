package host

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/autobrr/bale/pkg/errors"
)

// Local acts on the machine bale runs on.
type Local struct{}

func NewLocal() *Local {
	return &Local{}
}

// Stat describes what name points at, following symlinks.
func (l *Local) Stat(name string) (FileInfo, error) {
	info, err := os.Stat(name)
	if err != nil {
		return FileInfo{}, errors.Wrap(cause(err), "could not stat: %s", name)
	}

	return newFileInfo(info), nil
}

// Lstat describes name itself, so a symlink is reported as a symlink.
func (l *Local) Lstat(name string) (FileInfo, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return FileInfo{}, errors.Wrap(cause(err), "could not stat: %s", name)
	}

	return newFileInfo(info), nil
}

func (l *Local) ReadFile(name string) ([]byte, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, errors.Wrap(cause(err), "could not read file: %s", name)
	}

	return data, nil
}

// WriteFile replaces name with a file holding data, with exactly perm.
//
// The data goes to a temporary file that is renamed over name, so a reader
// or a crash never sees half a file. The file is replaced and not rewritten:
// it comes out owned by bale's own user, and a symlink at name is replaced
// too.
func (l *Local) WriteFile(name string, data []byte, perm fs.FileMode) error {
	if err := writeFileAtomic(name, data, perm); err != nil {
		return errors.Wrap(err, "could not write file: %s", name)
	}

	return nil
}

func writeFileAtomic(name string, data []byte, perm fs.FileMode) (err error) {
	dir := filepath.Dir(name)

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(name)+".tmp-*")
	if err != nil {
		return errors.Wrap(cause(err), "could not create temporary file")
	}

	defer func() {
		if err != nil {
			// Best effort. The write already failed, and that is the error to report.
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		return errors.Wrap(cause(err), "could not write temporary file")
	}

	// CreateTemp makes the file 0600 whatever the umask is, so set the mode asked for.
	if err = tmp.Chmod(perm.Perm()); err != nil {
		return errors.Wrap(cause(err), "could not set mode of temporary file")
	}

	if err = tmp.Sync(); err != nil {
		return errors.Wrap(cause(err), "could not sync temporary file")
	}

	if err = tmp.Close(); err != nil {
		return errors.Wrap(cause(err), "could not close temporary file")
	}

	if err = os.Rename(tmp.Name(), name); err != nil {
		return errors.Wrap(cause(err), "could not rename temporary file")
	}

	return syncDir(dir)
}

// syncDir makes a rename in dir survive a power cut.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return errors.Wrap(cause(err), "could not open directory: %s", dir)
	}

	if err := d.Sync(); err != nil {
		_ = d.Close()

		return errors.Wrap(cause(err), "could not sync directory: %s", dir)
	}

	if err := d.Close(); err != nil {
		return errors.Wrap(cause(err), "could not close directory: %s", dir)
	}

	return nil
}

// Mkdir creates one directory with exactly perm, whatever the umask is.
func (l *Local) Mkdir(name string, perm fs.FileMode) error {
	return mkdir(name, perm)
}

func mkdir(name string, perm fs.FileMode) error {
	if err := os.Mkdir(name, perm.Perm()); err != nil {
		return errors.Wrap(cause(err), "could not create directory: %s", name)
	}

	// Mkdir applied the umask, so set the mode asked for.
	if err := os.Chmod(name, perm.Perm()); err != nil {
		return errors.Wrap(cause(err), "could not set mode of directory: %s", name)
	}

	return nil
}

// MkdirAll creates name and every missing parent with exactly perm. It leaves
// directories that already exist as they are.
func (l *Local) MkdirAll(name string, perm fs.FileMode) error {
	// os.MkdirAll would apply the umask to each directory it creates.
	var missing []string

	for dir := filepath.Clean(name); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return errors.Wrap(syscall.ENOTDIR, "could not create directory: %s", name)
			}

			break
		}

		if !errors.Is(err, fs.ErrNotExist) {
			return errors.Wrap(cause(err), "could not create directory: %s", name)
		}

		missing = append(missing, dir)
	}

	for _, dir := range slices.Backward(missing) {
		err := mkdir(dir, perm)
		if err == nil {
			continue
		}

		// Another process may have created the directory since the walk up.
		// Anything else in the way, such as a dangling symlink, is an error.
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			continue
		}

		return err
	}

	return nil
}

// Chmod sets the permission bits of what name points at, following symlinks.
func (l *Local) Chmod(name string, perm fs.FileMode) error {
	if err := os.Chmod(name, perm.Perm()); err != nil {
		return errors.Wrap(cause(err), "could not change mode: %s", name)
	}

	return nil
}

// Chown sets the owner of name itself, so a symlink is changed and not its target.
func (l *Local) Chown(name string, uid, gid int) error {
	if err := os.Lchown(name, uid, gid); err != nil {
		return errors.Wrap(cause(err), "could not change owner: %s", name)
	}

	return nil
}

// Remove deletes a file, a symlink or an empty directory.
func (l *Local) Remove(name string) error {
	if err := os.Remove(name); err != nil {
		return errors.Wrap(cause(err), "could not remove: %s", name)
	}

	return nil
}

// RemoveAll deletes name and everything below it. A missing name is not an error.
func (l *Local) RemoveAll(name string) error {
	if err := os.RemoveAll(name); err != nil {
		return errors.Wrap(cause(err), "could not remove: %s", name)
	}

	return nil
}

// Rename moves oldname to newname in one step, replacing a file or a symlink
// there. A directory at newname is in the way, even an empty one.
func (l *Local) Rename(oldname, newname string) error {
	if err := os.Rename(oldname, newname); err != nil {
		return errors.Wrap(cause(err), "could not rename: %s to: %s", oldname, newname)
	}

	return nil
}

// Symlink creates name as a symlink to target. It does not replace anything.
func (l *Local) Symlink(target, name string) error {
	if err := os.Symlink(target, name); err != nil {
		return errors.Wrap(cause(err), "could not create symlink: %s", name)
	}

	return nil
}

func (l *Local) Readlink(name string) (string, error) {
	target, err := os.Readlink(name)
	if err != nil {
		return "", errors.Wrap(cause(err), "could not read symlink: %s", name)
	}

	return target, nil
}

// ReadDir returns the names in a directory, sorted.
func (l *Local) ReadDir(name string) ([]string, error) {
	entries, err := os.ReadDir(name)
	if err != nil {
		return nil, errors.Wrap(cause(err), "could not read directory: %s", name)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names, nil
}

// Run runs a command and waits for it. A command that exits non-zero returns
// its Result together with an *ExitError.
func (l *Local) Run(ctx context.Context, cmd Command) (Result, error) {
	var stdout, stderr bytes.Buffer

	//nolint:gosec // G204: running the command it is given is what Run is for.
	c := exec.CommandContext(ctx, cmd.Name, cmd.Args...)
	c.Dir = cmd.Dir
	c.Stdout = &stdout
	c.Stderr = &stderr

	if len(cmd.Env) > 0 {
		c.Env = append(os.Environ(), cmd.Env...)
	}

	err := c.Run()

	res := Result{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}

	if err == nil {
		return res, nil
	}

	// A command killed by ctx reports the ctx error, not an exit code, so it
	// falls through to the wrap below.
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		res.ExitCode = exitErr.ExitCode()

		return res, &ExitError{Command: cmd, Result: res}
	}

	return res, errors.Wrap(err, "could not run command: %s", cmd.Name)
}

// Lock takes an exclusive lock on the file name, creating it when missing, and
// returns the function that gives the lock back. It does not wait: while
// another holder has the lock it fails with an error that matches ErrLocked
// and names the holder's pid.
//
// The kernel drops the lock when the holder dies, so a killed bale never
// leaves a stale one. The file itself stays.
func (l *Local) Lock(name string) (func() error, error) {
	file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, errors.Wrap(cause(err), "could not open lock: %s", name)
	}

	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder := readLockHolder(file)
		_ = file.Close()

		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Wrap(ErrLocked, "could not take lock: %s held by pid: %s", name, holder)
		}

		return nil, errors.Wrap(err, "could not take lock: %s", name)
	}

	// The pid is only there to name the holder in someone else's error.
	if err := writeLockHolder(file); err != nil {
		_ = file.Close()

		return nil, errors.Wrap(err, "could not take lock: %s", name)
	}

	return func() error {
		// Closing the descriptor gives the lock back.
		if err := file.Close(); err != nil {
			return errors.Wrap(cause(err), "could not release lock: %s", name)
		}

		return nil
	}, nil
}

func readLockHolder(file *os.File) string {
	data := make([]byte, 20)

	n, err := file.ReadAt(data, 0)
	if n == 0 && err != nil {
		return "unknown"
	}

	return strings.TrimSpace(string(data[:n]))
}

func writeLockHolder(file *os.File) error {
	if err := file.Truncate(0); err != nil {
		return errors.Wrap(cause(err), "could not truncate lock")
	}

	if _, err := file.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		return errors.Wrap(cause(err), "could not write pid to lock")
	}

	return nil
}

func (l *Local) LookupUser(name string) (User, error) {
	u, err := user.Lookup(name)
	if err != nil {
		if _, ok := errors.AsType[user.UnknownUserError](err); ok {
			return User{}, errors.Wrap(ErrUserNotFound, "could not look up user: %s", name)
		}

		return User{}, errors.Wrap(err, "could not look up user: %s", name)
	}

	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return User{}, errors.Wrap(err, "could not parse uid of user: %s", name)
	}

	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return User{}, errors.Wrap(err, "could not parse gid of user: %s", name)
	}

	return User{
		Name: u.Username,
		UID:  uid,
		GID:  gid,
		Home: u.HomeDir,
	}, nil
}

func newFileInfo(info fs.FileInfo) FileInfo {
	i := FileInfo{
		Mode: info.Mode(),
		Size: info.Size(),
	}

	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		i.UID = int(stat.Uid)
		i.GID = int(stat.Gid)
	}

	return i
}
