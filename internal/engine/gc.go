package engine

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/images"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

// Why a gc leaves an image that is on brrito's record and that no instance
// runs.
const (
	leftInUse = "a container uses it"
	// With the tags.
	leftTagged   = "it is tagged %s, and brrito tags no image"
	leftNamed    = "it has another name, which keeps it"
	leftNoPodman = "podman is not installed, so nothing can remove it"
)

// imageLedger is the record of the images brrito pulled.
type imageLedger interface {
	Read() (images.Record, error)
	Add(references ...string) error
	Seed(references []string) error
	Remove(references ...string) error
}

// pulls is what an instance's image is looked for and pulled with.
type pulls interface {
	ImageExists(ctx context.Context, reference string) (bool, error)
	PullImage(ctx context.Context, reference string) error
}

// SetImages gives the engine the record of the images brrito pulled. Every
// pull of an instance's image is written to it from then on, and a gc
// removes only what it names. An engine without one removes no image.
func (e *Engine) SetImages(ledger imageLedger) {
	e.ledger = ledger
	e.pulls = images.NewPuller(e.host, ledger)
}

// GC is what a gc removed, or would remove.
type GC struct {
	// DryRun says nothing was removed.
	DryRun  bool
	Removed []GCItem
	// Kept is what no instance uses and a journal still names: the undo of
	// an apply that was cut off needs it.
	Kept []GCKept
	// Left is what a gc found where it removes things and did not remove.
	Left []GCLeft
	// Freed is the size of all that was removed, in bytes.
	Freed int64
}

// GCItem is one thing a gc removed: a directory or a file by its path, or
// an image by its repository and digest.
type GCItem struct {
	Kind string
	ID   string
	// Bytes is the size of a directory's files, or the size Podman gives
	// for an image, of which layers another image shares stay.
	Bytes int64
}

// GCKept is one thing only journals hold, and the instances they are of.
type GCKept struct {
	Kind      string
	ID        string
	Instances []state.Key
}

// GCLeft is one thing a gc did not remove, and why.
type GCLeft struct {
	Kind   string
	ID     string
	Reason string
}

// GC removes what brrito put on the machine and no longer uses: artifacts
// in the store, downloads and source tarballs in the cache, what builds
// left behind, and the images brrito pulled. With dryRun it removes nothing
// and returns what it would.
//
// In use is what any instance's state names, what its link points at, and
// what a journal names, before the apply or after: the undo of an apply
// that was cut off goes back to the old artifact. A gc keeps all of that.
// It refuses to run when it cannot read an instance's state or journal,
// since it then cannot tell what that instance uses.
//
// It holds the apply lock all the while, so no apply stores or pulls what
// a gc would take for left over. It returns what it got done beside an
// error.
func (e *Engine) GC(ctx context.Context, dryRun bool) (*GC, error) {
	unlock, err := e.state.Lock()
	if err != nil {
		return nil, errors.Wrap(err, "could not start gc")
	}

	// The kernel drops the lock with the process, so a failed unlock costs nothing.
	defer func() { _ = unlock() }()

	if !dryRun {
		if err := e.seedImages(); err != nil {
			return nil, err
		}
	}

	return e.gc(ctx, dryRun)
}

// Reclaimable returns the space a gc would free, in bytes. It takes no
// lock, since a status asks for it and must not stand in an apply's way,
// so it is an estimate while one runs.
func (e *Engine) Reclaimable(ctx context.Context) (int64, error) {
	report, err := e.gc(ctx, true)
	if err != nil {
		return 0, err
	}

	return report.Freed, nil
}

