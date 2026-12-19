package host

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"maps"
	"net/http"
	neturl "net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/autobrr/brrito/pkg/errors"
)

// maxSymlinks is how many symlinks one lookup follows before it gives up, as
// the kernel does.
const maxSymlinks = 40

// Fake is an in-memory host for tests. Its file tree starts as an empty root
// directory, everything it creates is owned by root, and it runs no real
// commands: Run records the command and answers through the OnRun handler.
// Its systemd knows the unit files in /etc/systemd/system of that tree. Its
// dpkg starts with no package installed, and its apt with no lists fetched.
//
// The conformance tests in this package hold it to the behavior of Local, with
// one deliberate difference. Local resolves a relative path against brrito's
// working directory, which no engine code may rely on, so Fake refuses one.
type Fake struct {
	m sync.Mutex

	// noSystemBus says the machine has no D-Bus system bus.
	noSystemBus bool

	root  *node
	locks map[*node]struct{}
	users map[string]User
	// members lists who else is in the group of a user's name, and groups
	// holds the id of each such group that outlived its user.
	members map[string][]string
	groups  map[string]int
	units   map[string]*fakeUnit
	// shipped holds the units that packages ship, by the unit's name.
	shipped map[string]shippedUnit
	// generated holds the units Quadlet made at the last reload, by the
	// unit's name, each with the file it was made of as it was then.
	generated map[string][]byte
	// registry is the images a pull finds, images the ones the machine's
	// container storage holds, and pulls the references that were pulled.
	registry map[string]struct{}
	images   map[string]struct{}
	pulls    []string
	pullErr  error
	// tagged are the images with a second name, heldImages the ones a container
	// was made of, and removals the references that were removed.
	tagged     map[string]struct{}
	heldImages map[string]struct{}
	imageSizes map[string]int64
	removals   []string
	// runs counts the runs of every unit, and names each new one.
	runs    int
	ports   map[int]struct{}
	address string
	onHTTP  func(url string) (int, error)
	// served maps a URL prefix to the directory ServeDir hands out there.
	served   map[string]string
	sockets  map[string]struct{}
	commands []Command
	onRun    func(cmd Command) (Result, error)
	// onIsolated and onContainer play the commands of RunIsolated and
	// RunContainer, and the runs list what each was given.
	onIsolated    FakeCommand
	onContainer   FakeCommand
	isolatedRuns  []IsolatedRun
	containerRuns []ContainerRun
	// ended lists what EndIsolated and EndContainer were asked to end.
	ended []string

	// packages is dpkg's database with apt's marks, mirror what the
	// distro's mirrors offer and lists what apt fetched of it last, each with
	// what a package depends on.
	packages       map[string]*fakePackage
	mirror         map[string][]string
	lists          map[string][]string
	dpkgLocked     bool
	listsLocked    bool
	archivesLocked bool
}

type node struct {
	mode     fs.FileMode
	uid      int
	gid      int
	data     []byte
	target   string
	children map[string]*node
}

func (n *node) isDir() bool {
	return n.mode.IsDir()
}

func (n *node) isSymlink() bool {
	return n.mode&fs.ModeSymlink != 0
}

func (n *node) info() FileInfo {
	size := len(n.data)
	if n.isSymlink() {
		size = len(n.target)
	}

	return FileInfo{
		Mode: n.mode,
		Size: int64(size),
		UID:  n.uid,
		GID:  n.gid,
	}
}

func NewFake() *Fake {
	return &Fake{
		root:  newDir(0o755),
		locks: make(map[*node]struct{}),
		users: make(map[string]User),
		units: make(map[string]*fakeUnit),

		members: make(map[string][]string),
		groups:  make(map[string]int),
		ports:   make(map[int]struct{}),
		sockets: make(map[string]struct{}),
		// An address set aside for documentation, RFC 5737.
		address: "192.0.2.10",

		shipped:    make(map[string]shippedUnit),
		generated:  make(map[string][]byte),
		registry:   make(map[string]struct{}),
		images:     make(map[string]struct{}),
		tagged:     make(map[string]struct{}),
		heldImages: make(map[string]struct{}),

		imageSizes: make(map[string]int64),
		packages:   make(map[string]*fakePackage),
		mirror:     make(map[string][]string),
	}
}

func newDir(perm fs.FileMode) *node {
	return &node{
		mode:     fs.ModeDir | perm.Perm(),
		children: make(map[string]*node),
	}
}

