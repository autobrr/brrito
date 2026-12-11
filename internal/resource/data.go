package resource

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"io/fs"
	"path/filepath"
	"strconv"

	"github.com/autobrr/bale/pkg/errors"
)

const KindData = "data"

const (
	// The copies hold what the app keeps secret, such as API keys in a
	// database.
	dataDirMode  fs.FileMode = 0o700
	dataFileMode fs.FileMode = 0o600

	// restoreSuffix names the file a copy is put back through, next to the
	// one it replaces.
	restoreSuffix = ".bale-restore"
)

type dataFiles interface {
	parentFiles

	Open(name string) (io.ReadCloser, error)
	CreateFile(name string, r io.Reader, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	RemoveAll(name string) error
	Rename(oldname, newname string) error
}

// Data is the copy of an instance's data files that an apply keeps while it
// changes the version the instance runs. An app may change its data at the
// first start of a new version, as with a database it migrates, so that the
// version before cannot read it. An undo then needs the files as they were.
//
// It is no part of an instance, and state never holds one. Snapshot makes
// the copies, so the journal has them from before the version changes, and
// Restore puts them back. Delete drops them once the apply is over.
type Data struct {
	// Dir is where the copies are kept, a directory of root's.
	Dir string `json:"-"`
	// Files are the app's files, which lie in the home of Owner.
	Files []string `json:"files"`
	Owner Owner    `json:"owner"`

	files dataFiles
}

func NewData(files dataFiles, dir string, paths []string, owner Owner) *Data {
	return &Data{Dir: dir, Files: paths, Owner: owner, files: files}
}

// LoadData builds the data of an apply from what its journal keeps of it.
func LoadData(files dataFiles, id string, attrs jsontext.Value) (*Data, error) {
	d := &Data{Dir: id, files: files}

	if err := json.Unmarshal(attrs, d); err != nil {
		return nil, errors.Wrap(err, "could not read data from the journal: %s", id)
	}

	return d, nil
}

func (d *Data) Kind() string {
	return KindData
}

func (d *Data) ID() string {
	return d.Dir
}

func (d *Data) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(d)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode data: %s", d.Dir)
	}

	return attrs, nil
}

// Diff has nothing to compare: the files are the app's to change.
func (d *Data) Diff(_ context.Context) (Change, error) {
	return Change{Action: ActionNone}, nil
}

func (d *Data) Apply(_ context.Context) error {
	return nil
}

func (d *Data) Stays(_ bool) bool {
	return false
}

// Delete removes the copies and leaves the app's files alone.
func (d *Data) Delete(_ context.Context, _ bool) error {
	if err := d.files.RemoveAll(d.Dir); err != nil {
		return errors.Wrap(err, "could not remove the copy of the data: %s", d.Dir)
	}

	return nil
}

type dataSnapshot struct {
	Files []dataFile `json:"files"`
}

// dataFile is one file as Snapshot found it. The copy of the nth is named n.
type dataFile struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	Perm   Perm   `json:"perm,omitzero"`
	Owner  Owner  `json:"owner,omitzero"`
}

// Snapshot copies the files into Dir and returns what each one was. The app
// has to be stopped: a copy of a database that is being written is no
// database.
//
// It leaves no half a copy behind when it fails, and it starts over on what
// an earlier one left.
func (d *Data) Snapshot(ctx context.Context) (jsontext.Value, error) {
	if err := d.files.RemoveAll(d.Dir); err != nil {
		return nil, errors.Wrap(err, "could not keep a copy of the data: %s", d.Dir)
	}

	if err := d.files.MkdirAll(d.Dir, dataDirMode); err != nil {
		return nil, errors.Wrap(err, "could not keep a copy of the data: %s", d.Dir)
	}

	snapshot := dataSnapshot{Files: make([]dataFile, 0, len(d.Files))}

	for n, path := range d.Files {
		file, err := d.keep(ctx, path, d.copyPath(n))
		if err != nil {
			// Best effort. The copy already failed, and that is the error to report.
			_ = d.files.RemoveAll(d.Dir)

			return nil, err
		}

		snapshot.Files = append(snapshot.Files, file)
	}

	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of the data: %s", d.Dir)
	}

	return data, nil
}

