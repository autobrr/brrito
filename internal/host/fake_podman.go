package host

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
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

// DropImage takes an image out of the machine's storage, as podman rmi or
// a prune does.
func (f *Fake) DropImage(reference string) {
	f.m.Lock()
	defer f.m.Unlock()

	delete(f.images, imageKey(reference))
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

// fakeQuadlet is what the fake's Quadlet makes of a file.
type fakeQuadlet struct {
	// name is the file's name in Quadlet's directory.
	name string
	data []byte
	// image is what the [Container] section names to run.
	image string
	// wanted says the [Install] section names a target that starts the
	// unit at boot.
	wanted bool
	// unread is why Quadlet could not read the file at all, and refused why
	// it read the file and could make no unit of it.
	unread  string
	refused string
}

// unit is the service Quadlet makes of the file.
func (q *fakeQuadlet) unit() string {
	return strings.TrimSuffix(q.name, fakeQuadletSuffix) + serviceSuffix
}

// parseQuadlet reads a file the way Quadlet does, as far as the fake goes:
// sections, keys with a value, and comments. It knows the mistakes of a
// line that is none of those, of a key before the first section, and of a
// file that names no image.
//
// A comment starts with a number sign. Podman 5 takes a semicolon too, and
// Podman 4.9 cannot read a file with such a line, so the fake cannot either.
func parseQuadlet(name string, data []byte) fakeQuadlet {
	q := fakeQuadlet{name: name, data: data}
	section, n := "", 0

	for line := range strings.SplitSeq(string(data), "\n") {
		n++

		line = strings.TrimSpace(line)

		switch {
		case line == "", strings.HasPrefix(line, "#"):
			continue
		case strings.HasPrefix(line, ";"):
			q.unread = fmt.Sprintf("file contains line %d: “%s” which is not a key-value pair, group, or comment", n, line)

			return q
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			section = line

			continue
		}

		key, value, ok := strings.Cut(line, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)

		switch {
		case !ok:
			q.unread = fmt.Sprintf("file contains line %d: “%s” which is not a key-value pair, group, or comment", n, line)

			return q
		case section == "":
			q.unread = "key file does not start with a group"

			return q
		case section == "[Container]" && key == "Image":
			q.image = value
		case section == "[Install]" && (key == "WantedBy" || key == "RequiredBy"):
			q.wanted = q.wanted || value != ""
		}
	}

	if q.image == "" {
		q.refused = fakeNoImage
	}

	return q
}

func (f *Fake) QuadletCheck(ctx context.Context, name string, content []byte) (string, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return "", errors.Wrap(err, "could not check container unit: %s", name)
	}

	if !f.hasPodman() {
		return "", errors.Wrap(ErrNoPodman, "could not check container unit: %s", name)
	}

	q := parseQuadlet(name, content)

	return cmp.Or(q.unread, q.refused), nil
}

func (f *Fake) QuadletErrors(ctx context.Context) ([]string, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, errors.Wrap(err, "could not check container units")
	}

	if !f.hasPodman() {
		return nil, errors.Wrap(ErrNoPodman, "could not check container units")
	}

	var refusals []string

	for _, q := range f.quadlets() {
		switch {
		case q.unread != "":
			refusals = append(refusals, quadletLoading+path.Join(fakeQuadletDir, q.name)+`", `+q.unread)
		case q.refused != "":
			refusals = append(refusals, quadletConverting+q.name+`": `+q.refused)
		}
	}

	return refusals, nil
}

// quadlets returns what Quadlet makes of each container file in its
// directory, in the order of their names. A symlink counts as what it leads
// to, and one that leads to no file is a file Quadlet cannot read.
func (f *Fake) quadlets() []fakeQuadlet {
	dir, err := f.existing(fakeQuadletDir, true)
	if err != nil || !dir.node.isDir() {
		return nil
	}

	var files []fakeQuadlet

	for _, name := range slices.Sorted(maps.Keys(dir.node.children)) {
		if !strings.HasSuffix(name, fakeQuadletSuffix) {
			continue
		}

		file, err := f.existing(path.Join(fakeQuadletDir, name), true)

		switch {
		case err != nil:
			files = append(files, fakeQuadlet{name: name, unread: "no such file or directory"})
		case file.node.isDir():
			files = append(files, fakeQuadlet{name: name, unread: "is a directory"})
		default:
			files = append(files, parseQuadlet(name, file.node.data))
		}
	}

	return files
}

// generate does what Quadlet does when systemd reloads: it makes a service
// of every file in its directory that names an image, and drops the service
// of a file that is gone. A machine without Podman has no Quadlet, and keeps
// no such service.
//
// The fake's Quadlet is Podman 5's. With one file it cannot read at all, it
// makes no unit of any file, where Podman 4.9 passes over that one.
func (f *Fake) generate() {
	clear(f.generated)

	if !f.hasPodman() {
		return
	}

	files := f.quadlets()
	if slices.ContainsFunc(files, func(q fakeQuadlet) bool { return q.unread != "" }) {
		return
	}

	for _, q := range files {
		if q.refused != "" {
			continue
		}

		f.generated[q.unit()] = bytes.Clone(q.data)

		// The target that wants a unit has systemd hold it from the reload on.
		f.unit(q.unit())
	}
}

// quadletSource returns the file a generated unit was made of, as it is now.
func (f *Fake) quadletSource(unit string) ([]byte, bool) {
	name := strings.TrimSuffix(unit, serviceSuffix) + fakeQuadletSuffix

	at, err := f.existing(path.Join(fakeQuadletDir, name), true)
	if err != nil || at.node.isDir() {
		return nil, false
	}

	return at.node.data, true
}

// startContainer is what the start of a generated unit does before its
// program runs: it pulls an image the storage does not hold.
func (f *Fake) startContainer(definition []byte) error {
	image := parseQuadlet("", definition).image

	if _, ok := f.images[imageKey(image)]; ok {
		return nil
	}

	return f.pull(image)
}
