package store

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

// packer is what Pack asks of the machine: to walk a tree without following
// a symlink in it, and to write one file.
type packer interface {
	Lstat(name string) (host.FileInfo, error)
	Readlink(name string) (string, error)
	ReadDir(name string) ([]string, error)
	Open(name string) (io.ReadCloser, error)
	CreateFile(name string, r io.Reader, perm fs.FileMode) error
	Rename(oldname, newname string) error
	RemoveAll(name string) error
	Sync(name string) error
}

// Packed is an archive Pack wrote.
type Packed struct {
	// SHA256 is the hash of the file as written.
	SHA256 string
	// Size is the file's, in bytes.
	Size int64
}

// Pack writes what the store directory dir holds of an artifact to the file
// name, as the gzipped tar archive a download of FormatTarGz is: the
// artifact's files at the top of the archive, so its bins have the paths in
// it that they have in the artifact. A file that is there under the name is
// replaced, and a symlink is replaced and not followed.
//
// The same directory packs to the same bytes: the entries are in name
// order, every one root's with no time, a file keeps of its mode only
// whether it is executable, as the store wrote it, and the gzip header
// names no file and no time.
//
// A symlink that leads out of the artifact is refused, as Add refuses it in
// a download, so what Pack writes is an archive Add takes. The store makes
// no such link, and a directory that has one was changed since.
func Pack(ctx context.Context, files packer, dir, name string) (_ Packed, err error) {
	root := filepath.Join(dir, filesDir)

	info, err := files.Lstat(root)
	if err != nil {
		return Packed{}, errors.Wrap(err, "could not pack %s", dir)
	}

	if !info.IsDir() {
		return Packed{}, errors.New("could not pack %s: %s is not a directory", dir, root)
	}

	partial := name + ".partial"

	// A run that was killed may have left one.
	if err = files.RemoveAll(partial); err != nil {
		return Packed{}, errors.Wrap(err, "could not pack %s", dir)
	}

	defer func() {
		if err != nil {
			// Best effort. The next Pack clears it as well.
			_ = files.RemoveAll(partial)
		}
	}()

	pr, pw := io.Pipe()
	done := make(chan struct{})

	var packErr error

	go func() {
		defer close(done)

		packErr = writeArchive(ctx, files, root, pw)
		pw.CloseWithError(packErr)
	}()

	hash := sha256.New()
	counted := &counter{}

	err = files.CreateFile(partial, io.TeeReader(pr, io.MultiWriter(hash, counted)), fileMode)

	// The writer stops at its next write when the file could not take it.
	pr.CloseWithError(err)
	<-done

	// What stopped the archive is why the file could not be written, and
	// says more than that it could not.
	if packErr != nil {
		err = packErr
	}

	if err != nil {
		return Packed{}, errors.Wrap(err, "could not pack %s", dir)
	}

	// On disk before it has its name, as an artifact's directory is.
	if err = files.Sync(partial); err != nil {
		return Packed{}, errors.Wrap(err, "could not pack %s", dir)
	}

	if err = files.Rename(partial, name); err != nil {
		return Packed{}, errors.Wrap(err, "could not pack %s", dir)
	}

	return Packed{SHA256: hex.EncodeToString(hash.Sum(nil)), Size: counted.n}, nil
}

type counter struct {
	n int64
}

func (c *counter) Write(b []byte) (int, error) {
	c.n += int64(len(b))

	return len(b), nil
}

// packing is one archive being written from the tree at root.
type packing struct {
	ctx   context.Context //nolint:containedctx // It lives for one Pack, which reads files in a walk and checks it between reads.
	files packer
	tw    *tar.Writer
	root  string
	// links checks where the tree's symlinks lead, under the rules of an
	// archive that is unpacked.
	links *extraction
}

func writeArchive(ctx context.Context, files packer, root string, w io.Writer) error {
	// The header gets no name and no time unless they are set.
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return errors.Wrap(err, "could not write archive")
	}

	p := &packing{ctx: ctx, files: files, tw: tar.NewWriter(gz), root: root, links: newExtraction(nil, root, nil)}
	p.links.in = "artifact"

	if err := p.tree("."); err != nil {
		return err
	}

	if err := p.links.checkLinks(); err != nil {
		return err
	}

	if err := p.tw.Close(); err != nil {
		return errors.Wrap(err, "could not write archive")
	}

	if err := gz.Close(); err != nil {
		return errors.Wrap(err, "could not write archive")
	}

	return nil
}

// tree writes the directory rel of the tree, in the order ReadDir gives its
// names, which is sorted.
func (p *packing) tree(rel string) error {
	names, err := p.files.ReadDir(filepath.Join(p.root, rel))
	if err != nil {
		return errors.Wrap(err, "could not read artifact")
	}

	for _, base := range names {
		if err := p.ctx.Err(); err != nil {
			return errors.Wrap(err, "could not read artifact")
		}

		if err := p.entry(path.Join(rel, base)); err != nil {
			return err
		}
	}

	return nil
}

func (p *packing) entry(name string) error {
	from := filepath.Join(p.root, name)

	info, err := p.files.Lstat(from)
	if err != nil {
		return errors.Wrap(err, "could not read artifact")
	}

	// The Unix epoch, which every tar reads as no time at all.
	header := &tar.Header{Name: name, ModTime: time.Unix(0, 0)}

	switch {
	case info.IsDir():
		header.Typeflag = tar.TypeDir
		header.Name += "/"
		header.Mode = int64(dirMode)

		if err := p.tw.WriteHeader(header); err != nil {
			return errors.Wrap(err, "entry '%s'", name)
		}

		return p.tree(name)
	case info.IsSymlink():
		err = p.link(header, from, name)
	case info.Mode.IsRegular():
		header.Typeflag = tar.TypeReg
		header.Size = info.Size
		header.Mode = int64(fileMode)

		if info.Mode.Perm()&0o111 != 0 {
			header.Mode = int64(execMode)
		}

		err = p.file(header, from)
	default:
		err = errors.New("not a file, a directory or a symlink")
	}

	if err != nil {
		return errors.Wrap(err, "entry '%s'", name)
	}

	return nil
}

func (p *packing) link(header *tar.Header, from, name string) error {
	target, err := p.files.Readlink(from)
	if err != nil {
		return err //nolint:wrapcheck // The caller names the entry.
	}

	// A relative target waits for checkLinks, as in an archive.
	if target == "" || path.IsAbs(target) {
		return errors.New("the symlink points out of the artifact, at '%s'", target)
	}

	p.links.links[name] = target

	header.Typeflag = tar.TypeSymlink
	header.Mode = 0o777
	header.Linkname = target

	return p.tw.WriteHeader(header) //nolint:wrapcheck // As above.
}

func (p *packing) file(header *tar.Header, from string) error {
	content, err := p.files.Open(from)
	if err != nil {
		return err //nolint:wrapcheck // The caller names the entry.
	}

	defer content.Close()

	if err := p.tw.WriteHeader(header); err != nil {
		return err //nolint:wrapcheck // As above.
	}

	// A file that changed its size since the header fails here or at the
	// next header, and never yields an archive that reads.
	if _, err := io.Copy(p.tw, canceled{ctx: p.ctx, r: content}); err != nil {
		return err //nolint:wrapcheck // As above.
	}

	return nil
}

// canceled reads until its context ends, so that a cancel does not wait for
// a large file.
type canceled struct {
	ctx context.Context //nolint:containedctx // As packing's.
	r   io.Reader
}

func (c canceled) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err //nolint:wrapcheck // The caller names the entry.
	}

	return c.r.Read(b) //nolint:wrapcheck // As above.
}