func (e *Engine) gc(ctx context.Context, dryRun bool) (*GC, error) {
	used, err := e.uses()
	if err != nil {
		return nil, err
	}

	report := &GC{DryRun: dryRun}

	swept, err := e.store.Sweep(ctx, used.dir, dryRun)
	report.take(swept)

	if err != nil {
		return report, errors.Wrap(err, "could not finish gc")
	}

	if e.builder != nil {
		swept, err := e.builder.Sweep(ctx, used.build, dryRun)
		report.take(swept)

		if err != nil {
			return report, errors.Wrap(err, "could not finish gc")
		}
	}

	if err := e.sweepImages(ctx, report, used, dryRun); err != nil {
		return report, errors.Wrap(err, "could not finish gc")
	}

	// A directory only a journal holds is worth a line, where one an
	// instance runs is not.
	for _, dir := range slices.Sorted(maps.Keys(used.dirs)) {
		holder := used.dirs[dir]
		if holder.state {
			continue
		}

		if _, err := e.host.Lstat(dir); err == nil {
			report.Kept = append(report.Kept, GCKept{Kind: store.KindArtifact, ID: dir, Instances: holder.journals})
		}
	}

	slices.SortStableFunc(report.Kept, func(a, b GCKept) int {
		return cmp.Compare(a.Kind, b.Kind)
	})

	return report, nil
}

func (g *GC) take(swept store.Sweep) {
	for _, removed := range swept.Removed {
		g.removed(removed.Kind, removed.Path, removed.Bytes)
	}

	for _, left := range swept.Left {
		g.Left = append(g.Left, GCLeft{ID: left.Path, Reason: left.Reason})
	}
}

func (g *GC) removed(kind, id string, size int64) {
	g.Removed = append(g.Removed, GCItem{Kind: kind, ID: id, Bytes: size})
	g.Freed += size
}