// AddUser makes LookupUser know a user.
func (f *Fake) AddUser(u User) {
	f.m.Lock()
	defer f.m.Unlock()

	f.users[u.Name] = u
}

// OnRun sets the handler that answers Run. A Result with a non-zero ExitCode
// and a nil error comes back from Run as an *ExitError, as it does on Local.
func (f *Fake) OnRun(fn func(cmd Command) (Result, error)) {
	f.m.Lock()
	defer f.m.Unlock()

	f.onRun = fn
}

// Commands returns every command Run was given, in order.
func (f *Fake) Commands() []Command {
	f.m.Lock()
	defer f.m.Unlock()

	return slices.Clone(f.commands)
}

// found is where a lookup ended: the directory holding the last element, the
// element's name, and its node, which is nil when nothing is there.
type found struct {
	dir  *node
	base string
	node *node
}

// lookup walks name from the root. Symlinks on the way are always followed,
// and one in the last position only when follow is set.
func (f *Fake) lookup(name string, follow bool) (found, error) {
	if !path.IsAbs(name) {
		return found{}, errRelative
	}

	parts := split(name)
	hops := 0

	cur := f.root
	for i := 0; i < len(parts); i++ {
		if !cur.isDir() {
			return found{}, syscall.ENOTDIR
		}

		last := i == len(parts)-1

		child := cur.children[parts[i]]
		if child == nil {
			if last {
				return found{dir: cur, base: parts[i]}, nil
			}

			return found{}, syscall.ENOENT
		}

		if child.isSymlink() && (!last || follow) {
			hops++
			if hops > maxSymlinks {
				return found{}, syscall.ELOOP
			}

			parts = followLink(parts, i, child.target)
			cur = f.root
			i = -1

			continue
		}

		if last {
			return found{dir: cur, base: parts[i], node: child}, nil
		}

		cur = child
	}

	return found{node: f.root}, nil
}

// followLink returns the parts to walk once the symlink at parts[i] is
// replaced by its target. Every part before the link is a real directory by
// then, so a relative target can be resolved by text.
func followLink(parts []string, i int, target string) []string {
	if !path.IsAbs(target) {
		target = path.Join("/", path.Join(parts[:i]...), target)
	}

	return append(split(target), parts[i+1:]...)
}

func split(name string) []string {
	return strings.FieldsFunc(path.Clean(name), func(r rune) bool { return r == '/' })
}

// existing is lookup for calls that need something to be there.
func (f *Fake) existing(name string, follow bool) (found, error) {
	at, err := f.lookup(name, follow)
	if err != nil {
		return found{}, err
	}

	if at.node == nil {
		return found{}, syscall.ENOENT
	}

	return at, nil
}

// vacant is lookup for calls that need nothing to be there.
func (f *Fake) vacant(name string) (found, error) {
	at, err := f.lookup(name, false)
	if err != nil {
		return found{}, err
	}

	if at.node != nil {
		return found{}, syscall.EEXIST
	}

	return at, nil
}

func (f *Fake) Stat(name string) (FileInfo, error) {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, true)
	if err != nil {
		return FileInfo{}, errors.Wrap(err, "could not stat: %s", name)
	}

	return at.node.info(), nil
}

func (f *Fake) Lstat(name string) (FileInfo, error) {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, false)
	if err != nil {
		return FileInfo{}, errors.Wrap(err, "could not stat: %s", name)
	}

	return at.node.info(), nil
}

func (f *Fake) ReadFile(name string) ([]byte, error) {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, true)
	if err != nil {
		return nil, errors.Wrap(err, "could not read file: %s", name)
	}

	if at.node.isDir() {
		return nil, errors.Wrap(syscall.EISDIR, "could not read file: %s", name)
	}

	return bytes.Clone(at.node.data), nil
}

func (f *Fake) Open(name string) (io.ReadCloser, error) {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, true)
	if err != nil {
		return nil, errors.Wrap(err, "could not open file: %s", name)
	}

	if at.node.isDir() {
		return nil, errors.Wrap(syscall.EISDIR, "could not open file: %s", name)
	}

	// A write puts a new node in place and never changes data, so the stream
	// keeps what the file held when it was opened.
	return io.NopCloser(bytes.NewReader(at.node.data)), nil
}

