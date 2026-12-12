package resource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const KindFile = "file"

// maxFileSize is the most a file in the place of a managed one may hold.
// Diff reads what is there and Snapshot keeps a copy of it in the journal,
// and the owner of the directory decides how much that is.
const maxFileSize = 8 << 20

// Mode says who a file belongs to once it is written.
type Mode string

const (
	// ModeSeed writes the file when it is missing and never again. From
	// then on it is the app's and the user's to change.
	ModeSeed Mode = "seed"
	// ModeManaged keeps the file as brrito wrote it. A change is drift, which
	// Diff reports and Apply undoes.
	ModeManaged Mode = "managed"
	// ModeKeep is managed as long as the instance lives, and stays after it
	// unless the remove purges. It holds what the instance's seeded files were
	// made from, such as the password whose hash a config holds, so that a
	// later install finds it again next to the config that stayed.
	ModeKeep Mode = "keep"
)

func (m Mode) String() string {
	return string(m)
}

type fileFiles interface {
	parentFiles

	Lstat(name string) (host.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
}

// File is a file brrito writes for an app, such as its config.
type File struct {
	Path  string `json:"-"`
	Mode  Mode   `json:"mode"`
	Perm  Perm   `json:"perm"`
	Owner Owner  `json:"owner"`
	// SHA256 is the hash of the content brrito writes.
	SHA256 string `json:"sha256"`

	content []byte
	// recorded marks a file built from state, which keeps the hash and not
	// the content. It can be deleted and restored, and not written.
	recorded bool
	// lookup finds the owner when the file is compared and applied, and
	// pending says the last look found no such user yet.
	lookup  OwnerLookup
	pending bool
	files   fileFiles
}

// OwnedLater has the file look its owner up when it is compared and when it
// is applied, for a user that a step before it makes. State keeps the
// numbers the apply found.
func (f *File) OwnedLater(lookup OwnerLookup) *File {
	f.lookup = lookup

	return f
}

func NewFile(files fileFiles, path string, content []byte, mode Mode, perm Perm, owner Owner) *File {
	sum := sha256.Sum256(content)

	return &File{
		Path:    path,
		Mode:    mode,
		Perm:    perm,
		Owner:   owner,
		SHA256:  hex.EncodeToString(sum[:]),
		content: content,
		files:   files,
	}
}

// LoadFile builds a file from what state keeps of it.
func LoadFile(files fileFiles, id string, attrs jsontext.Value) (*File, error) {
	f := &File{Path: id, recorded: true, files: files}

	if err := json.Unmarshal(attrs, f); err != nil {
		return nil, errors.Wrap(err, "could not read file from state: %s", id)
	}

	// A mode this brrito does not know says nothing on whether the file is
	// the user's to keep, and Delete is not the place to guess.
	if f.Mode != ModeSeed && f.Mode != ModeManaged && f.Mode != ModeKeep {
		return nil, errors.New("state holds file %s in mode '%s', which this brrito does not know", id, f.Mode)
	}

	return f, nil
}

func (f *File) Kind() string {
	return KindFile
}

func (f *File) ID() string {
	return f.Path
}

func (f *File) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(f)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode file: %s", f.Path)
	}

	return attrs, nil
}

func (f *File) Diff(_ context.Context) (Change, error) {
	var err error
	if f.pending, err = own(&f.Owner, f.lookup); err != nil {
		return Change{}, errors.Wrap(err, "could not find the owner of file: %s", f.Path)
	}

	if err := checkLinks(f.files, filepath.Dir(f.Path), f.Owner); err != nil {
		return Change{}, err
	}

	info, err := f.files.Lstat(f.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Change{Action: ActionCreate}, nil
		}

		return Change{}, errors.Wrap(err, "could not check file: %s", f.Path)
	}

	if info.IsDir() {
		return Change{}, errors.New("could not use %s as a file: a directory is in the way", f.Path)
	}

	// Whatever is there by now is the app's and the user's.
	if f.Mode == ModeSeed {
		return Change{Action: ActionNone}, nil
	}

	// Writing would replace the link with a file, and whoever made the link
	// did not ask for that.
	if info.IsSymlink() {
		return Change{}, errors.New("could not use %s as a file: a symlink is in the way", f.Path)
	}

	// Reading a pipe would wait for a writer that may never come.
	if !info.Mode.IsRegular() {
		return Change{}, errors.New("could not use %s as a file: something that is no file is in the way", f.Path)
	}

	if info.Size > maxFileSize {
		return Change{}, errors.New("could not use %s as a file: what is there holds %d bytes, more than the %d brrito keeps a copy of", f.Path, info.Size, maxFileSize)
	}

	data, err := f.files.ReadFile(f.Path)
	if err != nil {
		return Change{}, errors.Wrap(err, "could not check file: %s", f.Path)
	}

	var differences []Difference

	sum := sha256.Sum256(data)
	if have := hex.EncodeToString(sum[:]); have != f.SHA256 {
		differences = append(differences, Difference{Field: "sha256", Have: have, Want: f.SHA256})
	}

	if have := Perm(info.Mode.Perm()); have != f.Perm {
		differences = append(differences, Difference{Field: "perm", Have: have.String(), Want: f.Perm.String()})
	}

	switch have := (Owner{UID: info.UID, GID: info.GID}); {
	case f.pending:
		// A file from before the user is the user's once it is made.
		differences = append(differences, Difference{Field: "owner", Have: have.String(), Want: laterOwner})
	case have != f.Owner:
		differences = append(differences, Difference{Field: "owner", Have: have.String(), Want: f.Owner.String()})
	}

	return update(differences), nil
}

