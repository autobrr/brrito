package host

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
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

	// quadletDirs names the directory Quadlet reads in place of its own.
	quadletDirs = "QUADLET_UNIT_DIRS"

	// What Quadlet's dry run says of a file it refuses. It names a file it
	// read and could make no unit of, and gives the path of one it could
	// not read at all.
	quadletConverting = `converting "`
	quadletLoading    = `error loading "`

	// quadletSilent stands in for the reason Podman 4.9 does not give of a
	// file it cannot read.
	quadletSilent = "it is not a file Quadlet can read, and Quadlet does not say why"

	serviceSuffix = ".service"
)

// ErrNoPodman reports a machine without a Podman that runs a container from
// a Quadlet file: none at all, or one from before 4.4.
var ErrNoPodman = errors.Sentinel("podman 4.4 or later is not installed")

// ImageExists reports whether the machine's container storage holds an
// image. The reference names it with a digest, and may name a tag too, which
// Podman passes over.
func (l *Local) ImageExists(ctx context.Context, reference string) (bool, error) {
	res, err := l.Run(ctx, Command{Name: l.podman, Args: []string{"image", "exists", reference}})

	switch {
	case err == nil:
		return true, nil
	case ctx.Err() != nil:
		return false, errors.Wrap(ctx.Err(), "could not look for image: %s", reference)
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
	// A pull that ctx ended exits with no word of its own.
	case ctx.Err() != nil:
		return errors.Wrap(ctx.Err(), "could not pull image: %s", reference)
	case errors.Is(err, fs.ErrNotExist):
		return errors.Wrap(ErrNoPodman, "could not pull image: %s", reference)
	default:
		return errors.Wrap(err, "could not pull image: %s", reference)
	}
}

// QuadletCheck has Quadlet read content as a file of the given name, in a
// directory of the check's own, and returns why Quadlet would make no unit
// of it, in Quadlet's words. It returns nothing for a file Quadlet takes.
//
// It is for before the file goes into Quadlet's directory. With one file
// there that it cannot read, Podman 5 makes no unit of any, and systemd
// forgets every container's unit at the next reload.
//
// Quadlet sees the file alone. Podman 5 refuses one that names another
// Quadlet file, as Network=name.network does, which is not beside it.
func (l *Local) QuadletCheck(ctx context.Context, name string, content []byte) (string, error) {
	dir, err := os.MkdirTemp("", "brrito-quadlet-")
	if err != nil {
		return "", errors.Wrap(cause(err), "could not check container unit: %s", name)
	}

	defer func() { _ = os.RemoveAll(dir) }()

	file := filepath.Join(dir, name)

	if err := os.WriteFile(file, content, 0o600); err != nil {
		return "", errors.Wrap(cause(err), "could not check container unit: %s", name)
	}

	res, err := l.dryRun(ctx, quadletDirs+"="+dir)
	if err != nil {
		return "", errors.Wrap(err, "could not check container unit: %s", name)
	}

	// The dry run prints each unit it would make under its name.
	unit := "---" + strings.TrimSuffix(name, filepath.Ext(name)) + serviceSuffix + "---"

	for line := range strings.SplitSeq(res.Stdout, "\n") {
		if strings.TrimSpace(line) == unit {
			return "", nil
		}
	}

	for _, refusal := range quadletErrors(res.Stderr) {
		if reason, ok := strings.CutPrefix(refusal, quadletConverting+name+`": `); ok {
			return reason, nil
		}

		if reason, ok := strings.CutPrefix(refusal, quadletLoading+file+`", `); ok {
			return reason, nil
		}
	}

	return quadletSilent, nil
}

// QuadletErrors returns what Quadlet says is wrong with the files in its
// directory, a line for each file it refuses, and nothing when it takes
// them all.
//
// A reload of systemd runs Quadlet and does not fail when Quadlet does.
// systemd then knows no unit of a refused file, and only a dry run of
// Quadlet says why.
func (l *Local) QuadletErrors(ctx context.Context) ([]string, error) {
	res, err := l.dryRun(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "could not check container units")
	}

	return quadletErrors(res.Stderr), nil
}

// dryRun has Quadlet print the units it would make and what it refuses. It
// exits 1 when it refused a file, which is an answer.
func (l *Local) dryRun(ctx context.Context, env ...string) (Result, error) {
	res, err := l.Run(ctx, Command{Name: l.quadlet, Args: []string{"--dryrun"}, Env: env})

	switch {
	case err == nil, res.ExitCode == 1:
		return res, nil
	// The callers say what the dry run was for.
	case ctx.Err() != nil:
		return Result{}, ctx.Err() //nolint:wrapcheck // As above.
	case errors.Is(err, fs.ErrNotExist):
		return Result{}, ErrNoPodman //nolint:wrapcheck // As above.
	default:
		return Result{}, err
	}
}

// quadletErrors picks the lines about refused files out of what a dry run
// printed, each from where it names the file. Some Podman start every line
// with the program's name and pid, and some only the first.
func quadletErrors(output string) []string {
	var refusals []string

	for line := range strings.SplitSeq(output, "\n") {
		for _, marker := range []string{quadletConverting, quadletLoading} {
			if at := strings.Index(line, marker); at >= 0 {
				refusals = append(refusals, strings.TrimSpace(line[at:]))

				break
			}
		}
	}

	return refusals
}