func (f *Fake) OpenRegular(name string) (io.ReadCloser, FileInfo, error) {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, false)
	if err != nil {
		return nil, FileInfo{}, errors.Wrap(err, "could not open file: %s", name)
	}

	if !at.node.mode.IsRegular() {
		return nil, FileInfo{}, errors.Wrap(ErrNotFile, "could not open file: %s", name)
	}

	return io.NopCloser(bytes.NewReader(at.node.data)), at.node.info(), nil
}

func (f *Fake) WriteFile(name string, data []byte, perm fs.FileMode) error {
	f.m.Lock()
	defer f.m.Unlock()

	// Local renames a new file over name, so a symlink there is replaced.
	at, err := f.lookup(name, false)
	if err != nil {
		return errors.Wrap(err, "could not write file: %s", name)
	}

	if at.dir == nil || (at.node != nil && at.node.isDir()) {
		return errors.Wrap(syscall.EISDIR, "could not write file: %s", name)
	}

	at.dir.children[at.base] = &node{
		mode: perm.Perm(),
		data: bytes.Clone(data),
	}

	return nil
}

func (f *Fake) CreateFile(name string, r io.Reader, perm fs.FileMode) error {
	// Local opens the file before it reads r, so something in the way is
	// reported even when r would fail.
	f.m.Lock()
	_, err := f.vacant(name)
	f.m.Unlock()

	if err != nil {
		return errors.Wrap(err, "could not create file: %s", name)
	}

	// r is read without the lock, in case it reads from this Fake.
	data, err := io.ReadAll(r)
	if err != nil {
		return errors.Wrap(err, "could not create file: %s", name)
	}

	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.vacant(name)
	if err != nil {
		return errors.Wrap(err, "could not create file: %s", name)
	}

	at.dir.children[at.base] = &node{
		mode: perm.Perm(),
		data: data,
	}

	return nil
}

// Sync has nothing to flush. It fails where Local does, on a missing name.
func (f *Fake) Sync(name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if _, err := f.existing(name, true); err != nil {
		return errors.Wrap(err, "could not sync: %s", name)
	}

	return nil
}

func (f *Fake) Mkdir(name string, perm fs.FileMode) error {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.lookup(name, false)
	if err != nil {
		return errors.Wrap(err, "could not create directory: %s", name)
	}

	if at.node != nil {
		return errors.Wrap(syscall.EEXIST, "could not create directory: %s", name)
	}

	at.dir.children[at.base] = newDir(perm)

	return nil
}

func (f *Fake) MkdirAll(name string, perm fs.FileMode) error {
	f.m.Lock()
	defer f.m.Unlock()

	if !path.IsAbs(name) {
		return errors.Wrap(errRelative, "could not create directory: %s", name)
	}

	parts := split(name)
	for i := range parts {
		dir := "/" + path.Join(parts[:i+1]...)

		at, err := f.lookup(dir, true)
		if err != nil {
			return errors.Wrap(err, "could not create directory: %s", name)
		}

		if at.node != nil {
			if !at.node.isDir() {
				return errors.Wrap(syscall.ENOTDIR, "could not create directory: %s", name)
			}

			continue
		}

		// Nothing is there once symlinks are followed, yet something is in
		// the way: a dangling symlink.
		if self, _ := f.lookup(dir, false); self.node != nil {
			return errors.Wrap(syscall.EEXIST, "could not create directory: %s", name)
		}

		at.dir.children[at.base] = newDir(perm)
	}

	return nil
}

func (f *Fake) Chmod(name string, perm fs.FileMode) error {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, true)
	if err != nil {
		return errors.Wrap(err, "could not change mode: %s", name)
	}

	at.node.mode = at.node.mode.Type() | perm.Perm()

	return nil
}

func (f *Fake) Chown(name string, uid, gid int) error {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, false)
	if err != nil {
		return errors.Wrap(err, "could not change owner: %s", name)
	}

	at.node.uid = uid
	at.node.gid = gid

	return nil
}

func (f *Fake) Remove(name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, false)
	if err != nil {
		return errors.Wrap(err, "could not remove: %s", name)
	}

	if at.dir == nil {
		return errors.Wrap(syscall.EBUSY, "could not remove: %s", name)
	}

	if len(at.node.children) > 0 {
		return errors.Wrap(syscall.ENOTEMPTY, "could not remove: %s", name)
	}

	delete(at.dir.children, at.base)

	return nil
}

