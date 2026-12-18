package host

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/autobrr/brrito/pkg/errors"

	"golang.org/x/sys/unix"
)

// Local acts on the machine brrito runs on.
type Local struct {
	// aptLockWait is how long apt waits for another apt run to finish, and
	// aptRetry how often brrito asks again for a lock that apt does not wait
	// for.
	aptLockWait time.Duration
	aptRetry    time.Duration
	// aptStates is the file in which apt keeps its marks.
	aptStates string
	// groupWaitDelay is how long Run waits for the output of a command run
	// as a user once the command has ended, or been killed, while a program
	// it started holds the output open.
	groupWaitDelay time.Duration
	// podman and quadlet are the programs of the distro's Podman package.
	podman  string
	quadlet string
	// buildPoll is how often RunIsolated asks systemd about its unit,
	// stateRetry how long it goes on when systemd does not answer, and
	// hiddenPaths what the unit does not see. buildOwner is who a build's
	// tree is handed back to, root but in tests that are not.
	buildPoll   time.Duration
	stateRetry  time.Duration
	hiddenPaths []string
	buildOwner  int
	// sandbox is the properties that isolate a unit of RunIsolated, which
	// tests take one from to see the unit refuse, and machineProcess the
	// process in /proc whose namespaces the unit's must differ from.
	sandbox        []string
	machineProcess string
}

func NewLocal() *Local {
	return &Local{
		aptLockWait:    defaultAptLockWait,
		aptRetry:       defaultAptRetry,
		aptStates:      defaultAptStates,
		groupWaitDelay: defaultGroupWaitDelay,
		podman:         defaultPodman,
		quadlet:        defaultQuadlet,
		buildPoll:      defaultBuildPoll,
		stateRetry:     defaultStateRetry,
		hiddenPaths:    hiddenPaths,
		sandbox:        sandbox,
		machineProcess: defaultMachineProcess,
	}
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

// Open returns the content of a file as a stream, for a file too large to
// hold in memory. The caller closes it.
func (l *Local) Open(name string) (io.ReadCloser, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, errors.Wrap(cause(err), "could not open file: %s", name)
	}

	// os.Open accepts a directory, and only the first read would fail.
	info, err := file.Stat()
	if err == nil && info.IsDir() {
		err = syscall.EISDIR
	}

	if err != nil {
		_ = file.Close()

		return nil, errors.Wrap(cause(err), "could not open file: %s", name)
	}

	return file, nil
}

// OpenRegular opens a regular file as a stream and describes the file it
// opened. It follows no symlink at name, and returns ErrNotFile for one and
// for anything else that is no regular file.
//
// It is for a file in a directory someone else can write to. The description
// is of the open file and not of the name, so whoever swaps the name between
// a check and the open gets nothing read that was not checked. A pipe put
// there does not hold the open up.
func (l *Local) OpenRegular(name string) (io.ReadCloser, FileInfo, error) {
	file, err := os.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		// The kernel refuses to open a symlink this way with ELOOP.
		if errors.Is(err, syscall.ELOOP) {
			err = ErrNotFile
		}

		return nil, FileInfo{}, errors.Wrap(cause(err), "could not open file: %s", name)
	}

	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = ErrNotFile
	}

	if err != nil {
		_ = file.Close()

		return nil, FileInfo{}, errors.Wrap(cause(err), "could not open file: %s", name)
	}

	return file, newFileInfo(info), nil
}

// WriteFile replaces name with a file holding data, with exactly perm.
//
// The data goes to a temporary file that is renamed over name, so a reader
// or a crash never sees half a file. The file is replaced and not rewritten:
// it comes out owned by brrito's own user, and a symlink at name is replaced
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

// CreateFile creates the file name from what r holds, with exactly perm. It
// does not replace anything, and it leaves nothing behind when r fails.
//
// Unlike WriteFile it streams, it is not atomic and it does not wait for the
// disk. It is for filling a directory that nothing reads yet, which one Sync
// then makes durable.
func (l *Local) CreateFile(name string, r io.Reader, perm fs.FileMode) (err error) {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm.Perm())
	if err != nil {
		return errors.Wrap(cause(err), "could not create file: %s", name)
	}

	defer func() {
		if err != nil {
			// Best effort. The write already failed, and that is the error to report.
			_ = file.Close()
			_ = os.Remove(name)
		}
	}()

	// OpenFile applied the umask, so set the mode asked for.
	if err = file.Chmod(perm.Perm()); err != nil {
		return errors.Wrap(cause(err), "could not set mode of file: %s", name)
	}

	// An error from r arrives here as well, and cause passes it on as it is.
	if _, err = io.Copy(file, r); err != nil {
		return errors.Wrap(cause(err), "could not create file: %s", name)
	}

	if err = file.Close(); err != nil {
		return errors.Wrap(cause(err), "could not close file: %s", name)
	}

	return nil
}

