package store

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"io/fs"
	"path"
	"path/filepath"

	"github.com/autobrr/bale/pkg/errors"
)

// unpack fills the artifact's directory from its verified download. The
// directory is built under another name and renamed once it is complete and
// on disk, so a directory with an artifact's name always holds all of it.
func (s *Store) unpack(a Artifact, archive, dir string) (err error) {
	partial := dir + ".partial"

	// A run that was killed may have left one.
	if err = s.files.RemoveAll(partial); err != nil {
		return errors.Wrap(err, "could not unpack: %s", a.URL)
	}

	defer func() {
		if err != nil {
			// Best effort. The next Add clears it as well.
			_ = s.files.RemoveAll(partial)
		}
	}()

	if err = s.files.MkdirAll(filepath.Join(partial, filesDir), dirMode); err != nil {
		return errors.Wrap(err, "could not unpack: %s", a.URL)
	}

	if err = s.extract(a, archive, filepath.Join(partial, filesDir)); err != nil {
		return errors.Wrap(err, "could not unpack: %s", a.URL)
	}

	if err = s.linkBins(a, partial); err != nil {
		return errors.Wrap(err, "could not unpack: %s", a.URL)
	}

	if err = s.files.Sync(partial); err != nil {
		return errors.Wrap(err, "could not unpack: %s", a.URL)
	}

	if err = s.files.Rename(partial, dir); err != nil {
		return errors.Wrap(err, "could not unpack: %s", a.URL)
	}

	return nil
}

func (s *Store) extract(a Artifact, archive, root string) error {
	file, err := s.files.Open(archive)
	if err != nil {
		return errors.Wrap(err, "could not read archive")
	}

	defer file.Close()

	gz, err := gzip.NewReader(file)
	if err != nil {
		return errors.Wrap(err, "could not read archive")
	}

	defer gz.Close()

	e := extraction{
		files: s.files,
		root:  root,
		bins:  make(map[string]struct{}, len(a.Bins)),
		links: make(map[string]struct{}),
	}

	for _, bin := range a.Bins {
		e.bins[bin] = struct{}{}
	}

	tr := tar.NewReader(gz)

	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return errors.Wrap(err, "could not read archive")
		}

		if err := e.entry(header, tr); err != nil {
			return err
		}
	}
}

// extraction unpacks one archive into root.
//
// It runs as root on a file whose hash is pinned but whose content nobody
// reviewed, while the app in it only ever runs as the instance's owner. So
// nothing may be written outside root, by an entry's name or through a
// symlink.
type extraction struct {
	files files
	root  string
	bins  map[string]struct{}
	// links are the symlinks created so far, by their path in the archive.
	links map[string]struct{}
}

func (e *extraction) entry(header *tar.Header, content io.Reader) error {
	// A global header carries settings for the entries after it and is not
	// a file. Archives made by git start with one.
	if header.Typeflag == tar.TypeXGlobalHeader {
		return nil
	}

	name := path.Clean(header.Name)
	if name == "." {
		return nil
	}

	if err := e.contained(name); err != nil {
		return errors.Wrap(err, "entry '%s'", header.Name)
	}

	switch header.Typeflag {
	case tar.TypeDir:
		return e.dir(header, name)
	case tar.TypeReg:
		return e.file(header, name, content)
	case tar.TypeSymlink:
		return e.symlink(header, name)
	default:
		return errors.New("entry '%s': unsupported type '%c'", header.Name, header.Typeflag)
	}
}

// contained refuses a name that would land outside root.
func (e *extraction) contained(name string) error {
	if !filepath.IsLocal(name) {
		return errors.New("the path leads out of the archive")
	}

	// Each symlink is checked alone, and symlinks that each pass can still
	// add up to a way out: `d` to `.`, then `d/up` to `..`. So nothing is
	// ever written through one.
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if _, ok := e.links[dir]; ok {
			return errors.New("the path goes through the symlink '%s'", dir)
		}
	}

	return nil
}

func (e *extraction) dir(header *tar.Header, name string) error {
	if err := e.files.MkdirAll(filepath.Join(e.root, name), dirMode); err != nil {
		return errors.Wrap(err, "entry '%s'", header.Name)
	}

	return nil
}

func (e *extraction) file(header *tar.Header, name string, content io.Reader) error {
	dst := filepath.Join(e.root, name)

	// An archive does not have to list a directory before the files in it.
	if err := e.files.MkdirAll(filepath.Dir(dst), dirMode); err != nil {
		return errors.Wrap(err, "entry '%s'", header.Name)
	}

	// Owner-only and setuid modes from the archive make no sense in the
	// store: root owns the files and the app's user has to read them. So
	// only one thing is kept from the mode, whether the file is executable.
	perm := fileMode
	if _, ok := e.bins[name]; ok || header.Mode&0o111 != 0 {
		perm = execMode
	}

	if err := e.files.CreateFile(dst, content, perm); err != nil {
		return errors.Wrap(err, "entry '%s'", header.Name)
	}

	return nil
}

func (e *extraction) symlink(header *tar.Header, name string) error {
	target := header.Linkname

	// An artifact should be whole without the machine around it. The check
	// reads the target as text, so it catches the plain cases and not every
	// chain of links. The rule in contained is what keeps writes inside.
	//nolint:gosec // G305: the join is the check that refuses a target outside the archive.
	inside := target != "" && !path.IsAbs(target) && filepath.IsLocal(path.Join(path.Dir(name), target))
	if !inside {
		return errors.New("entry '%s': the symlink points out of the archive, at '%s'", header.Name, target)
	}

	dst := filepath.Join(e.root, name)

	if err := e.files.MkdirAll(filepath.Dir(dst), dirMode); err != nil {
		return errors.Wrap(err, "entry '%s'", header.Name)
	}

	if err := e.files.Symlink(target, dst); err != nil {
		return errors.Wrap(err, "entry '%s'", header.Name)
	}

	e.links[name] = struct{}{}

	return nil
}

// linkBins fills the artifact's bin directory with one link per executable.
func (s *Store) linkBins(a Artifact, dir string) error {
	if err := s.files.MkdirAll(filepath.Join(dir, binDir), dirMode); err != nil {
		return errors.Wrap(err, "could not create bin directory")
	}

	for _, bin := range a.Bins {
		info, err := s.files.Stat(filepath.Join(dir, filesDir, bin))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return errors.New("the download has no file '%s'", bin)
			}

			return errors.Wrap(err, "could not check bin '%s'", bin)
		}

		if info.IsDir() {
			return errors.New("bin '%s' is a directory in the download", bin)
		}

		// Relative, so the link holds when the directory is renamed into place.
		target := path.Join("..", filesDir, bin)

		if err := s.files.Symlink(target, filepath.Join(dir, binDir, path.Base(bin))); err != nil {
			return errors.Wrap(err, "could not link bin '%s'", bin)
		}
	}

	return nil
}