func (f *Fake) RemoveAll(name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.lookup(name, false)
	if err != nil {
		// A parent that is missing means there is nothing to remove.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return errors.Wrap(err, "could not remove: %s", name)
	}

	if at.dir == nil {
		return errors.Wrap(syscall.EBUSY, "could not remove: %s", name)
	}

	delete(at.dir.children, at.base)

	return nil
}

func (f *Fake) Rename(oldname, newname string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := f.rename(oldname, newname); err != nil {
		return errors.Wrap(err, "could not rename: %s to: %s", oldname, newname)
	}

	return nil
}

func (f *Fake) rename(oldname, newname string) error {
	from, err := f.existing(oldname, false)
	if err != nil {
		return err
	}

	to, err := f.lookup(newname, false)
	if err != nil {
		return err
	}

	if from.dir == nil || to.dir == nil {
		return syscall.EBUSY
	}

	if to.node == from.node {
		return nil
	}

	if to.node != nil {
		// Go's os.Rename refuses any existing directory, before the kernel is asked.
		if to.node.isDir() {
			return syscall.EEXIST
		}

		if from.node.isDir() {
			return syscall.ENOTDIR
		}
	}

	// A directory cannot move into itself.
	if from.node.isDir() && strings.HasPrefix(path.Clean(newname)+"/", path.Clean(oldname)+"/") {
		return syscall.EINVAL
	}

	delete(from.dir.children, from.base)
	to.dir.children[to.base] = from.node

	return nil
}

func (f *Fake) Symlink(target, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.lookup(name, false)
	if err != nil {
		return errors.Wrap(err, "could not create symlink: %s", name)
	}

	if at.node != nil {
		return errors.Wrap(syscall.EEXIST, "could not create symlink: %s", name)
	}

	at.dir.children[at.base] = &node{
		mode:   fs.ModeSymlink | 0o777,
		target: target,
	}

	return nil
}

func (f *Fake) Readlink(name string) (string, error) {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, false)
	if err != nil {
		return "", errors.Wrap(err, "could not read symlink: %s", name)
	}

	if !at.node.isSymlink() {
		return "", errors.Wrap(syscall.EINVAL, "could not read symlink: %s", name)
	}

	return at.node.target, nil
}

func (f *Fake) ReadDir(name string) ([]string, error) {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.existing(name, true)
	if err != nil {
		return nil, errors.Wrap(err, "could not read directory: %s", name)
	}

	if !at.node.isDir() {
		return nil, errors.Wrap(syscall.ENOTDIR, "could not read directory: %s", name)
	}

	return slices.Sorted(maps.Keys(at.node.children)), nil
}

func (f *Fake) Run(ctx context.Context, cmd Command) (Result, error) {
	f.m.Lock()
	f.commands = append(f.commands, cmd)
	onRun := f.onRun
	_, known := f.users[cmd.User]
	f.m.Unlock()

	if cmd.User != "" && !known {
		return Result{}, errors.Wrap(ErrUserNotFound, "could not run command %s as user: %s", cmd.Name, cmd.User)
	}

	if err := ctx.Err(); err != nil {
		return Result{}, errors.Wrap(err, "could not run command: %s", cmd.Name)
	}

	if onRun == nil {
		return Result{}, nil
	}

	res, err := onRun(cmd)
	if err != nil {
		return res, errors.Wrap(err, "could not run command: %s", cmd.Name)
	}

	if res.ExitCode != 0 {
		return res, &ExitError{Command: cmd, Result: res}
	}

	return res, nil
}

func (f *Fake) Lock(name string) (func() error, error) {
	f.m.Lock()
	defer f.m.Unlock()

	at, err := f.lookup(name, true)
	if err != nil {
		return nil, errors.Wrap(err, "could not open lock: %s", name)
	}

	if at.node == nil {
		at.node = &node{mode: 0o600}
		at.dir.children[at.base] = at.node
	}

	if at.node.isDir() {
		return nil, errors.Wrap(syscall.EISDIR, "could not open lock: %s", name)
	}

	if _, held := f.locks[at.node]; held {
		return nil, errors.Wrap(ErrLocked, "could not take lock: %s held by pid: %s", name, "fake")
	}

	f.locks[at.node] = struct{}{}
	file := at.node
	released := false

	return func() error {
		f.m.Lock()
		defer f.m.Unlock()

		// A second call must not free the lock for whoever holds it by now.
		if released {
			return errors.Wrap(fs.ErrClosed, "could not release lock: %s", name)
		}

		released = true
		delete(f.locks, file)

		return nil
	}, nil
}

