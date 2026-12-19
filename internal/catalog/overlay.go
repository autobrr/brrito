package catalog

import (
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/pkg/errors"
)

// Names returns the name of every recipe directory in fsys, sorted. A name
// that starts with a dot or an underscore is not a recipe, as with Go's
// packages: the shipped tree is embedded whole, and what an editor or a tool
// left in it would otherwise count as one.
func Names(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, errors.Wrap(err, "could not list recipes")
	}

	names := make([]string, 0, len(entries))

	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_") {
			continue
		}

		names = append(names, entry.Name())
	}

	return names, nil
}

// Overlay lays recipe directories over a catalog's tree: each of dirs, keyed
// by the name of the recipe it holds, stands in for the recipe of that name
// in base, or is added beside them. What a recipe of dirs requires still
// comes from base.
//
// It is for the commands that work on a recipe an author is writing, such
// as brrito recipe lint ./recipes/netronome. An install never reads a
// recipe from outside the binary.
func Overlay(base fs.FS, dirs map[string]fs.FS) fs.FS {
	return &overlay{base: base, dirs: maps.Clone(dirs)}
}

type overlay struct {
	base fs.FS
	dirs map[string]fs.FS
}

// route returns the tree a path is in and the path inside it.
func (o *overlay) route(name string) (fs.FS, string) {
	first, rest, _ := strings.Cut(name, "/")

	dir, ok := o.dirs[first]
	if !ok {
		return o.base, name
	}

	if rest == "" {
		return dir, "."
	}

	return dir, rest
}

func (o *overlay) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}

	if name == "." {
		entries, err := o.ReadDir(".")
		if err != nil {
			return nil, err
		}

		return &rootDir{entries: entries}, nil
	}

	fsys, inner := o.route(name)

	file, err := fsys.Open(inner)
	if err != nil {
		return nil, err //nolint:wrapcheck // An fs.FS returns the *fs.PathError of the tree it reads, as fs.Sub does.
	}

	// The root of a laid directory calls itself ".", and in the overlay it
	// has the recipe's name.
	if inner == "." && inner != name {
		return &namedDir{File: file, name: name}, nil
	}

	return file, nil
}

func (o *overlay) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}

	if name != "." {
		fsys, inner := o.route(name)

		return fs.ReadDir(fsys, inner) //nolint:wrapcheck // As Open.
	}

	entries, err := fs.ReadDir(o.base, ".")
	if err != nil {
		return nil, err //nolint:wrapcheck // As Open.
	}

	entries = slices.DeleteFunc(entries, func(entry fs.DirEntry) bool {
		_, laid := o.dirs[entry.Name()]

		return laid
	})

	for name, dir := range o.dirs {
		var info fs.FileInfo = dirInfo(name)

		// The entry says what Open of it says, as fs.FS has it.
		if stat, err := fs.Stat(dir, "."); err == nil {
			info = renamed{FileInfo: stat, name: name}
		}

		entries = append(entries, fs.FileInfoToDirEntry(info))
	}

	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })

	return entries, nil
}

// Sub hands out a laid directory itself, so that a recipe read from it is
// read from the author's tree with nothing in between.
func (o *overlay) Sub(name string) (fs.FS, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "sub", Path: name, Err: fs.ErrInvalid}
	}

	if name == "." {
		return o, nil
	}

	fsys, inner := o.route(name)

	return fs.Sub(fsys, inner) //nolint:wrapcheck // As Open.
}

// dirInfo describes a laid directory in the listing of the root.
type dirInfo string

func (d dirInfo) Name() string       { return string(d) }
func (d dirInfo) Size() int64        { return 0 }
func (d dirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o555 }
func (d dirInfo) ModTime() time.Time { return time.Time{} }
func (d dirInfo) IsDir() bool        { return true }
func (d dirInfo) Sys() any           { return nil }

// namedDir is the root of a laid directory, under the name it has in the
// overlay.
type namedDir struct {
	fs.File

	name string
}

func (d *namedDir) Stat() (fs.FileInfo, error) {
	info, err := d.File.Stat()
	if err != nil {
		return nil, err //nolint:wrapcheck // As Open.
	}

	return renamed{FileInfo: info, name: d.name}, nil
}

func (d *namedDir) ReadDir(n int) ([]fs.DirEntry, error) {
	dir, ok := d.File.(fs.ReadDirFile)
	if !ok {
		return nil, &fs.PathError{Op: "readdir", Path: d.name, Err: fs.ErrInvalid}
	}

	return dir.ReadDir(n) //nolint:wrapcheck // As Open.
}

type renamed struct {
	fs.FileInfo

	name string
}

func (r renamed) Name() string { return r.name }

// rootDir is the root of an overlay opened as a directory.
type rootDir struct {
	entries []fs.DirEntry
	read    int
}

func (d *rootDir) Stat() (fs.FileInfo, error) { return dirInfo("."), nil }
func (d *rootDir) Close() error               { return nil }

func (d *rootDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: ".", Err: fs.ErrInvalid}
}

func (d *rootDir) ReadDir(n int) ([]fs.DirEntry, error) {
	rest := d.entries[d.read:]

	if n <= 0 {
		d.read = len(d.entries)

		return rest, nil
	}

	if len(rest) == 0 {
		return nil, io.EOF
	}

	rest = rest[:min(n, len(rest))]
	d.read += len(rest)

	return rest, nil
}