// Sync flushes the file system that holds name, so everything written there
// before the call survives a power cut. One call covers a whole tree, where a
// sync per file costs a disk seek each.
func (l *Local) Sync(name string) error {
	file, err := os.Open(name)
	if err != nil {
		return errors.Wrap(cause(err), "could not sync: %s", name)
	}

	if err := unix.Syncfs(int(file.Fd())); err != nil {
		_ = file.Close()

		return errors.Wrap(err, "could not sync: %s", name)
	}

	if err := file.Close(); err != nil {
		return errors.Wrap(cause(err), "could not sync: %s", name)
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

// Remove deletes a file, a symlink or an empty directory. It syncs the
// directory the name was in, so that what was removed does not come back
// after a power loss.
func (l *Local) Remove(name string) error {
	if err := os.Remove(name); err != nil {
		return errors.Wrap(cause(err), "could not remove: %s", name)
	}

	if err := syncDir(filepath.Dir(name)); err != nil {
		return errors.Wrap(err, "could not remove: %s", name)
	}

	return nil
}

// RemoveAll deletes name and everything below it, and syncs the directory
// the name was in. A missing name is not an error.
func (l *Local) RemoveAll(name string) error {
	if err := os.RemoveAll(name); err != nil {
		return errors.Wrap(cause(err), "could not remove: %s", name)
	}

	// A parent that is missing means there was nothing to remove.
	if err := syncDir(filepath.Dir(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove: %s", name)
	}

	return nil
}

// Rename moves oldname to newname in one step, replacing a file or a symlink
// there. A directory at newname is in the way, even an empty one. It syncs
// the directories the two names are in, so that a power loss does not undo
// the move.
func (l *Local) Rename(oldname, newname string) error {
	if err := os.Rename(oldname, newname); err != nil {
		return errors.Wrap(cause(err), "could not rename: %s to: %s", oldname, newname)
	}

	dirs := []string{filepath.Dir(newname), filepath.Dir(oldname)}

	for _, dir := range slices.Compact(dirs) {
		if err := syncDir(dir); err != nil {
			return errors.Wrap(err, "could not rename: %s to: %s", oldname, newname)
		}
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

	switch {
	case cmd.User != "":
		if err := runAs(c, cmd); err != nil {
			return Result{}, err
		}

		ownGroup(c, l.groupWaitDelay)
	case len(cmd.Env) > 0:
		c.Env = append(os.Environ(), cmd.Env...)
	}

	err := c.Run()

	if cmd.User != "" && c.Process != nil {
		// What the command left running in the background goes with it. The
		// group is gone, and this does nothing, when the command was its last
		// member.
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)

		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil
		}
	}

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

const defaultGroupWaitDelay = 5 * time.Second

// ownGroup runs c in a process group of its own, which ends with it. A
// command run as a user is a recipe's script, and what it starts in its group
// goes when it ends or runs out of time: it then holds neither brrito nor the
// machine. A process that leaves the group, through setsid or a shell's job
// control, runs on, but holds brrito no longer than WaitDelay.
//
// A kill of brrito kills the command too. A program the command started then
// runs on until it ends by itself.
func ownGroup(c *exec.Cmd, waitDelay time.Duration) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}

	c.SysProcAttr.Setpgid = true
	c.SysProcAttr.Pdeathsig = syscall.SIGKILL

	c.Cancel = func() error {
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
	c.WaitDelay = waitDelay
}

// runAs makes c run as the command's user, with the user's groups.
//
// The command gets its Env alone. brrito's own environment is root's, and can
// hold the secrets of any instance, given as BRRITO_SECRET_*.
func runAs(c *exec.Cmd, cmd Command) error {
	u, err := user.Lookup(cmd.User)
	if err != nil {
		if _, ok := errors.AsType[user.UnknownUserError](err); ok {
			return errors.Wrap(ErrUserNotFound, "could not run command %s as user: %s", cmd.Name, cmd.User)
		}

		return errors.Wrap(err, "could not run command %s as user: %s", cmd.Name, cmd.User)
	}

	// A nil Env would hand over brrito's own.
	c.Env = append([]string{}, cmd.Env...)

	groups, err := u.GroupIds()
	if err != nil {
		return errors.Wrap(err, "could not look up groups of user: %s", cmd.User)
	}

	ids := append([]string{u.Uid, u.Gid}, groups...)
	numbers := make([]uint32, 0, len(ids))

	for _, id := range ids {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return errors.Wrap(err, "could not parse ids of user: %s", cmd.User)
		}

		numbers = append(numbers, uint32(n))
	}

	// brrito's own user needs no switch, and one that is not root could not
	// set its groups.
	if int(numbers[0]) == os.Getuid() {
		return nil
	}

	c.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: numbers[0], Gid: numbers[1], Groups: numbers[2:]},
	}

	return nil
}

