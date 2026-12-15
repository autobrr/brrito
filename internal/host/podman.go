package host

import (
	"context"
	"io/fs"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// defaultPodman is the distro's package's. A Podman that came another
	// way, in /usr/local/bin for one, is not the one Quadlet's units run.
	defaultPodman = "/usr/bin/podman"

	// defaultQuadlet makes a service of each Quadlet file when systemd
	// reloads. It comes with Podman 4.4 and later.
	defaultQuadlet = "/usr/lib/systemd/system-generators/podman-system-generator"
)

// ErrNoPodman reports a machine without Podman, or with one too old to run
// a container from a Quadlet file.
var ErrNoPodman = errors.Sentinel("podman is not installed")

// ImageExists reports whether the machine's container storage holds an
// image. The reference names it with a digest, and may name a tag too, which
// Podman passes over.
func (l *Local) ImageExists(ctx context.Context, reference string) (bool, error) {
	res, err := l.Run(ctx, Command{Name: l.podman, Args: []string{"image", "exists", reference}})

	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, errors.Wrap(ErrNoPodman, "could not look for image: %s", reference)
	case res.ExitCode == 1:
		return false, nil
	default:
		return false, errors.Wrap(err, "could not look for image: %s", reference)
	}
}

// PullImage fetches an image into the machine's container storage. It takes
// as long as the registry and the image's size make it, and ctx is what
// ends one that hangs.
func (l *Local) PullImage(ctx context.Context, reference string) error {
	_, err := l.Run(ctx, Command{Name: l.podman, Args: []string{"pull", "--quiet", reference}})

	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return errors.Wrap(ErrNoPodman, "could not pull image: %s", reference)
	default:
		return errors.Wrap(err, "could not pull image: %s", reference)
	}
}

// QuadletRefusal returns why Quadlet makes no unit of a file in its
// directory, in Quadlet's words, and nothing for a file it takes or does
// not find. name is the file's name without the directory.
//
// A reload of systemd runs Quadlet, which passes over a file it cannot read
// and makes the units of the others. systemd then knows no unit of that
// name, and only a dry run of Quadlet says why.
func (l *Local) QuadletRefusal(ctx context.Context, name string) (string, error) {
	res, err := l.Run(ctx, Command{Name: l.quadlet, Args: []string{"--dryrun"}})

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", errors.Wrap(ErrNoPodman, "could not check container unit: %s", name)
	case err != nil && res.ExitCode != 1:
		return "", errors.Wrap(err, "could not check container unit: %s", name)
	}

	return quadletRefusal(res.Stderr, name), nil
}

// quadletRefusal picks what Quadlet said of one file out of what its dry
// run printed: a line for every file it read, and one for each it refused.
// Some Podman start every line with the program's name and pid, and some
// only the first.
func quadletRefusal(output, name string) string {
	marker := `converting "` + name + `": `

	for line := range strings.SplitSeq(output, "\n") {
		if _, reason, ok := strings.Cut(line, marker); ok {
			return strings.TrimSpace(reason)
		}
	}

	return ""
}