// sweepImages removes the images on brrito's record that nothing uses, and
// takes each off the record once Podman no longer knows it by that name.
func (e *Engine) sweepImages(ctx context.Context, report *GC, used *uses, dryRun bool) error {
	if e.ledger == nil {
		return nil
	}

	record, err := e.ledger.Read()
	if err != nil {
		return err //nolint:wrapcheck // The ledger names itself.
	}

	for _, image := range record.Images {
		holder, held := used.images[image]
		if held && holder.state {
			continue
		}

		exists, err := e.host.ImageExists(ctx, image)
		if errors.Is(err, host.ErrNoPodman) {
			report.Left = append(report.Left, GCLeft{Kind: resource.KindImage, ID: image, Reason: leftNoPodman})

			continue
		}

		if err != nil {
			return errors.Wrap(err, "could not check image: %s", image)
		}

		switch {
		// Someone removed it already, or a pull of it was cut off.
		case !exists:
			if !dryRun {
				err = e.ledger.Remove(image)
			}
		case held:
			report.Kept = append(report.Kept, GCKept{Kind: resource.KindImage, ID: image, Instances: holder.journals})
		default:
			err = e.removeImage(ctx, report, image, dryRun)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

// removeImage removes an image nothing of brrito's uses, unless someone
// else has a use for it, which a dry run finds the same way.
func (e *Engine) removeImage(ctx context.Context, report *GC, image string, dryRun bool) error {
	reason, err := e.othersUse(ctx, image)
	if err != nil {
		return err
	}

	// It stays on the record: once they let go of it, it is brrito's to
	// remove again.
	if reason != "" {
		report.Left = append(report.Left, GCLeft{Kind: resource.KindImage, ID: image, Reason: reason})

		return nil
	}

	size, err := e.host.ImageSize(ctx, image)
	if err != nil {
		return errors.Wrap(err, "could not remove image: %s", image)
	}

	if dryRun {
		report.removed(resource.KindImage, image, size)

		return nil
	}

	// Never by force: an image a container was made of since the check
	// stays, whoever made the container.
	gone, err := e.host.RemoveImage(ctx, image)

	switch {
	case errors.Is(err, host.ErrImageInUse):
		report.Left = append(report.Left, GCLeft{Kind: resource.KindImage, ID: image, Reason: leftInUse})

		return nil
	case err != nil:
		return errors.Wrap(err, "could not remove image: %s", image)
	case gone:
		report.removed(resource.KindImage, image, size)
	default:
		// Podman dropped the name brrito pulled it by. What is left of it
		// is under a name someone else gave it, and theirs.
		report.Left = append(report.Left, GCLeft{Kind: resource.KindImage, ID: image, Reason: leftNamed})
	}

	return e.ledger.Remove(image) //nolint:wrapcheck // The ledger names itself.
}

// othersUse returns why an image is not brrito's alone to remove, or
// nothing when it is.
//
// A tag is a name someone else gave it: brrito pulls by digest, which
// gives an image none. Asked to remove such an image by its digest, Podman
// removes it tag and all when the tag is its only name.
func (e *Engine) othersUse(ctx context.Context, image string) (string, error) {
	tags, err := e.host.ImageTags(ctx, image)
	if err != nil {
		return "", errors.Wrap(err, "could not remove image: %s", image)
	}

	if len(tags) > 0 {
		return fmt.Sprintf(leftTagged, strings.Join(tags, ", ")), nil
	}

	inUse, err := e.host.ImageInUse(ctx, image)
	if err != nil {
		return "", errors.Wrap(err, "could not remove image: %s", image)
	}

	if inUse {
		return leftInUse, nil
	}

	return "", nil
}

// lock takes the apply lock for a change to an instance, which fails with
// a message when it cannot. The ledger is seeded first thing under it:
// before the change moves an instance off an image, or takes the instance
// out of state and with it all that says brrito had a use for the image.
func (e *Engine) lock(message string) (func(), error) {
	unlock, err := e.state.Lock()
	if err != nil {
		return nil, errors.Wrap(err, "%s", message)
	}

	// A ledger that does not read or write is a gc's to report. It stops
	// no change to an app, most of which pull no image, and a pull fails
	// on it by itself.
	_ = e.seedImages()

	// The kernel drops the lock with the process, so a failed unlock costs nothing.
	return func() { _ = unlock() }, nil
}

// seedImages records the images the instances run in a ledger that was
// never seeded, which is one from before brrito kept a record. Whatever an
// instance leaves behind after this is then on record for a gc, and the
// images instances left before it are known to nothing.
//
// The caller holds the apply lock.
func (e *Engine) seedImages() error {
	if e.ledger == nil {
		return nil
	}

	record, err := e.ledger.Read()
	if err != nil {
		return err //nolint:wrapcheck // The ledger names itself.
	}

	if record.Seeded {
		return nil
	}

	keys, err := e.state.List()
	if err != nil {
		return errors.Wrap(err, "could not list instances")
	}

	var running []string

	for _, key := range keys {
		// A state that does not read may name an image. The seed waits for
		// it, since a ledger is seeded once.
		instance, err := e.state.FindByKey(key)
		if err != nil {
			return nil //nolint:nilerr // The command that reads the state says so.
		}

		for _, r := range instance.Resources {
			_, image, err := e.named(r.Kind, r.ID, r.Attrs)
			if err == nil && image != "" {
				running = append(running, image)
			}
		}
	}

	return e.ledger.Seed(running) //nolint:wrapcheck // The ledger names itself.
}

// holder is who names a store directory or an image.
type holder struct {
	// state says an instance's state names it, or its link points at it.
	state bool
	// journals are the instances whose journal names it.
	journals []state.Key
}

// uses is everything on the machine that an instance or a journal names.
type uses struct {
	// dirs are directories of the store, and images are by repository and
	// digest.
	dirs   map[string]*holder
	images map[string]*holder
}

// dir reports whether anything names a directory of the store.
func (u *uses) dir(dir string) bool {
	_, ok := u.dirs[dir]

	return ok
}

// build reports whether anything names the build of an app with an ID,
// whose log then stays.
func (u *uses) build(app, id string) bool {
	for dir := range u.dirs {
		if filepath.Base(dir) == id && filepath.Base(filepath.Dir(dir)) == app {
			return true
		}
	}

	return false
}

func (u *uses) hold(named map[string]*holder, name string, journal *state.Key) {
	if name == "" {
		return
	}

	h, ok := named[name]
	if !ok {
		h = &holder{}
		named[name] = h
	}

	switch {
	case journal == nil:
		h.state = true
	case !slices.Contains(h.journals, *journal):
		h.journals = append(h.journals, *journal)
	}
}

// uses reads what every instance and every journal names. It fails on a
// state file or a journal it cannot read, which may name anything.
func (e *Engine) uses() (*uses, error) {
	used := &uses{dirs: make(map[string]*holder), images: make(map[string]*holder)}

	// Every directory and not only those of recorded instances: an apply
	// starts its journal before it records a new instance.
	keys, err := e.state.Dirs()
	if err != nil {
		return nil, errors.Wrap(err, "could not list instances")
	}

	for _, key := range keys {
		if err := e.usesOf(used, key); err != nil {
			return nil, errors.Wrap(err, "could not tell what instance %s uses, and so what is safe to remove", key)
		}
	}

	return used, nil
}

func (e *Engine) usesOf(used *uses, key state.Key) error {
	instance, err := e.state.FindByKey(key)

	switch {
	case err == nil:
		if err := e.hold(used, instance.Resources, nil); err != nil {
			return err
		}
	case !errors.Is(err, state.ErrNotFound):
		return err //nolint:wrapcheck // The repo names the instance.
	}

	// The unit runs through the link, whatever state says it points at.
	target, err := e.host.Readlink(e.link(key))

	switch {
	case err == nil:
		used.hold(used.dirs, filepath.Clean(target), nil)
	// No link, or something in its place that is none.
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.ENOTDIR):
	default:
		return errors.Wrap(err, "could not read artifact link: %s", e.link(key))
	}

	return e.usesOfJournal(used, key)
}

// usesOfJournal notes what the journal of an instance names, which is what
// an apply that was cut off goes back to or goes on with.
func (e *Engine) usesOfJournal(used *uses, key state.Key) error {
	path := e.journalPath(key)

	data, err := e.host.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}

		return errors.Wrap(err, "could not read journal: %s", path)
	}

	j, err := readJournal(e.host, path, data)
	if err != nil {
		return err
	}

	if j.Before != nil {
		if err := e.hold(used, j.Before.Resources, &key); err != nil {
			return err
		}
	}

	for _, step := range j.Steps {
		if err := e.hold(used, []state.Resource{{Kind: step.Kind, ID: step.ID, Attrs: step.Attrs}}, &key); err != nil {
			return err
		}

		if step.Kind != resource.KindArtifact || len(step.Snapshot) == 0 {
			continue
		}

		// Where the link pointed before the apply, which is where an undo
		// points it again.
		target, err := resource.ArtifactTarget(step.Snapshot)
		if err != nil {
			return err //nolint:wrapcheck // The resource says what it could not read.
		}

		if target != "" {
			used.hold(used.dirs, filepath.Clean(target), &key)
		}
	}

	return nil
}

