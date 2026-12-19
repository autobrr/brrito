package recipe

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// LockEmbedded is the origin of the versions.lock in a recipe's own
// directory, the one a released brrito embeds. A lock that reaches a machine
// on its own, by an update channel, will carry another.
const LockEmbedded = "embedded"

// readFS hands out the files of a recipe and keeps a copy of each one it
// reads, so the digest covers whatever Parse took in, whichever loader read
// it. Stat and ReadDir pass through, so that a check for a file that must not
// be there, or a walk of a directory, reads no content.
type readFS struct {
	fsys fs.FS
	read map[string][]byte
}

func newReadFS(fsys fs.FS) *readFS {
	return &readFS{
		fsys: fsys,
		read: map[string][]byte{},
	}
}

// Each method hands back the error of fsys as it is, as an fs.FS has to: the
// caller wraps it, and reads the *fs.PathError in it.
func (r *readFS) Open(name string) (fs.File, error) {
	f, err := r.fsys.Open(name)
	if err != nil {
		return nil, err //nolint:wrapcheck // See above.
	}

	info, err := f.Stat()
	if err != nil {
		f.Close()

		return nil, err //nolint:wrapcheck // See Open.
	}

	if info.IsDir() {
		return f, nil
	}

	// The file is read whole here, and the caller reads the copy that went
	// into the digest. A second read of a file on disk could see another
	// content than the caller did.
	data, err := io.ReadAll(f)
	f.Close()

	if err != nil {
		return nil, &fs.PathError{Op: "read", Path: name, Err: err}
	}

	r.keep(name, data)

	return &readFile{Reader: bytes.NewReader(data), info: info}, nil
}

// readFile is a file readFS has read, served from the copy it kept.
type readFile struct {
	*bytes.Reader

	info fs.FileInfo
}

func (f *readFile) Stat() (fs.FileInfo, error) {
	return f.info, nil
}

func (f *readFile) Close() error {
	return nil
}

func (r *readFS) ReadFile(name string) ([]byte, error) {
	data, err := fs.ReadFile(r.fsys, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // See Open.
	}

	// fs.ReadFileFS lets the caller change the slice it gets.
	r.keep(name, slices.Clone(data))

	return data, nil
}

func (r *readFS) Stat(name string) (fs.FileInfo, error) {
	return fs.Stat(r.fsys, name) //nolint:wrapcheck // See Open.
}

func (r *readFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return fs.ReadDir(r.fsys, name) //nolint:wrapcheck // See Open.
}

func (r *readFS) keep(name string, data []byte) {
	r.read[name] = data
}

// digest is the recipe's digest: every file Parse read but versions.lock,
// each as sha256sum prints it, sorted by path, and hashed again.
//
// The lock stays out. A lock is meant to change on its own, by a bump today
// and by an update channel later, and a lock that moves an instance to
// another version leaves the recipe that renders it as it was. State records
// the lock's part by the version, the artifact and the lock's origin.
//
// A file the recipe's directory holds and Parse does not read, such as an
// upstream.toml or a README, renders nothing and stays out too. So does the
// directory's name, which the catalog holds to the recipe's name.
func (r *readFS) digest() (string, error) {
	var b strings.Builder

	for _, name := range slices.Sorted(maps.Keys(r.read)) {
		if name == lockFile {
			continue
		}

		// One line per file, so a path with a line break in it could pass
		// for two files.
		if strings.ContainsAny(name, "\n\r") {
			return "", errors.New("could not digest recipe: path %q has a line break", name)
		}

		fmt.Fprintf(&b, "%x  %s\n", sha256.Sum256(r.read[name]), name)
	}

	sum := sha256.Sum256([]byte(b.String()))

	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