// Lock takes an exclusive lock on the file name, creating it when missing, and
// returns the function that gives the lock back. It does not wait: while
// another holder has the lock it fails with an error that matches ErrLocked
// and names the holder's pid.
//
// The holder writes its pid once it has the lock, and clears it when it gives
// the lock back. Between taking the lock and writing, the error says unknown,
// or names an earlier holder that was killed before it could clear its pid.
//
// The kernel drops the lock when the holder dies, so a killed brrito never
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

	writeLockHolder(file)

	return func() error {
		// Best effort, like writing it.
		_ = file.Truncate(0)

		// Closing the descriptor gives the lock back.
		if err := file.Close(); err != nil {
			return errors.Wrap(cause(err), "could not release lock: %s", name)
		}

		return nil
	}, nil
}

// readLockHolder returns the pid in a lock file, or unknown when the file
// holds none.
func readLockHolder(file *os.File) string {
	data := make([]byte, 20)

	n, _ := file.ReadAt(data, 0)

	pid, err := strconv.Atoi(strings.TrimSpace(string(data[:n])))
	if err != nil {
		return "unknown"
	}

	return strconv.Itoa(pid)
}

// writeLockHolder leaves the pid in the lock file. The pid is only there to
// name the holder in someone else's error, so a write that fails does not
// cost the lock, which is held by then.
func writeLockHolder(file *os.File) {
	if err := file.Truncate(0); err != nil {
		return
	}

	_, _ = file.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
}

// An app that takes longer than this to answer is not up in any useful sense.
var probe = &http.Client{Timeout: 5 * time.Second}

// HTTPStatus asks an app on this machine for a URL and returns the status
// it answers with. Any answer is a result, and no answer is the error.
func (l *Local) HTTPStatus(ctx context.Context, rawURL string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, errors.Wrap(err, "could not reach: %s", rawURL)
	}

	resp, err := probe.Do(req)
	if err != nil {
		// The client's error names the method and the URL, and so does the wrap.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}

		return 0, errors.Wrap(err, "could not reach: %s", rawURL)
	}

	if err := resp.Body.Close(); err != nil {
		return 0, errors.Wrap(err, "could not reach: %s", rawURL)
	}

	return resp.StatusCode, nil
}

// DialSocket connects to the Unix socket at name and closes the connection.
// A program that listens there is the result, and none is the error. It is
// for an app that answers on a socket and has no port to ask.
func (l *Local) DialSocket(ctx context.Context, name string) error {
	dialer := net.Dialer{Timeout: probe.Timeout}

	conn, err := dialer.DialContext(ctx, "unix", name)
	if err != nil {
		// The dialer's error names the network and the address, and so does
		// the wrap.
		if opErr, ok := errors.AsType[*net.OpError](err); ok {
			err = opErr.Err
		}

		return errors.Wrap(err, "could not reach socket: %s", name)
	}

	if err := conn.Close(); err != nil {
		return errors.Wrap(err, "could not reach socket: %s", name)
	}

	return nil
}

// PortFree reports whether nothing listens on the TCP port, on any address
// of the machine.
func (l *Local) PortFree(ctx context.Context, port int) (bool, error) {
	var config net.ListenConfig

	// A wildcard listen fails when anything holds the port, on any address.
	listener, err := config.Listen(ctx, "tcp", net.JoinHostPort("", strconv.Itoa(port)))
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			return false, nil
		}

		return false, errors.Wrap(err, "could not check port: %d", port)
	}

	if err := listener.Close(); err != nil {
		return false, errors.Wrap(err, "could not check port: %d", port)
	}

	return true, nil
}

// Addresses nobody answers at, one for each IP version: they are set aside
// for documentation, RFC 5737 and RFC 3849. The port is discard's.
var addressProbes = []struct{ network, address string }{
	{"udp4", "192.0.2.1:9"},
	{"udp6", "[2001:db8::1]:9"},
}

// Address returns the address other machines reach this one at: the one its
// own traffic to the internet leaves from, IPv4 before IPv6. Behind NAT that
// is the address on the local network.
//
// Nothing is sent to find it. A UDP socket is told where it would send, and
// the kernel picks the address it would send from.
func (l *Local) Address(ctx context.Context) (string, error) {
	var dialer net.Dialer

	for _, probe := range addressProbes {
		conn, err := dialer.DialContext(ctx, probe.network, probe.address)
		if err != nil {
			continue
		}

		local, ok := conn.LocalAddr().(*net.UDPAddr)

		_ = conn.Close()

		if ok && !local.IP.IsUnspecified() && !local.IP.IsLoopback() {
			return local.IP.String(), nil
		}
	}

	if err := ctx.Err(); err != nil {
		return "", errors.Wrap(err, "could not find the address of the machine")
	}

	return "", errors.Wrap(ErrNoAddress, "could not find the address of the machine")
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
		// os/user calls the comment field the user's name.
		Comment: u.Name,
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
