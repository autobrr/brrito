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

	go func() {
		defer close(done)

		pw.CloseWithError(writeArchive(ctx, files, root, pw))
	}()

	hash := sha256.New()
	counted := &counter{}

	err = files.CreateFile(partial, io.TeeReader(pr, io.MultiWriter(hash, counted)), fileMode)

	// The writer stops at its next write when the file could not take it.
	pr.CloseWithError(err)
	<-done

	if err != nil {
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

func writeArchive(ctx context.Context, files packer, root string, w io.Writer) error {
	// The header gets no name and no time unless they are set.
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return errors.Wrap(err, "could not write archive")
	}

	tw := tar.NewWriter(gz)

	if err := packTree(ctx, files, tw, root, "."); err != nil {
		return err
	}

	if err := tw.Close(); err != nil {
		return errors.Wrap(err, "could not write archive")
	}

	if err := gz.Close(); err != nil {
		return errors.Wrap(err, "could not write archive")
	}

	return nil
}

// packTree writes the directory rel of the tree at root, in the order
// ReadDir gives its names, which is sorted.
func packTree(ctx context.Context, files packer, tw *tar.Writer, root, rel string) error {
	names, err := files.ReadDir(filepath.Join(root, rel))
	if err != nil {
		return errors.Wrap(err, "could not read artifact")
	}

	for _, base := range names {
		if err := ctx.Err(); err != nil {
			return errors.Wrap(err, "could not read artifact")
		}

		name := path.Join(rel, base)
		from := filepath.Join(root, name)

		info, err := files.Lstat(from)
		if err != nil {
			return errors.Wrap(err, "could not read artifact")
		}

		// The Unix epoch, and not the zero time, which is before it.
		header := &tar.Header{Name: name, ModTime: time.Unix(0, 0)}

		switch {
		case info.IsDir():
			header.Typeflag = tar.TypeDir
			header.Name += "/"
			header.Mode = int64(dirMode)

			if err := tw.WriteHeader(header); err != nil {
				return errors.Wrap(err, "entry '%s'", name)
			}

			err = packTree(ctx, files, tw, root, name)
		case info.IsSymlink():
			header.Typeflag = tar.TypeSymlink
			header.Mode = 0o777

			if header.Linkname, err = files.Readlink(from); err != nil {
				return errors.Wrap(err, "entry '%s'", name)
			}

			err = tw.WriteHeader(header)
		case info.Mode.IsRegular():
			header.Typeflag = tar.TypeReg
			header.Size = info.Size
			header.Mode = int64(fileMode)

			if info.Mode.Perm()&0o111 != 0 {
				header.Mode = int64(execMode)
			}

			err = packFile(files, tw, header, from)
		default:
			err = errors.New("not a file, a directory or a symlink")
		}

		if err != nil {
			return errors.Wrap(err, "entry '%s'", name)
		}
	}

	return nil
}

func packFile(files packer, tw *tar.Writer, header *tar.Header, from string) error {
	content, err := files.Open(from)
	if err != nil {
		return err //nolint:wrapcheck // The caller names the entry.
	}

	defer content.Close()

	if err := tw.WriteHeader(header); err != nil {
		return err //nolint:wrapcheck // As above.
	}

	// A file that changed its size since the header fails here or at the
	// next header, and never yields an archive that reads.
	if _, err := io.Copy(tw, content); err != nil {
		return err //nolint:wrapcheck // As above.
	}

	return nil
}
