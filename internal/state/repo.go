package state

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"
	"syscall"

	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/pkg/errors"
)

const (
	instancesDir = "instances"
	stateFile    = "state.json"
	lockFile     = "lock"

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

// Repo reads and writes instance state below one directory, /var/lib/bale on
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
	return filepath.Join(r.dir, instancesDir, key.Owner, key.Name)
}

// Lock takes the one lock that makes applies wait their turn. It does not
// wait itself: while another bale holds the lock it fails at once.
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

	var instance Instance
	if err := json.Unmarshal(data, &instance); err != nil {
		return nil, errors.Wrap(err, "could not parse state of instance: %s", key)
	}

	if instance.Schema < 1 {
		return nil, errors.New("could not read state of instance %s: no schema version", key)
	}

	if instance.Schema > SchemaVersion {
		return nil, errors.New("could not read state of instance %s: schema %d is newer than this bale, which reads up to %d", key, instance.Schema, SchemaVersion)
	}

	if instance.Key != key {
		return nil, errors.New("could not read state of instance %s: the file belongs to instance %s", key, instance.Key)
	}

	return &instance, nil
}

// Store writes the state of an instance, replacing what was recorded before.
func (r *Repo) Store(instance *Instance) error {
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

	// A bale that was killed in the middle of a write left a temporary file
	// here, and nothing would remove it after this.
	if err := r.files.RemoveAll(dir); err != nil {
		return errors.Wrap(err, "could not delete directory of instance: %s", key)
	}

	// The owner's directory goes with its last instance.
	if err := r.files.Remove(filepath.Dir(dir)); err != nil && !errors.Is(err, syscall.ENOTEMPTY) {
		return errors.Wrap(err, "could not delete directory of owner: %s", key.Owner)
	}

	return nil
}

// List returns the key of every instance with recorded state, sorted by
// owner and then by name.
func (r *Repo) List() ([]Key, error) {
	root := filepath.Join(r.dir, instancesDir)

	owners, err := r.files.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}

		return nil, errors.Wrap(err, "could not list instances")
	}

	var keys []Key

	for _, owner := range owners {
		names, err := r.files.ReadDir(filepath.Join(root, owner))
		if err != nil {
			return nil, errors.Wrap(err, "could not list instances of owner: %s", owner)
		}

		for _, name := range names {
			key := Key{Owner: owner, Name: name}

			// A directory without a state file is an instance that was never
			// stored, or one whose removal did not finish.
			if _, err := r.files.Stat(filepath.Join(r.InstanceDir(key), stateFile)); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}

				return nil, errors.Wrap(err, "could not list instance: %s", key)
			}

			keys = append(keys, key)
		}
	}

	return keys, nil
}
