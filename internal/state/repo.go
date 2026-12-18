package state

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	instancesDir = "instances"
	secretsDir   = "secrets"
	stateFile    = "state.json"
	lockFile     = "lock"

	// machineDir stands in for the owner's directory of an instance that
	// has no owner. No user name starts with an @, so no owner has it.
	machineDir = "@machine"

	// An instance's unit runs as the owner through the `current` link in the
	// instance directory, so every directory down to it has to be traversable.
	dirMode fs.FileMode = 0o755
	// Inputs can hold values the owner's other processes should not read.
	fileMode fs.FileMode = 0o600
)

type files interface {
	Stat(name string) (host.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	ReadDir(name string) ([]string, error)
	Remove(name string) error
	RemoveAll(name string) error
	Lock(name string) (func() error, error)
}

// Repo reads and writes instance state below one directory, /var/lib/brrito on
// a real machine.
type Repo struct {
	files files
	dir   string
}

func NewRepo(files files, dir string) *Repo {
	return &Repo{
		files: files,
		dir:   dir,
	}
}

// InstanceDir is where an instance's state file lives, next to what else the
// engine keeps for the instance.
func (r *Repo) InstanceDir(key Key) string {
	return filepath.Join(r.dir, instancesDir, ownerDir(key), key.Name)
}

// ownerDir is the directory that holds what an owner's instances keep.
func ownerDir(key Key) string {
	if key.Owner == "" {
		return machineDir
	}

	return key.Owner
}

// SecretsPath is the file an instance's secrets are kept in. It lies outside
// the instance directory, which goes with the instance, since the secrets
// stay after a remove that does not purge.
func (r *Repo) SecretsPath(key Key) string {
	return filepath.Join(r.dir, secretsDir, ownerDir(key), key.Name+".json")
}

// Lock takes the one lock that keeps two applies from running at the same
// time. It does not wait: while another brrito holds the lock it fails at once.
func (r *Repo) Lock() (func() error, error) {
	if err := r.files.MkdirAll(r.dir, dirMode); err != nil {
		return nil, errors.Wrap(err, "could not create state directory")
	}

	unlock, err := r.files.Lock(filepath.Join(r.dir, lockFile))
	if err != nil {
		return nil, errors.Wrap(err, "could not lock state")
	}

	return unlock, nil
}

// FindByKey returns the state of one instance, or an error that matches
// ErrNotFound when the instance has none.
func (r *Repo) FindByKey(key Key) (*Instance, error) {
	if err := key.Validate(); err != nil {
		return nil, err
	}

	data, err := r.files.ReadFile(filepath.Join(r.InstanceDir(key), stateFile))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errors.Wrap(ErrNotFound, "could not find instance: %s", key)
		}

		return nil, errors.Wrap(err, "could not read state of instance: %s", key)
	}

	// The schema number is read on its own first. A newer brrito may give the
	// other fields another shape, and decoding them would then report its
	// file as broken instead of as newer.
	var header struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, errors.Wrap(err, "could not parse state of instance: %s", key)
	}

	if header.Schema < 1 {
		return nil, errors.New("could not read state of instance %s: no schema version", key)
	}

	if header.Schema > SchemaVersion {
		return nil, errors.New("could not read state of instance %s: schema %d is newer than this brrito, which reads up to %d", key, header.Schema, SchemaVersion)
	}

	var instance Instance
	if err := json.Unmarshal(data, &instance); err != nil {
		return nil, errors.Wrap(err, "could not parse state of instance: %s", key)
	}

	if instance.Key != key {
		return nil, errors.New("could not read state of instance %s: the file belongs to instance %s", key, instance.Key)
	}

	// Attrs come back as they went in, without the indentation of the file,
	// so that a caller can compare them with what a resource hands out.
	for n := range instance.Resources {
		if len(instance.Resources[n].Attrs) == 0 {
			continue
		}

		if err := instance.Resources[n].Attrs.Compact(); err != nil {
			return nil, errors.Wrap(err, "could not parse state of instance: %s", key)
		}
	}

	return &instance, nil
}

// Store writes the state of an instance, replacing what was recorded before.
func (r *Repo) Store(instance *Instance) error {
	// This is the key's check, which the instance has through its embedded
	// key. The key is the one part that becomes a path.
	if err := instance.Validate(); err != nil {
		return err
	}

	instance.Schema = SchemaVersion

	data, err := json.Marshal(instance, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return errors.Wrap(err, "could not encode state of instance: %s", instance.Key)
	}

	dir := r.InstanceDir(instance.Key)
	if err := r.files.MkdirAll(dir, dirMode); err != nil {
		return errors.Wrap(err, "could not store state of instance: %s", instance.Key)
	}

	if err := r.files.WriteFile(filepath.Join(dir, stateFile), append(data, '\n'), fileMode); err != nil {
		return errors.Wrap(err, "could not store state of instance: %s", instance.Key)
	}

	return nil
}

