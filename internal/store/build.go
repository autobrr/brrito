package store

import (
	"bufio"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"io"
	"io/fs"
	"path"
	"path/filepath"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/ulikunitz/xz"
)

// How a source's tarball is compressed.
const (
	CompressionGzip  = "gz"
	CompressionXz    = "xz"
	CompressionBzip2 = "bz2"
)

// sourcesDir holds the tarballs builds compile, each under its sha256. They
// stay after a build, unlike a download: a patch that changed builds from
// the same sources again, and some are large.
const sourcesDir = "sources"

// Source is one download a build starts from: a tarball, or a file the
// build takes as it is.
type Source struct {
	URL    string
	SHA256 string
	// Compression is one of the Compression constants, for a tarball.
	Compression string
	// File is the name a source that is no tarball gets in its directory,
	// such as a Python wheel's. It is one name and no path.
	File string
}

// Unpack fetches a source, checks it against its sha256 and unpacks it into
// dir, which it makes. The tarball holds one directory, and what is in that
// goes into dir. A source with a File is no tarball, and goes into dir as
// that one file. A download an earlier build fetched is checked again and
// not fetched.
//
// The files are root's, with the modes of an artifact's: others can read
// them, and a file keeps of its mode only whether it is executable. No
// symlink leads out of dir, and no file has a second name.
func (s *Store) Unpack(ctx context.Context, src Source, dir string) error {
	if !rxpSHA256.MatchString(src.SHA256) {
		return errors.New("could not unpack source: %s: sha256 must be 64 lowercase hex characters", src.URL)
	}

	if _, err := s.files.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return errors.Wrap(err, "could not unpack source: %s", src.URL)
		}

		return errors.New("could not unpack source: %s: %s is there already", src.URL, dir)
	}

	archive := filepath.Join(s.cacheDir, sourcesDir, src.SHA256)

	if err := s.fetch(ctx, src.URL, src.SHA256, archive); err != nil {
		return err
	}

	file, err := s.files.Open(archive)
	if err != nil {
		return errors.Wrap(err, "could not unpack source: %s", src.URL)
	}

	defer file.Close()

	if src.File != "" {
		return s.placeFile(file, src, dir)
	}

	tarball, err := decompress(file, src.Compression)
	if err != nil {
		return errors.Wrap(err, "could not unpack source: %s", src.URL)
	}

	if err := s.files.MkdirAll(dir, dirMode); err != nil {
		return errors.Wrap(err, "could not unpack source: %s", src.URL)
	}

	e := newExtraction(s.files, dir, nil)
	e.source = true

	if err := e.run(ctx, tarball); err != nil {
		return errors.Wrap(err, "could not unpack source: %s", src.URL)
	}

	return nil
}

// placeFile puts a source that is no tarball into dir under its own name.
func (s *Store) placeFile(file io.Reader, src Source, dir string) error {
	// The name comes from a URL, and is one file in dir wherever it leads.
	if src.File != filepath.Base(src.File) || src.File == "." || src.File == ".." {
		return errors.New("could not unpack source: %s: '%s' is no file name", src.URL, src.File)
	}

	if err := s.files.MkdirAll(dir, dirMode); err != nil {
		return errors.Wrap(err, "could not unpack source: %s", src.URL)
	}

	if err := s.files.CreateFile(filepath.Join(dir, src.File), file, fileMode); err != nil {
		return errors.Wrap(err, "could not unpack source: %s", src.URL)
	}

	return nil
}

func decompress(r io.Reader, compression string) (io.Reader, error) {
	switch compression {
	case CompressionGzip:
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, errors.Wrap(err, "could not read archive")
		}

		return gz, nil
	case CompressionXz:
		// Go has no xz of its own, and the xz program would hand its output
		// to brrito through memory or a file as large as the source. The
		// reader reads its input a few bytes at a time, which from a file
		// is a system call each: buffered, jellyfin-ffmpeg's 60 MB unpack
		// in 8 seconds and not 50.
		reader, err := xz.NewReader(bufio.NewReaderSize(r, 64<<10))
		if err != nil {
			return nil, errors.Wrap(err, "could not read archive")
		}

		return reader, nil
	case CompressionBzip2:
		return bzip2.NewReader(r), nil
	default:
		return nil, errors.New("unknown compression '%s': must be %s, %s or %s", compression, CompressionGzip, CompressionXz, CompressionBzip2)
	}
}

// Build is what brrito compiled for one version of an app.
type Build struct {
	// App is the name of the recipe.
	App     string
	Version string
	// Hash is the sha256 over everything that went into the build: its
	// sources, its script, its patches and its builder.
	Hash string
	// Bins are the executables the build installed, as paths relative to
	// the directory it installed into.
	Bins []string
}

// ID names the build's directory as an artifact's is named: the version,
// then the start of the hash.
func (b Build) ID() string {
	return b.Version + "-" + b.Hash[:12]
}

// Validate refuses a build the store cannot hold, as Artifact.Validate does
// for a download.
func (b Build) Validate() error {
	if !rxpApp.MatchString(b.App) {
		return errors.New("app '%s' is not a recipe name", b.App)
	}

	if !rxpVersion.MatchString(b.Version) {
		return errors.New("version '%s' has characters outside letters, digits and . _ + ~ -", b.Version)
	}

	if !rxpSHA256.MatchString(b.Hash) {
		return errors.New("hash must be 64 lowercase hex characters")
	}

	if len(b.Bins) == 0 {
		return errors.New("a build has one bin at least")
	}

	return validateBins(b.Bins, "build's output")
}