// hold notes what resources name, for an instance's state or for the
// journal of the instance with a key.
func (e *Engine) hold(used *uses, resources []state.Resource, journal *state.Key) error {
	for _, r := range resources {
		dir, image, err := e.named(r.Kind, r.ID, r.Attrs)
		if err != nil {
			return err
		}

		used.hold(used.dirs, dir, journal)
		used.hold(used.images, image, journal)
	}

	return nil
}

// named returns the store directory and the image a recorded resource
// names: an artifact's directory and, for one built in a container, its
// builder image, which the next build of the instance runs in again, and
// an image by itself. Every other kind names neither.
func (e *Engine) named(kind, id string, attrs []byte) (dir, image string, err error) {
	switch kind {
	case resource.KindImage:
		return "", images.Key(id), nil
	case resource.KindArtifact:
		artifact, err := resource.LoadArtifact(e.host, e.store, id, attrs)
		if err != nil {
			return "", "", err //nolint:wrapcheck // The resource names the artifact.
		}

		if artifact.Dir != "" {
			dir = filepath.Clean(artifact.Dir)
		}

		if artifact.Build != nil && artifact.Build.Image != "" {
			image = images.Key(artifact.Build.Image)
		}

		return dir, image, nil
	default:
		return "", "", nil
	}
}
