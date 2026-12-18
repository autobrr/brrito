// Package images keeps the record of the container images brrito pulled.
// The machine's container storage is shared with whoever else runs
// containers there, and an image has no owner to ask. The ledger is what
// lets brrito gc remove the images brrito put there and no other.
package images

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// SchemaVersion is the ledger format this brrito writes. A file with a
	// higher one came from a newer brrito and is refused, not guessed at.
	SchemaVersion = 1

	// The ledger names images and holds nothing to hide.
	fileMode fs.FileMode = 0o644
	dirMode  fs.FileMode = 0o755

	// checkTimeout bounds the look at the storage after a pull that failed,
	// which a pull that ctx ended still gets.
	checkTimeout = 30 * time.Second
)

type files interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
}

// Record is what the ledger holds.
type Record struct {
	Schema int `json:"schema"`
	// Seeded says the images the instances ran when the ledger was first
	// asked for are in it. They were pulled before brrito kept a record,
	// and nothing says by whom.
	Seeded bool `json:"seeded"`
	// Images are the images brrito pulled, each by its repository and
	// digest, in order.
	Images []string `json:"images"`
}

// Has reports whether the record names an image.
func (r Record) Has(reference string) bool {
	_, found := slices.BinarySearch(r.Images, Key(reference))

	return found
}

// Ledger is the record on disk, /var/lib/brrito/images.json on a real
// machine. It is the one file of state brrito keeps for the whole machine
// and no instance.
//
// Two processes must not write it at once. The apply lock sees to that.
//
// A ledger that is lost costs brrito gc its memory of what brrito pulled,
// and nothing else: no instance needs it to run.
type Ledger struct {
	files files
	path  string
}

func NewLedger(files files, path string) *Ledger {
	return &Ledger{
		files: files,
		path:  path,
	}
}

// Key is what the ledger knows an image by: its repository and its digest,
// without the tag a reference may name beside them. It is what Podman goes
// by too.
func Key(reference string) string {
	name, digest, pinned := strings.Cut(reference, "@")
	if !pinned {
		return reference
	}

	// A colon before the last slash is a registry's port and no tag.
	if at := strings.LastIndex(name, ":"); at > strings.LastIndex(name, "/") {
		name = name[:at]
	}

	return name + "@" + digest
}

// Read returns the record. A machine without the file has an empty one.
func (l *Ledger) Read() (Record, error) {
	data, err := l.files.ReadFile(l.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Record{Schema: SchemaVersion}, nil
		}

		return Record{}, errors.Wrap(err, "could not read image ledger: %s", l.path)
	}

	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return Record{}, errors.Wrap(err, "could not parse image ledger %s, which is safe to delete: brrito gc then knows only the images instances run now", l.path)
	}

	if record.Schema < 1 {
		return Record{}, errors.New("could not read image ledger %s: no schema version", l.path)
	}

	if record.Schema > SchemaVersion {
		return Record{}, errors.New("could not read image ledger %s: schema %d is newer than this brrito, which reads up to %d", l.path, record.Schema, SchemaVersion)
	}

	slices.Sort(record.Images)
	record.Images = slices.Compact(record.Images)

	return record, nil
}

// Add records images as pulled by brrito. One that is on record stays so.
func (l *Ledger) Add(references ...string) error {
	return l.change(func(record *Record) error {
		return add(record, references)
	})
}

// Seed records the images the instances run, once: a ledger that was seeded
// takes no other seed. See Record.Seeded.
func (l *Ledger) Seed(references []string) error {
	return l.change(func(record *Record) error {
		if record.Seeded {
			return nil
		}

		record.Seeded = true

		return add(record, references)
	})
}

// Remove takes images off the record, as brrito gc does once they are gone.
func (l *Ledger) Remove(references ...string) error {
	return l.change(func(record *Record) error {
		for _, reference := range references {
			if at, found := slices.BinarySearch(record.Images, Key(reference)); found {
				record.Images = slices.Delete(record.Images, at, at+1)
			}
		}

		return nil
	})
}

func add(record *Record, references []string) error {
	for _, reference := range references {
		// A tag can move to another image, and only a digest names the one
		// that was pulled.
		if !strings.Contains(reference, "@") {
			return errors.New("could not record image %s: it names no digest", reference)
		}

		key := Key(reference)

		if at, found := slices.BinarySearch(record.Images, key); !found {
			record.Images = slices.Insert(record.Images, at, key)
		}
	}

	return nil
}

// change reads the record, has fn change it, and writes it when it differs.
func (l *Ledger) change(fn func(record *Record) error) error {
	record, err := l.Read()
	if err != nil {
		return err
	}

	before := Record{Schema: record.Schema, Seeded: record.Seeded, Images: slices.Clone(record.Images)}

	if err := fn(&record); err != nil {
		return err
	}

	if record.Seeded == before.Seeded && slices.Equal(record.Images, before.Images) {
		return nil
	}

	record.Schema = SchemaVersion

	if record.Images == nil {
		record.Images = []string{}
	}

	data, err := json.Marshal(record, jsontext.WithIndent("  "))
	if err != nil {
		return errors.Wrap(err, "could not encode image ledger: %s", l.path)
	}

	if err := l.files.MkdirAll(filepath.Dir(l.path), dirMode); err != nil {
		return errors.Wrap(err, "could not write image ledger: %s", l.path)
	}

	if err := l.files.WriteFile(l.path, append(data, '\n'), fileMode); err != nil {
		return errors.Wrap(err, "could not write image ledger: %s", l.path)
	}

	return nil
}

type podman interface {
	ImageExists(ctx context.Context, reference string) (bool, error)
	PullImage(ctx context.Context, reference string) error
}

type ledger interface {
	Add(references ...string) error
	Remove(references ...string) error
}

// Puller pulls images and records each pull in the ledger. Whatever pulls
// an image for brrito goes through one: the image of an instance, and the
// builder image of a build.
type Puller struct {
	podman podman
	ledger ledger
}

func NewPuller(podman podman, ledger ledger) *Puller {
	return &Puller{
		podman: podman,
		ledger: ledger,
	}
}

func (p *Puller) ImageExists(ctx context.Context, reference string) (bool, error) {
	return p.podman.ImageExists(ctx, reference) //nolint:wrapcheck // The host names the image.
}

// PullImage pulls an image and records it as brrito's. The caller pulls
// only what the storage lacks, so an image that was there before brrito
// wanted it never comes through here and is never recorded.
//
// The record is written before the pull, as state lists a resource before
// it exists. A brrito that is killed in between leaves an image on record
// that may not be there, which brrito gc drops, where the other way round
// would leave an image nothing knows of.
func (p *Puller) PullImage(ctx context.Context, reference string) error {
	if err := p.ledger.Add(reference); err != nil {
		return err //nolint:wrapcheck // The ledger names itself and the image.
	}

	err := p.podman.PullImage(ctx, reference)
	if err == nil {
		return nil
	}

	// A pull that failed left no image, and the record of it would make
	// brrito's an image someone else pulls later. The record stays when
	// the storage cannot be asked.
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkTimeout)
	defer cancel()

	if exists, existsErr := p.podman.ImageExists(check, reference); existsErr == nil && !exists {
		// Best effort. The pull's error is the one to report, and gc drops
		// a record of an image that is not there.
		_ = p.ledger.Remove(reference)
	}

	return err //nolint:wrapcheck // The host names the image.
}