// BuildDir is the directory the build has once AddBuild stored it.
func (s *Store) BuildDir(b Build) string {
	return filepath.Join(s.dir, b.App, b.ID())
}

// HasBuild reports whether the store holds the build, which then needs no
// compiling.
func (s *Store) HasBuild(b Build) (bool, error) {
	if err := b.Validate(); err != nil {
		return false, errors.Wrap(err, "could not look for build")
	}

	dir := s.BuildDir(b)

	info, err := s.files.Stat(dir)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, errors.Wrap(err, "could not look for build: %s %s", b.App, b.Version)
	case !info.IsDir():
		return false, errors.New("could not look for build: %s %s: %s is not a directory", b.App, b.Version, dir)
	default:
		return true, nil
	}
}

// AddBuild stores what a build installed into out and returns the build's
// directory, which is laid out as a download's: the output in files, and
// bin with a link to each executable. A build that is stored already is
// left alone, as a stored artifact never changes.
//
// The output is copied and not moved, since the store may be on another
// file system than the build's work directory. A copy also leaves behind
// what the build's files were: every file in the store is root's and
// readable by others, and keeps of its mode only whether it is executable.
// A symlink that leads out of the output is refused, and so is anything
// that is no file, directory or symlink. The output itself has to be a
// directory and no symlink to one.
func (s *Store) AddBuild(ctx context.Context, b Build, out string) (_ string, err error) {
	stored, err := s.HasBuild(b)
	if err != nil {
		return "", errors.Wrap(err, "could not add build")
	}

	dir := s.BuildDir(b)

	if stored {
		return dir, nil
	}

	// The script could put a symlink where its output goes, and what is
	// read from there is copied as root for everyone to read.
	info, err := s.files.Lstat(out)
	if err != nil {
		return "", errors.Wrap(err, "could not add build: %s %s: could not read build's output", b.App, b.Version)
	}

	if !info.IsDir() {
		return "", errors.New("could not add build: %s %s: the build's output %s is not a directory", b.App, b.Version, out)
	}

	partial := dir + partialSuffix

	// A run that was killed may have left one.
	if err = s.files.RemoveAll(partial); err != nil {
		return "", errors.Wrap(err, "could not add build: %s %s", b.App, b.Version)
	}

	defer func() {
		if err != nil {
			// Best effort. The next AddBuild clears it as well.
			_ = s.files.RemoveAll(partial)
		}
	}()

	if err = s.files.MkdirAll(filepath.Join(partial, filesDir), dirMode); err != nil {
		return "", errors.Wrap(err, "could not add build: %s %s", b.App, b.Version)
	}

	e := newExtraction(s.files, filepath.Join(partial, filesDir), b.Bins)
	e.in = "build's output"

	if err = e.copyTree(ctx, out, "."); err != nil {
		return "", errors.Wrap(err, "could not add build: %s %s", b.App, b.Version)
	}

	if err = e.checkLinks(); err != nil {
		return "", errors.Wrap(err, "could not add build: %s %s", b.App, b.Version)
	}

	if err = s.linkBins(b.Bins, partial, "build's output"); err != nil {
		return "", errors.Wrap(err, "could not add build: %s %s", b.App, b.Version)
	}

	if err = s.files.Sync(partial); err != nil {
		return "", errors.Wrap(err, "could not add build: %s %s", b.App, b.Version)
	}

	if err = s.files.Rename(partial, dir); err != nil {
		return "", errors.Wrap(err, "could not add build: %s %s", b.App, b.Version)
	}

	return dir, nil
}

// copyTree copies the directory rel of the tree at src into the extraction's
// root, under the rules an archive's entries are unpacked by.
func (e *extraction) copyTree(ctx context.Context, src, rel string) error {
	names, err := e.files.ReadDir(filepath.Join(src, rel))
	if err != nil {
		return errors.Wrap(err, "could not read build's output")
	}

	for _, base := range names {
		if err := ctx.Err(); err != nil {
			return errors.Wrap(err, "could not read build's output")
		}

		name := path.Join(rel, base)
		from := filepath.Join(src, name)

		info, err := e.files.Lstat(from)
		if err != nil {
			return errors.Wrap(err, "could not read build's output")
		}

		switch {
		case info.IsDir():
			if err := e.files.MkdirAll(filepath.Join(e.root, name), dirMode); err != nil {
				return errors.Wrap(err, "entry '%s'", name)
			}

			err = e.copyTree(ctx, src, name)
		case info.IsSymlink():
			err = e.copyLink(from, name)
		case info.Mode.IsRegular():
			err = e.copyFile(from, name, info.Mode)
		default:
			err = errors.New("entry '%s': not a file, a directory or a symlink", name)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

func (e *extraction) copyLink(from, name string) error {
	target, err := e.files.Readlink(from)
	if err != nil {
		return errors.Wrap(err, "entry '%s'", name)
	}

	return e.symlink(name, name, target)
}

func (e *extraction) copyFile(from, name string, mode fs.FileMode) error {
	content, err := e.files.Open(from)
	if err != nil {
		return errors.Wrap(err, "entry '%s'", name)
	}

	defer content.Close()

	perm := fileMode
	if _, ok := e.bins[name]; ok || mode.Perm()&0o111 != 0 {
		perm = execMode
	}

	if err := e.files.CreateFile(filepath.Join(e.root, name), content, perm); err != nil {
		return errors.Wrap(err, "entry '%s'", name)
	}

	return nil
}
