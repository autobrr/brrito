package resource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"path/filepath"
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
)

type quadlet interface {
	QuadletRefusal(ctx context.Context, name string) (string, error)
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

// refused says why systemd knows no unit after the reload that was to make
// it. Quadlet passes over a file it cannot read without failing the reload,
// and only its dry run says what is wrong with the file.
func (u *Unit) refused(ctx context.Context) error {
	if u.generator == nil {
		return errors.New("could not load unit %s: systemd made no unit of %s", u.Name, u.Path())
	}

	reason, err := u.generator.QuadletRefusal(ctx, u.quadletFile())
	if err != nil {
		return errors.Wrap(err, "could not load unit: %s", u.Name)
	}

	if reason == "" {
		return errors.New("could not load unit %s: systemd made no unit of %s, and Quadlet names nothing wrong with the file", u.Name, u.Path())
	}

	return errors.New("could not load unit %s: Quadlet refuses %s: %s", u.Name, u.Path(), reason)
}

// quadletPath is where the Quadlet file of a unit is.
func quadletPath(unit string) string {
	return filepath.Join(quadletDir, strings.TrimSuffix(unit, serviceSuffix)+quadletSuffix)
}
