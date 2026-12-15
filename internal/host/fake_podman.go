package host

import (
	"bytes"
	"context"
	"path"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// fakePodmanPackage is the package whose Podman the fake has. Without it
	// there is no podman to run and no generator for systemd to call.
	fakePodmanPackage = "podman"

	fakeQuadletDir    = "/etc/containers/systemd"
	fakeQuadletSuffix = ".container"

	// fakeNoImage is what Quadlet says of a file that names no image, the
	// one mistake the fake's Quadlet knows.
	fakeNoImage = "no Image or Rootfs key specified"
)

// ErrImageNotFound is what a pull fails with for an image no registry has.
var ErrImageNotFound = errors.Sentinel("manifest unknown")

// OfferImage makes a registry have an image, for a pull to find.
func (f *Fake) OfferImage(reference string) {
	f.m.Lock()
	defer f.m.Unlock()

	f.registry[imageKey(reference)] = struct{}{}
}

// PutImage puts an image into the machine's container storage, as a pull by
// another tool did.
func (f *Fake) PutImage(reference string) {
	f.m.Lock()
	defer f.m.Unlock()

	f.images[imageKey(reference)] = struct{}{}
}

// FailPulls makes every later pull fail with err, as a registry that is
// down does, and nil lets them through again.
func (f *Fake) FailPulls(err error) {
	f.m.Lock()
	defer f.m.Unlock()

	f.pullErr = err
}

// Pulls returns the references that were pulled, in order.
func (f *Fake) Pulls() []string {
	f.m.Lock()
	defer f.m.Unlock()

	return slices.Clone(f.pulls)
}

// imageKey is what Podman knows a reference by. One with a digest is the
// repository and the digest, whatever tag it names beside it.
func imageKey(reference string) string {
	name, digest, pinned := strings.Cut(reference, "@")
	if !pinned {
		return reference
	}

	// A colon before the last slash is a registry's port.
	if at := strings.LastIndex(name, ":"); at > strings.LastIndex(name, "/") {
		name = name[:at]
	}

	return name + "@" + digest
}

func (f *Fake) hasPodman() bool {
	return f.packages[fakePodmanPackage] != nil
}

func (f *Fake) ImageExists(ctx context.Context, reference string) (bool, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return false, errors.Wrap(err, "could not look for image: %s", reference)
	}

	if !f.hasPodman() {
		return false, errors.Wrap(ErrNoPodman, "could not look for image: %s", reference)
	}

	_, ok := f.images[imageKey(reference)]

	return ok, nil
}

func (f *Fake) PullImage(ctx context.Context, reference string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not pull image: %s", reference)
	}

	if !f.hasPodman() {
		return errors.Wrap(ErrNoPodman, "could not pull image: %s", reference)
	}

	return f.pull(reference)
}

func (f *Fake) pull(reference string) error {
	if f.pullErr != nil {
		return errors.Wrap(f.pullErr, "could not pull image: %s", reference)
	}

	key := imageKey(reference)

	if _, ok := f.registry[key]; !ok {
		return errors.Wrap(ErrImageNotFound, "could not pull image: %s", reference)
	}

	f.images[key] = struct{}{}
	f.pulls = append(f.pulls, reference)

	return nil
}

func (f *Fake) QuadletRefusal(ctx context.Context, name string) (string, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return "", errors.Wrap(err, "could not check container unit: %s", name)
	}

	if !f.hasPodman() {
		return "", errors.Wrap(ErrNoPodman, "could not check container unit: %s", name)
	}

	at, err := f.existing(path.Join(fakeQuadletDir, name), true)
	if err != nil || at.node.isDir() {
		return "", nil //nolint:nilerr // Quadlet says nothing of a file it does not find.
	}

	if _, ok := quadletImage(at.node.data); !ok {
		return fakeNoImage, nil
	}

	return "", nil
}

// quadletImage returns the image a Quadlet file names, and false for a file
// that names none, which Quadlet makes no unit of.
func quadletImage(data []byte) (string, bool) {
	for line := range strings.SplitSeq(string(data), "\n") {
		if image, ok := strings.CutPrefix(strings.TrimSpace(line), "Image="); ok && image != "" {
			return image, true
		}
	}

	return "", false
}

// generate does what Quadlet does when systemd reloads: it makes a service
// of every file in its directory that it can read, and drops the service of
// a file that is gone. A machine without Podman has no Quadlet, and keeps no
// such service.
func (f *Fake) generate() {
	clear(f.generated)

	if !f.hasPodman() {
		return
	}

	at, err := f.existing(fakeQuadletDir, true)
	if err != nil || !at.node.isDir() {
		return
	}

	for name, file := range at.node.children {
		unit, ok := strings.CutSuffix(name, fakeQuadletSuffix)
		if !ok || file.isDir() {
			continue
		}

		if _, ok := quadletImage(file.data); !ok {
			continue
		}

		f.generated[unit+".service"] = bytes.Clone(file.data)

		// The target that wants a unit has systemd hold it from the reload on.
		f.unit(unit + ".service")
	}
}

// quadletSource returns the file a generated unit was made of, as it is now.
func (f *Fake) quadletSource(unit string) ([]byte, bool) {
	name := strings.TrimSuffix(unit, ".service") + fakeQuadletSuffix

	at, err := f.existing(path.Join(fakeQuadletDir, name), true)
	if err != nil || at.node.isDir() {
		return nil, false
	}

	return at.node.data, true
}

// startContainer is what the start of a generated unit does before its
// program runs: it pulls an image the storage does not hold.
func (f *Fake) startContainer(definition []byte) error {
	image, ok := quadletImage(definition)
	if !ok {
		return nil
	}

	if _, ok := f.images[imageKey(image)]; ok {
		return nil
	}

	return f.pull(image)
}
