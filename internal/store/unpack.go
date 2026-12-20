package store

import (
	"archive/tar"
	"context"
	"io"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// maxLinkHops is how many symlinks one path may go through, the limit Linux
// has as well.
const maxLinkHops = 40

// unpack fills the artifact's directory from its verified download. The
// directory is built under another name and renamed once it is complete and
// on disk, so a directory with an artifact's name always holds all of it.
func (s *Store) unpack(ctx context.Context, a Artifact, archive, dir string) (err error) {
	partial := dir + partialSuffix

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

	if a.Format == FormatBinary {
		err = s.place(archive, filepath.Join(partial, filesDir, a.Bins[0]))
	} else {
		err = s.extract(ctx, a.Format, archive, filepath.Join(partial, filesDir), a.Bins)
	}

	if err != nil {
		return errors.Wrap(err, "could not unpack: %s", a.URL)
	}

	for _, extra := range a.Extras {
		root := filepath.Join(partial, ExtraDir(extra.Name))

		if err = s.files.MkdirAll(root, dirMode); err != nil {
			return errors.Wrap(err, "could not unpack: %s", extra.URL)
		}

		if err = s.extract(ctx, extra.Format, s.archive(extra.SHA256), root, nil); err != nil {
			return errors.Wrap(err, "could not unpack: %s", extra.URL)
		}
	}

	if err = s.linkBins(a.Bins, partial, "download"); err != nil {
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

// place copies a download that is the program itself to name.
func (s *Store) place(download, name string) error {
	file, err := s.files.Open(download)
	if err != nil {
		return errors.Wrap(err, "could not read download")
	}

	defer file.Close()

	if err := s.files.CreateFile(name, file, execMode); err != nil {
		return errors.Wrap(err, "could not write %s", filepath.Base(name))
	}

	return nil
}

// extract unpacks a tar archive of a format into root. A file named as one
// of bins is made executable.
func (s *Store) extract(ctx context.Context, format Format, archive, root string, bins []string) error {
	file, err := s.files.Open(archive)
	if err != nil {
		return errors.Wrap(err, "could not read archive")
	}

	defer file.Close()

	compression := CompressionGzip
	if format == FormatTarXz {
		compression = CompressionXz
	}

	r, err := decompress(file, compression)
	if err != nil {
		return err
	}

	if closer, ok := r.(io.Closer); ok {
		defer closer.Close()
	}

	e := newExtraction(s.files, root, bins)

	return e.run(ctx, r)
}

func newExtraction(files machine, root string, bins []string) *extraction {
	e := &extraction{
		files: files,
		root:  root,
		in:    "archive",
		bins:  make(map[string]struct{}, len(bins)),
		links: make(map[string]string),
	}

	for _, bin := range bins {
		e.bins[bin] = struct{}{}
	}

	return e
}

// run unpacks the tar archive r holds.
func (e *extraction) run(ctx context.Context, r io.Reader) error {
	tr := tar.NewReader(r)

	for {
		// Nothing below takes the context, and an archive can be large.
		if err := ctx.Err(); err != nil {
			return errors.Wrap(err, "could not read archive")
		}

		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return e.finish()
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
// symlink, and no symlink may lead out of it.
type extraction struct {
	files machine
	root  string
	// in names what is unpacked, for a message: an archive, or a build's
	// output, which is copied under the same rules.
	in   string
	bins map[string]struct{}
	// source unpacks a build's source: the one directory every entry is in
	// is left out, as tar --strip-components=1 does, and a hard link becomes
	// a file of its own.
	source bool
	// top is that directory, once the first entry named it.
	top string
	// links are the symlinks created so far and their targets, by their path
	// in the archive.
	links map[string]string
}

func (e *extraction) entry(header *tar.Header, content io.Reader) error {
	// A global header carries settings for the entries after it and is not
	// a file. Archives made by git start with one.
	if header.Typeflag == tar.TypeXGlobalHeader {
		return nil
	}

	name, err := e.place(header.Name, header.Typeflag == tar.TypeDir)
	if err != nil {
		return errors.Wrap(err, "entry '%s'", header.Name)
	}

	// The top directory of a source, which is left out.
	if name == "" {
		return nil
	}

	switch header.Typeflag {
	case tar.TypeDir:
		return e.dir(header, name)
	case tar.TypeReg:
		return e.file(header, name, content)
	case tar.TypeSymlink:
		return e.symlink(header.Name, name, header.Linkname)
	case tar.TypeLink:
		if e.source {
			return e.hardLink(header, name)
		}
	}

	return errors.New("entry '%s': unsupported type '%c'", header.Name, header.Typeflag)
}

// strip takes the archive's top directory off a name, and returns nothing
// for the directory itself. A source's tarball holds one directory, named
// after the version, and the build finds the source at a path without it.
func (e *extraction) strip(name string, isDir bool) (string, error) {
	// An archive made of a directory by its path, such as ./, lists it.
	if name == "." && isDir {
		return "", nil
	}

	top, rest, below := strings.Cut(name, "/")

	if !below && !isDir || name == "." {
		return "", errors.New("the entry is not in a directory: a source's archive holds one directory with everything in it")
	}

	if e.top == "" {
		e.top = top
	}

	if top != e.top {
		return "", errors.New("the archive has more than one directory at its top, '%s' and '%s'", e.top, top)
	}

	return rest, nil
}

// finish runs once the last entry is read.
func (e *extraction) finish() error {
	if e.source && e.top == "" {
		return errors.New("the archive is empty")
	}

	return e.checkLinks()
}

// place returns where in root a name of the archive goes, and nothing for
// the top directory of a source. It refuses a name that would land outside
// root.
func (e *extraction) place(archived string, isDir bool) (string, error) {
	name := path.Clean(archived)

	if !filepath.IsLocal(name) {
		return "", errors.New("the path leads out of the %s", e.in)
	}

	if e.source {
		stripped, err := e.strip(name, isDir)
		if err != nil || stripped == "" {
			return "", err
		}

		name = stripped
	}

	// Where a symlink leads is known once the last entry is read. So nothing
	// is ever written through one. The links are kept by where they are in
	// root, which is what name is by now.
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if _, ok := e.links[dir]; ok {
			return "", errors.New("the path goes through the symlink '%s'", dir)
		}
	}

	return name, nil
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

// symlink makes the symlink at name, which the archive calls entry.
func (e *extraction) symlink(entry, name, target string) error {
	// A relative target waits for checkLinks, as where it leads depends on
	// the links around it.
	if target == "" || path.IsAbs(target) {
		return errors.New("entry '%s': the symlink points out of the %s, at '%s'", entry, e.in, target)
	}

	dst := filepath.Join(e.root, name)

	if err := e.files.MkdirAll(filepath.Dir(dst), dirMode); err != nil {
		return errors.Wrap(err, "entry '%s'", entry)
	}

	if err := e.files.Symlink(target, dst); err != nil {
		return errors.Wrap(err, "entry '%s'", entry)
	}

	e.links[name] = target

	return nil
}

// hardLink writes a hard link as a file of its own, with what the file it
// names holds. The host builder's unit is handed its tree with chown -R,
// which changes a file by its inode, so a second name is refused there.
func (e *extraction) hardLink(header *tar.Header, name string) error {
	target, err := e.place(header.Linkname, false)
	if err != nil {
		return errors.Wrap(err, "entry '%s': hard link to '%s'", header.Name, header.Linkname)
	}

	// Open follows a symlink, and one may lead anywhere until checkLinks.
	if _, ok := e.links[target]; ok {
		return errors.New("entry '%s': hard link to the symlink '%s'", header.Name, header.Linkname)
	}

	src := filepath.Join(e.root, target)

	info, err := e.files.Stat(src)
	if err != nil || !info.Mode.IsRegular() {
		return errors.New("entry '%s': hard link to '%s', which is no file the archive holds before it", header.Name, header.Linkname)
	}

	content, err := e.files.Open(src)
	if err != nil {
		return errors.Wrap(err, "entry '%s'", header.Name)
	}

	defer content.Close()

	linked := *header
	linked.Mode = int64(info.Mode.Perm())

	return e.file(&linked, name, content)
}

// checkLinks refuses a symlink that leads out of the archive. An artifact is
// whole without the machine around it, and a bin is found through links.
func (e *extraction) checkLinks() error {
	for _, name := range slices.Sorted(maps.Keys(e.links)) {
		if err := e.follow(name); err != nil {
			return errors.Wrap(err, "entry '%s'", name)
		}
	}

	return nil
}

// follow walks the path of a symlink the way the kernel does, one part at a
// time and through every symlink on the way. Reading a target as text is not
// enough: `a` to `.` and `b` to `a/..` both look local, and `b` is the
// directory above the archive.
func (e *extraction) follow(name string) error {
	// at is the place reached so far, and no part of it is a symlink.
	at := "."
	rest := strings.Split(name, "/")
	hops := 0

	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]

		switch part {
		case "", ".":
			continue
		case "..":
			if at == "." {
				return errors.New("the symlink points out of the %s, at '%s'", e.in, e.links[name])
			}

			at = path.Dir(at)

			continue
		}

		next := path.Join(at, part)

		target, ok := e.links[next]
		if !ok {
			at = next

			continue
		}

		if hops++; hops > maxLinkHops {
			return errors.New("the symlink goes through more than %d symlinks", maxLinkHops)
		}

		// A target is read from the directory its symlink is in.
		rest = append(strings.Split(target, "/"), rest...)
	}

	return nil
}

// linkBins fills the artifact's bin directory with one link per executable.
// in names what holds the bins, for a message.
func (s *Store) linkBins(bins []string, dir, in string) error {
	if err := s.files.MkdirAll(filepath.Join(dir, binDir), dirMode); err != nil {
		return errors.Wrap(err, "could not create bin directory")
	}

	for _, bin := range bins {
		info, err := s.files.Stat(filepath.Join(dir, filesDir, bin))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return errors.New("the %s has no file '%s'", in, bin)
			}

			return errors.Wrap(err, "could not check bin '%s'", bin)
		}

		if info.IsDir() {
			return errors.New("bin '%s' is a directory in the %s", bin, in)
		}

		// A file named as a bin is made executable as it is unpacked. One
		// that a symlink leads to keeps the mode the archive gave it.
		if info.Mode.Perm()&0o111 == 0 {
			return errors.New("bin '%s' leads to a file that is not executable", bin)
		}

		// Relative, so the link holds when the directory is renamed into place.
		target := path.Join("..", filesDir, bin)

		if err := s.files.Symlink(target, filepath.Join(dir, binDir, path.Base(bin))); err != nil {
			return errors.Wrap(err, "could not link bin '%s'", bin)
		}
	}

	return nil
}
