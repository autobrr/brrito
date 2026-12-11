package desired

import (
	"io/fs"
	"path/filepath"

	"github.com/autobrr/bale/pkg/errors"
)

const (
	// Inputs can hold values other users should not read, as in state.
	fileMode fs.FileMode = 0o600
	dirMode  fs.FileMode = 0o755
)

type files interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Lock(name string) (func() error, error)
}

// Repo reads and writes the file at one path, /etc/bale/bale.toml on a real
// machine.
type Repo struct {
	files files
	path  string
	lock  string
}

// NewRepo returns the repo for the file at path. lock is the file the
// commands lock while they read, write and apply it.
func NewRepo(files files, path, lock string) *Repo {
	return &Repo{
		files: files,
		path:  path,
		lock:  lock,
	}
}

// Path is where the file lives.
func (r *Repo) Path() string {
	return r.path
}

// Lock keeps two commands from changing the file at the same time. It is
// taken before the file is read and held until its apply ends, so the file
// a command wrote is the one it applied. Like the state lock, it does not
// wait.
func (r *Repo) Lock() (func() error, error) {
	if err := r.files.MkdirAll(filepath.Dir(r.lock), dirMode); err != nil {
		return nil, errors.Wrap(err, "could not create directory of lock: %s", r.lock)
	}

	unlock, err := r.files.Lock(r.lock)
	if err != nil {
		return nil, errors.Wrap(err, "could not lock desired state")
	}

	return unlock, nil
}

// Read returns the file. An error matches fs.ErrNotExist when there is none
// yet.
func (r *Repo) Read() (*File, error) {
	return r.ReadFrom(r.path)
}

// ReadFrom reads a file at another path, such as the one bale apply
// --config names.
func (r *Repo) ReadFrom(path string) (*File, error) {
	data, err := r.files.ReadFile(path)
	if err != nil {
		return nil, errors.Wrap(err, "could not read %s", path)
	}

	return Parse(path, data)
}

// Write replaces the file.
func (r *Repo) Write(f *File) error {
	if err := f.Validate(); err != nil {
		return errors.Wrap(err, "invalid desired state")
	}

	data, err := f.Encode()
	if err != nil {
		return err
	}

	if err := r.files.MkdirAll(filepath.Dir(r.path), dirMode); err != nil {
		return errors.Wrap(err, "could not create directory of %s", r.path)
	}

	if err := r.files.WriteFile(r.path, data, fileMode); err != nil {
		return errors.Wrap(err, "could not write %s", r.path)
	}

	return nil
}