// Delete forgets an instance. The state file goes first, which takes the
// instance off the record, and its directory follows with whatever is left
// in it.
func (r *Repo) Delete(key Key) error {
	if err := key.Validate(); err != nil {
		return err
	}

	dir := r.InstanceDir(key)

	if err := r.files.Remove(filepath.Join(dir, stateFile)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errors.Wrap(ErrNotFound, "could not delete instance: %s", key)
		}

		return errors.Wrap(err, "could not delete state of instance: %s", key)
	}

	// A brrito that was killed in the middle of a write left a temporary file
	// here, and nothing would remove it after this.
	if err := r.files.RemoveAll(dir); err != nil {
		return errors.Wrap(err, "could not delete directory of instance: %s", key)
	}

	// The owner's directories go with its last instance, and the one for
	// secrets with the last file in it. Secrets the instance keeps stay, and
	// an owner who never had any has no such directory.
	if err := r.files.Remove(filepath.Dir(dir)); err != nil && !errors.Is(err, syscall.ENOTEMPTY) {
		return errors.Wrap(err, "could not delete directory of owner: %s", ownerDir(key))
	}

	err := r.files.Remove(filepath.Dir(r.SecretsPath(key)))
	if err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not delete secrets directory of owner: %s", ownerDir(key))
	}

	return nil
}

// List returns the key of every instance with recorded state, sorted by
// owner and then by name. The instances with no owner come first.
//
// It takes no lock, so a remove can take an entry away while it reads. It
// skips such an entry, and what Store never made: a stray file, or a
// directory with a name no key has. One of those would otherwise stop every
// command that starts from the list.
func (r *Repo) List() ([]Key, error) {
	dirs, err := r.Dirs()
	if err != nil {
		return nil, err
	}

	var keys []Key

	for _, key := range dirs {
		ok, err := r.isInstance(key)
		if err != nil {
			return nil, err
		}

		if ok {
			keys = append(keys, key)
		}
	}

	return keys, nil
}

// dirsOf returns the keys of the instance directories of one owner's
// directory.
func (r *Repo) dirsOf(root, dir string) ([]Key, error) {
	names, err := r.files.ReadDir(filepath.Join(root, dir))
	if err != nil {
		if notThere(err) {
			return nil, nil
		}

		return nil, errors.Wrap(err, "could not list instances of owner: %s", dir)
	}

	owner := dir
	if dir == machineDir {
		owner = ""
	}

	var keys []Key

	for _, name := range names {
		key := Key{Owner: owner, Name: name}
		if key.Validate() != nil {
			continue
		}

		ok, err := r.isDir(filepath.Join(root, dir, name))
		if err != nil {
			return nil, errors.Wrap(err, "could not list instance: %s", key)
		}

		if ok {
			keys = append(keys, key)
		}
	}

	return keys, nil
}

// isDir reports whether a directory is at a path. A file where an
// instance's directory would be holds nothing of an instance.
func (r *Repo) isDir(path string) (bool, error) {
	info, err := r.files.Stat(path)
	if err != nil {
		if notThere(err) {
			return false, nil
		}

		return false, err //nolint:wrapcheck // The caller names the instance.
	}

	return info.IsDir(), nil
}

// Dirs returns the key of every instance directory, sorted as List sorts,
// whether it holds a state file or not. A directory with a name no key has
// is none. An apply writes its journal into the directory before it records
// the instance, so one that was killed there left a directory List passes
// over.
func (r *Repo) Dirs() ([]Key, error) {
	root := filepath.Join(r.dir, instancesDir)

	owners, err := r.files.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}

		return nil, errors.Wrap(err, "could not list instances")
	}

	var keys []Key

	for _, dir := range owners {
		found, err := r.dirsOf(root, dir)
		if err != nil {
			return nil, err
		}

		keys = append(keys, found...)
	}

	// The directories come in the order of their names, where the one of
	// the instances with no owner is not first.
	slices.SortFunc(keys, func(a, b Key) int {
		return cmp.Or(cmp.Compare(a.Owner, b.Owner), cmp.Compare(a.Name, b.Name))
	})

	return keys, nil
}

// isInstance reports whether a directory below instances is one of an
// instance: its names make a key and it holds a state file.
func (r *Repo) isInstance(key Key) (bool, error) {
	// A directory without a state file is an instance that was never
	// stored, or one whose removal did not finish.
	if _, err := r.files.Stat(filepath.Join(r.InstanceDir(key), stateFile)); err != nil {
		if notThere(err) {
			return false, nil
		}

		return false, errors.Wrap(err, "could not list instance: %s", key)
	}

	return true, nil
}

// notThere reports an error for a path that is gone, or that runs through
// something that is not a directory.
func notThere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
