package resource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// quadletDir holds the container files a machine's admin adds. Quadlet,
	// Podman's generator for systemd, makes a service of each at a reload.
	quadletDir = "/etc/containers/systemd"

	quadletDirMode fs.FileMode = 0o755

	quadletSuffix = ".container"
	serviceSuffix = ".service"

	// quadletUnread starts what Quadlet says of a file it cannot read at
	// all, ahead of the file's path. Of a file it reads and makes no unit
	// of, it says something else, and that file costs no other its unit.
	quadletUnread = `error loading "`
)

type quadlet interface {
	QuadletCheck(ctx context.Context, name string, content []byte) (string, error)
	QuadletErrors(ctx context.Context) ([]string, error)
}

type quadletDirs interface {
	MkdirAll(name string, perm fs.FileMode) error
}

type quadletFiles interface {
	unitFiles
	quadletDirs
}

// NewQuadletUnit is the unit of an instance that runs in a container. Its
// file is a Quadlet file, and systemd knows the unit by the same name a
// native instance's has, from the reload after the file is written.
//
// Such a unit is never enabled or disabled. Whether it starts at boot is the
// file's to say, in its [Install] section, and so part of its content.
func NewQuadletUnit(files quadletFiles, manager systemd, generator quadlet, name string, content []byte) *Unit {
	sum := sha256.Sum256(content)

	return &Unit{
		Name:      name,
		SHA256:    hex.EncodeToString(sum[:]),
		Quadlet:   true,
		content:   content,
		files:     files,
		systemd:   manager,
		generator: generator,
		dirs:      files,
	}
}

// quadletFile is the name of the unit's Quadlet file, without its directory.
func (u *Unit) quadletFile() string {
	return strings.TrimSuffix(u.Name, serviceSuffix) + quadletSuffix
}

// write puts content into the unit's file.
func (u *Unit) write(content []byte) error {
	// Podman's package does not make the directory.
	if u.dirs != nil {
		if err := u.dirs.MkdirAll(quadletDir, quadletDirMode); err != nil {
			return errors.Wrap(err, "could not create directory: %s", quadletDir)
		}
	}

	if err := u.files.WriteFile(u.Path(), content, unitMode); err != nil {
		return errors.Wrap(err, "could not write file: %s", u.Path())
	}

	return nil
}

// check has Quadlet read the unit's file before it is written. A file that
// Quadlet cannot read costs more than its own unit: Podman 5 then makes no
// unit of any file in the directory, and the reload that follows takes the
// unit of every container on the machine.
func (u *Unit) check(ctx context.Context) error {
	if u.generator == nil {
		return nil
	}

	reason, err := u.generator.QuadletCheck(ctx, u.quadletFile(), u.content)
	if err != nil {
		return errors.Wrap(err, "could not write unit: %s", u.Name)
	}

	if reason != "" {
		return errors.New("could not write unit %s: Quadlet refuses the file: %s", u.Name, reason)
	}

	return nil
}

// blocked refuses a write or a reload while Quadlet's directory holds a file
// of someone else's that Quadlet cannot read. Podman 5 then makes no unit of
// any file there, so the reload would take the unit of every container on
// the machine, this one's with it, and no undo could start it again.
//
// The unit's own file does not count. The write replaces it.
func (u *Unit) blocked(ctx context.Context) error {
	if u.generator == nil {
		return nil
	}

	refusals, err := u.generator.QuadletErrors(ctx)
	if err != nil {
		return errors.Wrap(err, "could not load unit: %s", u.Name)
	}

	own := quadletUnread + u.Path() + `"`

	unread := slices.DeleteFunc(refusals, func(refusal string) bool {
		return !strings.HasPrefix(refusal, quadletUnread) || strings.HasPrefix(refusal, own)
	})
	if len(unread) == 0 {
		return nil
	}

	return errors.New("could not load unit %s: Quadlet makes no unit of any file in %s while it cannot read one of them: fix or remove it: %s",
		u.Name, quadletDir, strings.Join(unread, "; "))
}

// refused says why systemd knows no unit after the reload that was to make
// it. Quadlet took the unit's own file before it was written, and read the
// others, so what is left is a file it reads and makes no unit of, which a
// reload does not fail on and only a dry run names.
func (u *Unit) refused(ctx context.Context) error {
	if u.generator == nil {
		return errors.New("could not load unit %s: systemd made no unit of %s", u.Name, u.Path())
	}

	refusals, err := u.generator.QuadletErrors(ctx)
	if err != nil {
		return errors.Wrap(err, "could not load unit: %s", u.Name)
	}

	if len(refusals) == 0 {
		return errors.New("could not load unit %s: systemd made no unit of %s, and Quadlet names nothing wrong in %s", u.Name, u.Path(), quadletDir)
	}

	return errors.New("could not load unit %s: Quadlet made no unit of %s: %s", u.Name, u.Path(), strings.Join(refusals, "; "))
}

// QuadletPath is where the Quadlet file of a unit is.
func QuadletPath(unit string) string {
	return filepath.Join(quadletDir, strings.TrimSuffix(unit, serviceSuffix)+quadletSuffix)
}

// QuadletImage returns the image a Quadlet file names, as brrito writes it,
// and nothing for a file that names none. It is to a container what the
// target of the link is to a program in the store: what says which build
// the instance runs.
func QuadletImage(content []byte) string {
	for line := range strings.SplitSeq(string(content), "\n") {
		if image, ok := strings.CutPrefix(strings.TrimSpace(line), "Image="); ok {
			return strings.TrimSpace(image)
		}
	}

	return ""
}

// UnitImage returns the image a container's unit named when the snapshot
// was taken, and nothing for a unit that had no file.
func UnitImage(snapshot jsontext.Value) (string, error) {
	var found unitSnapshot
	if err := json.Unmarshal(snapshot, &found); err != nil {
		return "", errors.Wrap(err, "could not read snapshot of unit")
	}

	return QuadletImage(found.Content), nil
}
