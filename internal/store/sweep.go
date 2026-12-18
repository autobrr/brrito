package store

import (
	"context"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// What a sweep removes, by kind.
const (
	// KindArtifact is a directory of the store: a download unpacked, or a
	// build.
	KindArtifact = "artifact"
	// KindStaging is what a killed brrito left of an artifact it was
	// putting into the store.
	KindStaging = "staging"
	// KindDownload is a download that waited to be unpacked, whole or not.
	KindDownload = "download"
	// KindSource is the tarball of a build's source, whole or not.
	KindSource = "source"
)

// partialSuffix ends the name of what is not whole yet: a download that is
// arriving, and an artifact that is being unpacked or copied.
const partialSuffix = ".partial"

// notOurs is why a sweep leaves an entry that the store never made.
const notOurs = "brrito did not make it"

// An artifact's directory is named by its version and twelve digits of a
// hash, as Artifact.ID and Build.ID name it.
var rxpID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,63}-[0-9a-f]{12}$`)

// IsApp reports whether a name is one a recipe can have, and so one of a
// directory brrito keeps per app.
func IsApp(name string) bool {
	return rxpApp.MatchString(name)
}

// IsID reports whether a name is one an artifact's directory can have.
func IsID(name string) bool {
	return rxpID.MatchString(name)
}

// Swept is one thing a sweep removed, or would have.
type Swept struct {
	Kind string
	Path string
	// Bytes is the size of its files.
	Bytes int64
}

// Left is an entry a sweep found where it removes things and left alone,
// since nothing says it is brrito's.
type Left struct {
	Path   string
	Reason string
}

// Sweep is what a sweep did.
type Sweep struct {
	Removed []Swept
	Left    []Left
}

// Sweeper removes what a sweep finds, and does what a dry run leaves out.
// The store and the build cache share it.
type Sweeper struct {
	files  sweepFiles
	dryRun bool
	Sweep
}

type sweepFiles interface {
	trees
	Remove(name string) error
	RemoveAll(name string) error
}

// NewSweeper returns a sweeper that removes through files, or one that only
// lists what it would remove.
func NewSweeper(files sweepFiles, dryRun bool) *Sweeper {
	return &Sweeper{files: files, dryRun: dryRun}
}

// Remove removes a file or a directory with all it holds, and keeps it on
// the list. A symlink goes itself, and not what it leads to.
func (w *Sweeper) Remove(kind, name string) error {
	size, err := TreeSize(w.files, name)
	if err != nil {
		return err
	}

	if !w.dryRun {
		if err := w.files.RemoveAll(name); err != nil {
			return errors.Wrap(err, "could not remove %s: %s", kind, name)
		}
	}

	w.Removed = append(w.Removed, Swept{Kind: kind, Path: name, Bytes: size})

	return nil
}

// Leave lists an entry the sweep does not touch.
func (w *Sweeper) Leave(name, reason string) {
	w.Left = append(w.Left, Left{Path: name, Reason: reason})
}

// Prune removes a directory brrito made per app once a sweep emptied it. A
// dry run leaves it, and so does one that still holds something.
func (w *Sweeper) Prune(dir string) error {
	if w.dryRun {
		return nil
	}

	names, err := w.files.ReadDir(dir)
	if err != nil {
		return errors.Wrap(err, "could not read directory: %s", dir)
	}

	if len(names) > 0 {
		return nil
	}

	if err := w.files.Remove(dir); err != nil {
		return errors.Wrap(err, "could not remove directory: %s", dir)
	}

	return nil
}

// Entries returns the names in a directory, and none for a directory that
// is not there.
func (w *Sweeper) Entries(dir string) ([]string, error) {
	names, err := w.files.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Wrap(err, "could not read directory: %s", dir)
	}

	return names, nil
}

// Info describes an entry itself, and not what a symlink leads to.
func (w *Sweeper) Info(name string) (fs.FileMode, error) {
	info, err := w.files.Lstat(name)
	if err != nil {
		return 0, errors.Wrap(err, "could not read entry: %s", name)
	}

	return info.Mode, nil
}

// TreeSize adds up the sizes of the files in a directory, or gives the size
// of a file. It follows no symlink.
func TreeSize(files trees, name string) (int64, error) {
	info, err := files.Lstat(name)
	if err != nil {
		return 0, errors.Wrap(err, "could not read size: %s", name)
	}

	if !info.IsDir() {
		return info.Size, nil
	}

	names, err := files.ReadDir(name)
	if err != nil {
		return 0, errors.Wrap(err, "could not read size: %s", name)
	}

	var total int64

	for _, base := range names {
		size, err := TreeSize(files, filepath.Join(name, base))
		if err != nil {
			return 0, err
		}

		total += size
	}

	return total, nil
}

// Sweep removes what the store and its cache hold that nothing uses: every
// artifact's directory but those keep names, what a killed brrito left of
// one it was storing, and every download and source tarball in the cache.
// With dryRun it removes nothing and returns what it would.
//
// An entry with a name the store gives nothing is left and listed. It
// returns what it got done beside an error.
//
// The caller holds the apply lock, so nothing is being stored meanwhile:
// what looks left over is.
func (s *Store) Sweep(ctx context.Context, keep func(dir string) bool, dryRun bool) (Sweep, error) {
	w := NewSweeper(s.files, dryRun)

	err := s.sweepStore(ctx, w, keep)
	if err == nil {
		err = s.sweepCache(ctx, w, downloadsDir, KindDownload)
	}

	if err == nil {
		err = s.sweepCache(ctx, w, sourcesDir, KindSource)
	}

	return w.Sweep, err
}

func (s *Store) sweepStore(ctx context.Context, w *Sweeper, keep func(dir string) bool) error {
	apps, err := w.Entries(s.dir)
	if err != nil {
		return err
	}

	for _, app := range apps {
		dir := filepath.Join(s.dir, app)

		mode, err := w.Info(dir)
		if err != nil {
			return err
		}

		if !mode.IsDir() || !IsApp(app) {
			w.Leave(dir, notOurs)

			continue
		}

		if err := s.sweepApp(ctx, w, dir, keep); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) sweepApp(ctx context.Context, w *Sweeper, dir string, keep func(dir string) bool) error {
	names, err := w.Entries(dir)
	if err != nil {
		return err
	}

	removed := false

	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return errors.Wrap(err, "could not sweep store")
		}

		entry := filepath.Join(dir, name)

		mode, err := w.Info(entry)
		// The staging directory of an artifact went with the artifact.
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return err
		}

		id, partial := strings.CutSuffix(name, partialSuffix)

		switch {
		// A symlink of an artifact's name is no artifact: its directory is
		// made in place and never linked.
		case !mode.IsDir() || !IsID(id):
			w.Leave(entry, notOurs)

			continue
		case partial:
			err = w.Remove(KindStaging, entry)
		case keep(entry):
			continue
		default:
			err = s.sweepArtifact(w, entry)
		}

		if err != nil {
			return err
		}

		removed = true
	}

	if !removed {
		return nil
	}

	return w.Prune(dir)
}

// sweepArtifact removes an artifact under its staging name. Add takes a
// directory of an artifact's name for the whole artifact, so one a killed
// sweep had half removed would be installed as it is.
func (s *Store) sweepArtifact(w *Sweeper, dir string) error {
	if w.dryRun {
		return w.Remove(KindArtifact, dir)
	}

	staging := dir + partialSuffix

	// What a killed Add left there is in the way of the rename.
	if _, err := s.files.Lstat(staging); err == nil {
		if err := w.Remove(KindStaging, staging); err != nil {
			return err
		}
	}

	size, err := TreeSize(s.files, dir)
	if err != nil {
		return err
	}

	if err := s.files.Rename(dir, staging); err != nil {
		return errors.Wrap(err, "could not remove %s: %s", KindArtifact, dir)
	}

	// From here the next sweep removes what this one does not.
	if err := s.files.RemoveAll(staging); err != nil {
		return errors.Wrap(err, "could not remove %s: %s", KindArtifact, dir)
	}

	w.Removed = append(w.Removed, Swept{Kind: KindArtifact, Path: dir, Bytes: size})

	return nil
}

// sweepCache removes the files of one directory of the cache, each named by
// the sha256 it was fetched for.
func (s *Store) sweepCache(ctx context.Context, w *Sweeper, sub, kind string) error {
	dir := filepath.Join(s.cacheDir, sub)

	names, err := w.Entries(dir)
	if err != nil {
		return err
	}

	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return errors.Wrap(err, "could not sweep cache")
		}

		entry := filepath.Join(dir, name)

		mode, err := w.Info(entry)
		if err != nil {
			return err
		}

		if sum, _ := strings.CutSuffix(name, partialSuffix); !mode.IsRegular() || !rxpSHA256.MatchString(sum) {
			w.Leave(entry, notOurs)

			continue
		}

		if err := w.Remove(kind, entry); err != nil {
			return err
		}
	}

	return nil
}
