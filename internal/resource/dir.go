package resource

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"

	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/pkg/errors"
)

const KindDir = "dir"

type dirFiles interface {
	parentFiles

	Lstat(name string) (host.FileInfo, error)
	Chmod(name string, perm fs.FileMode) error
	RemoveAll(name string) error
}

// Dir is a directory an app keeps its config and data in.
type Dir struct {
	Path  string `json:"-"`
	Perm  Perm   `json:"perm"`
	Owner Owner  `json:"owner"`
	// Lasting marks a directory that holds what outlives a failed apply,
	// such as an account with a certificate authority that the authority
	// has on its books by then. Restore takes it away only while it is
	// empty.
	Lasting bool `json:"lasting,omitzero"`

	files dirFiles
}

func NewDir(files dirFiles, path string, perm Perm, owner Owner) *Dir {
	return &Dir{
		Path:  path,
		Perm:  perm,
		Owner: owner,
		files: files,
	}
}

// NewLastingDir builds a directory that Restore leaves alone once something
// is in it.
func NewLastingDir(files dirFiles, path string, perm Perm, owner Owner) *Dir {
	d := NewDir(files, path, perm, owner)
	d.Lasting = true

	return d
}

// LoadDir builds a directory from what state keeps of it.
func LoadDir(files dirFiles, id string, attrs jsontext.Value) (*Dir, error) {
	d := &Dir{Path: id, files: files}

	if err := json.Unmarshal(attrs, d); err != nil {
		return nil, errors.Wrap(err, "could not read directory from state: %s", id)
	}

	return d, nil
}

func (d *Dir) Kind() string {
	return KindDir
}

func (d *Dir) ID() string {
	return d.Path
}

func (d *Dir) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(d)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode directory: %s", d.Path)
	}

	return attrs, nil
}

func (d *Dir) Diff(_ context.Context) (Change, error) {
	if err := checkLinks(d.files, d.Path, d.Owner); err != nil {
		return Change{}, err
	}

	info, err := d.files.Lstat(d.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Change{Action: ActionCreate}, nil
		}

		return Change{}, errors.Wrap(err, "could not check directory: %s", d.Path)
	}

	// A symlink is the owner's own arrangement, such as config kept on
	// another disk. What it leads to is theirs to set up.
	if info.IsSymlink() {
		target, err := d.files.Stat(d.Path)
		if err != nil {
			return Change{}, errors.Wrap(err, "could not check directory: %s", d.Path)
		}

		if !target.IsDir() {
			return Change{}, errors.New("could not use %s as a directory: it is a symlink that leads to none", d.Path)
		}

		return Change{Action: ActionNone}, nil
	}

	if !info.IsDir() {
		return Change{}, errors.New("could not use %s as a directory: a file is in the way", d.Path)
	}

	var differences []Difference

	if have := Perm(info.Mode.Perm()); have != d.Perm {
		differences = append(differences, Difference{Field: "perm", Have: have.String(), Want: d.Perm.String()})
	}

	if have := (Owner{UID: info.UID, GID: info.GID}); have != d.Owner {
		differences = append(differences, Difference{Field: "owner", Have: have.String(), Want: d.Owner.String()})
	}

	return update(differences), nil
}

func (d *Dir) Apply(ctx context.Context) error {
	change, err := d.Diff(ctx)
	if err != nil {
		return err
	}

	switch change.Action {
	// Only a hook runs, and Diff never asks it of a directory.
	case ActionNone, ActionRun:
		return nil

	case ActionCreate:
		if err := createParents(d.files, d.Path, d.Owner); err != nil {
			return err
		}

		if err := d.files.Mkdir(d.Path, fs.FileMode(d.Perm)); err != nil {
			return errors.Wrap(err, "could not create directory: %s", d.Path)
		}

	case ActionUpdate:
		if err := d.files.Chmod(d.Path, fs.FileMode(d.Perm)); err != nil {
			return errors.Wrap(err, "could not set mode of directory: %s", d.Path)
		}
	}

	if err := d.files.Chown(d.Path, d.Owner.UID, d.Owner.GID); err != nil {
		return errors.Wrap(err, "could not set owner of directory: %s", d.Path)
	}

	return nil
}

// Stays reports whether Delete leaves the directory on the machine, which it
// does unless it is a purge. What an app wrote there is the user's data, and
// removing an instance is no reason to lose it.
func (d *Dir) Stays(purge bool) bool {
	return !purge
}

// Delete removes the directory and all in it, unless it stays. Directories
// above it stay either way.
func (d *Dir) Delete(_ context.Context, purge bool) error {
	if d.Stays(purge) {
		return nil
	}

	// Only the way to the directory is checked. A symlink in its place goes
	// as a link and takes nothing along, wherever it leads.
	if err := checkLinks(d.files, filepath.Dir(d.Path), d.Owner); err != nil {
		return err
	}

	if err := d.files.RemoveAll(d.Path); err != nil {
		return errors.Wrap(err, "could not remove directory: %s", d.Path)
	}

	return nil
}

type dirSnapshot struct {
	Exists bool `json:"exists"`
	// Kept marks a directory Apply leaves alone, so Restore does too.
	Kept  bool  `json:"kept,omitzero"`
	Perm  Perm  `json:"perm,omitzero"`
	Owner Owner `json:"owner,omitzero"`
	// Missing are the directories above it that Apply has to create.
	Missing []string `json:"missing,omitempty"`
}

func (d *Dir) Snapshot(_ context.Context) (jsontext.Value, error) {
	if err := checkLinks(d.files, d.Path, d.Owner); err != nil {
		return nil, err
	}

	var snapshot dirSnapshot

	info, err := d.files.Lstat(d.Path)

	switch {
	case err == nil:
		snapshot = dirSnapshot{
			Exists: true,
			Kept:   info.IsSymlink(),
			Perm:   Perm(info.Mode.Perm()),
			Owner:  Owner{UID: info.UID, GID: info.GID},
		}

	case errors.Is(err, fs.ErrNotExist):
		snapshot.Missing, err = missingParents(d.files, d.Path)
		if err != nil {
			return nil, err
		}

	default:
		return nil, errors.Wrap(err, "could not check directory: %s", d.Path)
	}

	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of directory: %s", d.Path)
	}

	return data, nil
}

// Restore puts the directory back as Snapshot found it. One that was not
// there goes with everything in it, since all of that came after, unless it
// is lasting.
func (d *Dir) Restore(_ context.Context, data jsontext.Value) error {
	var snapshot dirSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of directory: %s", d.Path)
	}

	if snapshot.Kept {
		return nil
	}

	if err := checkLinks(d.files, d.Path, d.Owner); err != nil {
		return err
	}

	if !snapshot.Exists && d.Lasting {
		// The directory goes as its parents do: last, and only empty.
		return removeParents(d.files, append(snapshot.Missing, d.Path))
	}

	if !snapshot.Exists {
		if err := d.files.RemoveAll(d.Path); err != nil {
			return errors.Wrap(err, "could not remove directory: %s", d.Path)
		}

		return removeParents(d.files, snapshot.Missing)
	}

	if err := d.files.Chmod(d.Path, fs.FileMode(snapshot.Perm)); err != nil {
		return errors.Wrap(err, "could not restore mode of directory: %s", d.Path)
	}

	if err := d.files.Chown(d.Path, snapshot.Owner.UID, snapshot.Owner.GID); err != nil {
		return errors.Wrap(err, "could not restore owner of directory: %s", d.Path)
	}

	return nil
}
