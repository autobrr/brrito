package resource

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const KindImage = "image"

type images interface {
	ImageExists(ctx context.Context, reference string) (bool, error)
	PullImage(ctx context.Context, reference string) error
}

// Image is the container image an instance runs, in the machine's container
// storage. Instances share an image as they share an artifact in the store,
// so brrito pulls one and never removes it.
type Image struct {
	// ByDigest is the repository and the digest, which is what Podman goes by.
	ByDigest string `json:"-"`
	// Image is the repository with the tag the lock names beside the
	// digest. The tag is for people: Podman passes over it.
	Image string `json:"image"`
	// Version is the app's version the lock pins the image as. State keeps
	// it so that an instance can stay on an image its lock no longer lists.
	Version string `json:"version"`

	podman images
}

// NewImage is the image a lock pins as a version of the app: image is the
// repository with its tag, and digest what the tag led to when the pin was
// made.
func NewImage(podman images, version, image, digest string) *Image {
	return &Image{
		ByDigest: repository(image) + "@" + digest,
		Image:    image,
		Version:  version,
		podman:   podman,
	}
}

// LoadImage builds an image from what state keeps of it.
func LoadImage(podman images, id string, attrs jsontext.Value) (*Image, error) {
	i := &Image{ByDigest: id, podman: podman}

	if err := json.Unmarshal(attrs, i); err != nil {
		return nil, errors.Wrap(err, "could not read image from state: %s", id)
	}

	return i, nil
}

// repository drops the tag of an image's name. A colon before the last
// slash is a registry's port and no tag.
func repository(image string) string {
	if at := strings.LastIndex(image, ":"); at > strings.LastIndex(image, "/") {
		return image[:at]
	}

	return image
}

func (i *Image) Kind() string {
	return KindImage
}

func (i *Image) ID() string {
	return i.ByDigest
}

// Reference names the image for Podman and for people at once: the
// repository, the tag and the digest. It is what a container's unit runs.
func (i *Image) Reference() string {
	_, digest, _ := strings.Cut(i.ByDigest, "@")

	return i.Image + "@" + digest
}

func (i *Image) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(i)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode image: %s", i.ByDigest)
	}

	return attrs, nil
}

func (i *Image) Diff(ctx context.Context) (Change, error) {
	exists, err := i.podman.ImageExists(ctx, i.Reference())
	// A machine without Podman has no image. A plan is made of one when the
	// same run installs Podman before the app, and the pull then finds it.
	if err != nil && !errors.Is(err, host.ErrNoPodman) {
		return Change{}, errors.Wrap(err, "could not check image: %s", i.ByDigest)
	}

	if !exists {
		return Change{Action: ActionCreate}, nil
	}

	return Change{Action: ActionNone}, nil
}

// Apply pulls the image. The start of a container's unit would pull it too,
// inside the time a start gets, and a slow registry would then read as an
// app that does not start.
func (i *Image) Apply(ctx context.Context) error {
	change, err := i.Diff(ctx)
	if err != nil {
		return err
	}

	if change.Action == ActionNone {
		return nil
	}

	if err := i.podman.PullImage(ctx, i.Reference()); err != nil {
		return errors.Wrap(err, "could not fetch image: %s", i.ByDigest)
	}

	return nil
}

// Stays is always true: brrito never removes an image, which another
// instance may run and Podman's own containers may use.
func (i *Image) Stays(_ bool) bool {
	return true
}

// Delete leaves the image in the storage, with a purge too.
func (i *Image) Delete(_ context.Context, _ bool) error {
	return nil
}

// Snapshot has nothing to keep: an image that was pulled stays, and one
// that is there is never changed.
func (i *Image) Snapshot(_ context.Context) (jsontext.Value, error) {
	return jsontext.Value("{}"), nil
}

// Restore leaves an image the apply pulled. It is the same bytes at the
// next try, and the unit that was put back runs the one it ran before.
func (i *Image) Restore(_ context.Context, _ jsontext.Value) error {
	return nil
}
