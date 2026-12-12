package resource

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const KindData = "data"

const (
	// The copies hold what the app keeps secret, such as API keys in a
	// database.
	dataDirMode  fs.FileMode = 0o700
	dataFileMode fs.FileMode = 0o600

	// restoreSuffix names the file a copy is put back through, next to the
	// one it replaces.
	restoreSuffix = ".brrito-restore"
)

type dataFiles interface {
	parentFiles

	Open(name string) (io.ReadCloser, error)
	OpenRegular(name string) (io.ReadCloser, host.FileInfo, error)
	Sync(name string) error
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
// Restore puts them back. Delete drops them, which is the engine's to ask
// once the journal that names them is gone.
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
// an earlier one left. The copies are on disk when it returns, since the
// journal that names them is.
func (d *Data) Snapshot(ctx context.Context) (jsontext.Value, error) {
	if err := d.files.RemoveAll(d.Dir); err != nil {
		return nil, errors.Wrap(err, "could not keep a copy of the data: %s", d.Dir)
	}

	if err := d.files.MkdirAll(d.Dir, dataDirMode); err != nil {
		return nil, errors.Wrap(err, "could not keep a copy of the data: %s", d.Dir)
	}

	snapshot, err := d.keepAll(ctx)
	if err != nil {
		// Best effort. The copy already failed, and that is the error to report.
		_ = d.files.RemoveAll(d.Dir)

		return nil, err
	}

	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of the data: %s", d.Dir)
	}

	return data, nil
}

func (d *Data) keepAll(ctx context.Context) (dataSnapshot, error) {
	snapshot := dataSnapshot{Files: make([]dataFile, 0, len(d.Files))}

	for n, path := range d.Files {
		file, err := d.keep(ctx, path, d.copyPath(n))
		if err != nil {
			return dataSnapshot{}, err
		}

		snapshot.Files = append(snapshot.Files, file)
	}

	if err := d.files.Sync(d.Dir); err != nil {
		return dataSnapshot{}, errors.Wrap(err, "could not keep a copy of the data: %s", d.Dir)
	}

	return snapshot, nil
}

func (d *Data) copyPath(n int) string {
	return filepath.Join(d.Dir, strconv.Itoa(n))
}

// keep copies one file. Only a file of the owner's is copied. Read through a
// symlink, or from a hard link to a file of someone else's, the copy would
// hold what the owner cannot read, and a restore would hand it to them.
//
// What the file is comes from the open file and not from its name, which the
// owner can point elsewhere between a check and the open.
func (d *Data) keep(ctx context.Context, path, to string) (dataFile, error) {
	if err := ctx.Err(); err != nil {
		return dataFile{}, errors.Wrap(err, "could not keep a copy of %s", path)
	}

	if err := checkLinks(d.files, filepath.Dir(path), d.Owner); err != nil {
		return dataFile{}, err
	}

	source, info, err := d.files.OpenRegular(path)

	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		return dataFile{Path: path}, nil
	case errors.Is(err, host.ErrNotFile):
		return dataFile{}, errors.New("could not keep a copy of %s: it is no file", path)
	default:
		return dataFile{}, errors.Wrap(err, "could not keep a copy of %s", path)
	}

	defer source.Close()

	if info.UID != d.Owner.UID {
		return dataFile{}, errors.New("could not keep a copy of %s: it belongs to user %d and not to %d", path, info.UID, d.Owner.UID)
	}

	if err := d.files.CreateFile(to, &contextReader{ctx: ctx, r: source}, dataFileMode); err != nil {
		return dataFile{}, errors.Wrap(err, "could not keep a copy of %s", path)
	}

	return dataFile{
		Path:   path,
		Exists: true,
		Perm:   Perm(info.Mode.Perm()),
		Owner:  Owner{UID: info.UID, GID: info.GID},
	}, nil
}

// contextReader fails a read once its context is done, so a copy of a file
// of any size stops when the apply is canceled.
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
// was not there, which the newer version made. The copies stay, for an undo
// that has to run again.
//
// Every copy first goes to a file next to the one it replaces. Only when all
// of them are there are they renamed into place. A restore that fails for
// one file while it copies, as on a full disk, then leaves the app's files
// as they were. The rename also means no reader finds half a file, and a
// symlink put at the file's path since is replaced and not written through.
//
// A rename or a remove that fails leaves the files it is of as the newer
// version made them, next to the others that went back. The restore still
// takes every other file, and its error is the caller's sign to run it
// again before anything reads the files.
func (d *Data) Restore(ctx context.Context, data jsontext.Value) error {
	var snapshot dataSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of the data: %s", d.Dir)
	}

	staged, err := d.stage(ctx, snapshot)
	if err != nil {
		d.unstage(staged)

		return err
	}

	var (
		dirs     []string
		failures []error
	)

	for _, file := range snapshot.Files {
		changed, err := d.place(file)
		if err != nil {
			failures = append(failures, err)

			continue
		}

		if dir := filepath.Dir(file.Path); changed && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}

	if len(failures) > 0 {
		d.unstage(staged)

		return errors.Join(failures...)
	}

	// The files are on disk before the engine drops the copies.
	for _, dir := range dirs {
		if err := d.files.Sync(dir); err != nil {
			return errors.Wrap(err, "could not put back the data in %s", dir)
		}
	}

	return nil
}

// unstage removes what stage wrote and no rename took. Best effort: the
// restore already failed, and that is the error to report.
func (d *Data) unstage(staged []string) {
	for _, tmp := range staged {
		_ = d.files.Remove(tmp)
	}
}

// place renames the staged copy of a file into place, or removes a file
// that was not there before. It says whether it changed the directory.
func (d *Data) place(file dataFile) (bool, error) {
	if file.Exists {
		if err := d.files.Rename(file.Path+restoreSuffix, file.Path); err != nil {
			return false, errors.Wrap(err, "could not put back %s", file.Path)
		}

		return true, nil
	}

	err := d.files.Remove(file.Path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, errors.Wrap(err, "could not remove %s, which was not there before", file.Path)
	}

	return err == nil, nil
}

// stage writes each copy next to the file it is to replace, and returns the
// files it wrote, also when it fails.
func (d *Data) stage(ctx context.Context, snapshot dataSnapshot) ([]string, error) {
	var staged []string

	for n, file := range snapshot.Files {
		if err := checkLinks(d.files, filepath.Dir(file.Path), d.Owner); err != nil {
			return staged, err
		}

		if !file.Exists {
			continue
		}

		tmp := file.Path + restoreSuffix

		// An undo that was cut off may have left one.
		if err := d.files.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return staged, errors.Wrap(err, "could not put back %s", file.Path)
		}

		source, err := d.files.Open(d.copyPath(n))
		if err != nil {
			return staged, errors.Wrap(err, "could not put back %s", file.Path)
		}

		staged = append(staged, tmp)

		err = d.files.CreateFile(tmp, &contextReader{ctx: ctx, r: source}, fs.FileMode(file.Perm))
		_ = source.Close()

		if err != nil {
			return staged, errors.Wrap(err, "could not put back %s", file.Path)
		}

		if err := d.files.Chown(tmp, file.Owner.UID, file.Owner.GID); err != nil {
			return staged, errors.Wrap(err, "could not put back %s", file.Path)
		}
	}

	return staged, nil
}