func (d *Data) copyPath(n int) string {
	return filepath.Join(d.Dir, strconv.Itoa(n))
}

// keep copies one file. Only a file is copied: read through a symlink, the
// copy would hold what the link leads to, and a restore would hand that to
// the owner.
func (d *Data) keep(ctx context.Context, path, to string) (dataFile, error) {
	if err := ctx.Err(); err != nil {
		return dataFile{}, errors.Wrap(err, "could not keep a copy of %s", path)
	}

	if err := checkLinks(d.files, filepath.Dir(path), d.Owner); err != nil {
		return dataFile{}, err
	}

	info, err := d.files.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return dataFile{Path: path}, nil
		}

		return dataFile{}, errors.Wrap(err, "could not keep a copy of %s", path)
	}

	if !info.Mode.IsRegular() {
		return dataFile{}, errors.New("could not keep a copy of %s: it is no file", path)
	}

	if err := d.copy(ctx, path, to, dataFileMode); err != nil {
		return dataFile{}, errors.Wrap(err, "could not keep a copy of %s", path)
	}

	return dataFile{
		Path:   path,
		Exists: true,
		Perm:   Perm(info.Mode.Perm()),
		Owner:  Owner{UID: info.UID, GID: info.GID},
	}, nil
}

// copy streams a file, which may be a database of any size, and stops when
// the apply is canceled.
func (d *Data) copy(ctx context.Context, from, to string, perm fs.FileMode) error {
	source, err := d.files.Open(from)
	if err != nil {
		return err //nolint:wrapcheck // The callers wrap it.
	}

	defer source.Close()

	return d.files.CreateFile(to, &contextReader{ctx: ctx, r: source}, perm) //nolint:wrapcheck // The callers wrap it.
}

// contextReader fails a read once its context is done.
type contextReader struct {
	ctx context.Context //nolint:containedctx // It lives for one copy, and io.Reader has no place for it.
	r   io.Reader
}

func (c *contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err //nolint:wrapcheck // CreateFile wraps it.
	}

	return c.r.Read(p) //nolint:wrapcheck // CreateFile wraps it.
}

// Restore puts every file back as Snapshot found it, and takes away one that
// was not there, which the newer version made. It then drops the copies.
//
// A copy goes to a file next to the one it replaces and is renamed over it,
// so no reader finds half a database, and a symlink put at the file's path
// since is replaced and not written through.
func (d *Data) Restore(ctx context.Context, data jsontext.Value) error {
	var snapshot dataSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of the data: %s", d.Dir)
	}

	for n, file := range snapshot.Files {
		if err := d.putBack(ctx, file, d.copyPath(n)); err != nil {
			return err
		}
	}

	return d.Delete(ctx, false)
}

func (d *Data) putBack(ctx context.Context, file dataFile, from string) error {
	if err := checkLinks(d.files, filepath.Dir(file.Path), d.Owner); err != nil {
		return err
	}

	if !file.Exists {
		if err := d.files.Remove(file.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errors.Wrap(err, "could not remove %s, which was not there before", file.Path)
		}

		return nil
	}

	tmp := file.Path + restoreSuffix

	// An undo that was cut off may have left one.
	if err := d.files.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not put back %s", file.Path)
	}

	if err := d.copy(ctx, from, tmp, fs.FileMode(file.Perm)); err != nil {
		return errors.Wrap(err, "could not put back %s", file.Path)
	}

	if err := d.files.Chown(tmp, file.Owner.UID, file.Owner.GID); err != nil {
		return errors.Wrap(err, "could not put back %s", file.Path)
	}

	if err := d.files.Rename(tmp, file.Path); err != nil {
		return errors.Wrap(err, "could not put back %s", file.Path)
	}

	return nil
}