func (f *File) Apply(ctx context.Context) error {
	if f.recorded {
		return errors.New("could not write file %s: state keeps its hash and not its content", f.Path)
	}

	change, err := f.Diff(ctx)
	if err != nil {
		return err
	}

	if change.Action == ActionNone {
		return nil
	}

	if f.pending {
		return errors.New("could not write file %s: the user it belongs to is not there", f.Path)
	}

	if err := createParents(f.files, f.Path, f.Owner); err != nil {
		return err
	}

	if err := f.files.WriteFile(f.Path, f.content, fs.FileMode(f.Perm)); err != nil {
		return errors.Wrap(err, "could not write file: %s", f.Path)
	}

	if err := f.files.Chown(f.Path, f.Owner.UID, f.Owner.GID); err != nil {
		return errors.Wrap(err, "could not set owner of file: %s", f.Path)
	}

	return nil
}

// Stays reports whether Delete leaves the file on the machine. A seeded file
// holds what the user made of it, and a kept one what that was made from, so
// they go only on a purge.
func (f *File) Stays(purge bool) bool {
	return (f.Mode == ModeSeed || f.Mode == ModeKeep) && !purge
}

// Delete removes the file, unless it stays.
func (f *File) Delete(_ context.Context, purge bool) error {
	if f.Stays(purge) {
		return nil
	}

	if err := checkLinks(f.files, filepath.Dir(f.Path), f.Owner); err != nil {
		return err
	}

	if err := f.files.Remove(f.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove file: %s", f.Path)
	}

	return nil
}

type fileSnapshot struct {
	Exists bool `json:"exists"`
	// Kept marks a file Apply leaves alone, so Restore does too.
	Kept    bool   `json:"kept,omitzero"`
	Content []byte `json:"content,omitempty"`
	Perm    Perm   `json:"perm,omitzero"`
	Owner   Owner  `json:"owner,omitzero"`
	// Missing are the directories above it that Apply has to create.
	Missing []string `json:"missing,omitempty"`
}

func (f *File) Snapshot(_ context.Context) (jsontext.Value, error) {
	snapshot, err := f.snapshot()
	if err != nil {
		return nil, err
	}

	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of file: %s", f.Path)
	}

	return data, nil
}

func (f *File) snapshot() (fileSnapshot, error) {
	if err := checkLinks(f.files, filepath.Dir(f.Path), f.Owner); err != nil {
		return fileSnapshot{}, err
	}

	info, err := f.files.Lstat(f.Path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return fileSnapshot{}, errors.Wrap(err, "could not check file: %s", f.Path)
		}

		missing, err := missingParents(f.files, f.Path)
		if err != nil {
			return fileSnapshot{}, err
		}

		return fileSnapshot{Missing: missing}, nil
	}

	// Apply writes over a managed or a kept file, and over nothing else.
	if f.Mode == ModeSeed || !info.Mode.IsRegular() {
		return fileSnapshot{Exists: true, Kept: true}, nil
	}

	if info.Size > maxFileSize {
		return fileSnapshot{}, errors.New("could not keep a copy of file %s: it holds %d bytes, more than the %d brrito keeps", f.Path, info.Size, maxFileSize)
	}

	content, err := f.files.ReadFile(f.Path)
	if err != nil {
		return fileSnapshot{}, errors.Wrap(err, "could not keep a copy of file: %s", f.Path)
	}

	return fileSnapshot{
		Exists:  true,
		Content: content,
		Perm:    Perm(info.Mode.Perm()),
		Owner:   Owner{UID: info.UID, GID: info.GID},
	}, nil
}

// Restore puts the file back as Snapshot found it.
func (f *File) Restore(_ context.Context, data jsontext.Value) error {
	var snapshot fileSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of file: %s", f.Path)
	}

	if snapshot.Kept {
		return nil
	}

	if err := checkLinks(f.files, filepath.Dir(f.Path), f.Owner); err != nil {
		return err
	}

	if !snapshot.Exists {
		if err := f.files.Remove(f.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errors.Wrap(err, "could not remove file: %s", f.Path)
		}

		return removeParents(f.files, snapshot.Missing)
	}

	if err := f.files.WriteFile(f.Path, snapshot.Content, fs.FileMode(snapshot.Perm)); err != nil {
		return errors.Wrap(err, "could not restore file: %s", f.Path)
	}

	if err := f.files.Chown(f.Path, snapshot.Owner.UID, snapshot.Owner.GID); err != nil {
		return errors.Wrap(err, "could not restore owner of file: %s", f.Path)
	}

	return nil
}