// OnHTTP sets the handler that answers HTTPStatus. Without one nothing
// listens anywhere, and every request is refused.
func (f *Fake) OnHTTP(fn func(url string) (int, error)) {
	f.m.Lock()
	defer f.m.Unlock()

	f.onHTTP = fn
}

// ServeDir has HTTPStatus answer for a URL under prefix as a web server
// that hands out dir does: 200 for a file that is there, and 404 for one
// that is not. Other URLs go to the handler of OnHTTP. An empty dir stops
// serving prefix, and its URLs go to that handler too.
func (f *Fake) ServeDir(prefix, dir string) {
	f.m.Lock()
	defer f.m.Unlock()

	if dir == "" {
		delete(f.served, prefix)

		return
	}

	if f.served == nil {
		f.served = map[string]string{}
	}

	f.served[prefix] = dir
}

func (f *Fake) HTTPStatus(ctx context.Context, url string) (int, error) {
	f.m.Lock()
	onHTTP := f.onHTTP

	// The longest prefix is the one that serves, as a web server picks
	// the location that names most of the path.
	var file, served string

	for prefix, dir := range f.served {
		name, ok := strings.CutPrefix(url, prefix)
		if !ok || len(prefix) <= len(served) {
			continue
		}

		name, _, _ = strings.Cut(name, "?")
		if unescaped, err := neturl.PathUnescape(name); err == nil {
			name = unescaped
		}

		file, served = path.Join(dir, path.Clean("/"+name)), prefix
	}
	f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, errors.Wrap(err, "could not reach: %s", url)
	}

	if file != "" {
		if info, err := f.Stat(file); err == nil && info.Mode.IsRegular() {
			return http.StatusOK, nil
		}

		return http.StatusNotFound, nil
	}

	if onHTTP == nil {
		return 0, errors.Wrap(syscall.ECONNREFUSED, "could not reach: %s", url)
	}

	status, err := onHTTP(url)
	if err != nil {
		return 0, errors.Wrap(err, "could not reach: %s", url)
	}

	return status, nil
}

// ListenSocket makes DialSocket find a program that listens on the Unix
// socket at name, and CloseSocket takes it away again.
func (f *Fake) ListenSocket(name string) {
	f.m.Lock()
	defer f.m.Unlock()

	f.sockets[name] = struct{}{}
}

func (f *Fake) CloseSocket(name string) {
	f.m.Lock()
	defer f.m.Unlock()

	delete(f.sockets, name)
}

func (f *Fake) DialSocket(ctx context.Context, name string) error {
	f.m.Lock()
	_, listens := f.sockets[name]
	f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not reach socket: %s", name)
	}

	// A socket nobody ever made is no file, and one a program left behind
	// refuses. The fake keeps no file for either, and says the first.
	if !listens {
		return errors.Wrap(syscall.ENOENT, "could not reach socket: %s", name)
	}

	return nil
}

// OccupyPort makes PortFree report the port as taken.
func (f *Fake) OccupyPort(port int) {
	f.m.Lock()
	defer f.m.Unlock()

	f.ports[port] = struct{}{}
}

func (f *Fake) PortFree(ctx context.Context, port int) (bool, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return false, errors.Wrap(err, "could not check port: %d", port)
	}

	_, taken := f.ports[port]

	return !taken, nil
}

// SetAddress sets the address Address returns. An empty one is a machine
// with no route to other machines.
func (f *Fake) SetAddress(address string) {
	f.m.Lock()
	defer f.m.Unlock()

	f.address = address
}

func (f *Fake) Address(ctx context.Context) (string, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return "", errors.Wrap(err, "could not find the address of the machine")
	}

	if f.address == "" {
		return "", errors.Wrap(ErrNoAddress, "could not find the address of the machine")
	}

	return f.address, nil
}

func (f *Fake) LookupUser(name string) (User, error) {
	f.m.Lock()
	defer f.m.Unlock()

	u, ok := f.users[name]
	if !ok {
		return User{}, errors.Wrap(ErrUserNotFound, "could not look up user: %s", name)
	}

	return u, nil
}
