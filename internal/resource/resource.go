// Package resource holds the things the engine keeps on a machine the way a
// recipe asks: directories, files and the link to an instance's artifact.
//
// Every kind answers the same calls. Diff says how the machine differs, Apply
// makes it match and Delete takes the resource away. Snapshot records what
// Apply is about to change and Restore puts that back, which is how a failed
// apply is undone. Attrs is what state keeps, and each kind has a Load that
// builds the resource from it again.
//
// A resource never prints and never asks.
package resource

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/pkg/errors"
)

// parentMode is the mode of a directory created on the way to a resource.
const parentMode fs.FileMode = 0o755

type Action string

const (
	ActionNone   Action = "none"
	ActionCreate Action = "create"
	ActionUpdate Action = "update"
)

func (a Action) String() string {
	return string(a)
}

// Change is what Apply would do to make the machine match a resource.
type Change struct {
	Action Action
	// Differences say what is wrong with a resource that exists. One that
	// is missing has none.
	Differences []Difference
}

type Difference struct {
	// Field is the property that differs, such as "perm".
	Field string
	Have  string
	Want  string
}

func update(differences []Difference) Change {
	if len(differences) == 0 {
		return Change{Action: ActionNone}
	}

	return Change{
		Action:      ActionUpdate,
		Differences: differences,
	}
}

// Owner is the user and group a directory or a file belongs to. State keeps
// the numbers, so removing an instance works when the user is gone.
type Owner struct {
	UID int `json:"uid"`
	GID int `json:"gid"`
}

func (o Owner) String() string {
	return strconv.Itoa(o.UID) + ":" + strconv.Itoa(o.GID)
}

// Perm is a permission. State shows it the way people write one, as "0640".
type Perm fs.FileMode

func (p Perm) String() string {
	return fmt.Sprintf("%04o", uint32(p))
}

func (p Perm) MarshalText() ([]byte, error) {
	return []byte(p.String()), nil
}

func (p *Perm) UnmarshalText(text []byte) error {
	value, err := strconv.ParseUint(string(text), 8, 32)
	if err != nil || value > 0o777 {
		return errors.New("permission '%s' is not an octal number up to 0777", text)
	}

	*p = Perm(value)

	return nil
}

type parentFiles interface {
	Stat(name string) (host.FileInfo, error)
	Mkdir(name string, perm fs.FileMode) error
	Chown(name string, uid, gid int) error
	Remove(name string) error
}

// missingParents returns the directories above name that do not exist, the
// highest first.
func missingParents(files parentFiles, name string) ([]string, error) {
	var missing []string

	for dir := filepath.Dir(name); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		_, err := files.Stat(dir)
		if err == nil {
			break
		}

		if !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.Wrap(err, "could not check the directories above: %s", name)
		}

		missing = append(missing, dir)
	}

	slices.Reverse(missing)

	return missing, nil
}

// createParents creates the directories above name that are missing and
// gives them to owner. An app's config sits in its owner's home, and a
// directory left to root on the way there would lock the owner out.
func createParents(files parentFiles, name string, owner Owner) error {
	missing, err := missingParents(files, name)
	if err != nil {
		return err
	}

	for _, dir := range missing {
		if err := files.Mkdir(dir, parentMode); err != nil {
			return errors.Wrap(err, "could not create the directories above: %s", name)
		}

		if err := files.Chown(dir, owner.UID, owner.GID); err != nil {
			return errors.Wrap(err, "could not create the directories above: %s", name)
		}
	}

	return nil
}

// removeParents removes directories that createParents made, the deepest
// first. It stops at one that something else has filled since.
func removeParents(files parentFiles, dirs []string) error {
	for _, dir := range slices.Backward(dirs) {
		err := files.Remove(dir)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if errors.Is(err, syscall.ENOTEMPTY) {
			return nil
		}

		return errors.Wrap(err, "could not remove directory: %s", dir)
	}

	return nil
}
