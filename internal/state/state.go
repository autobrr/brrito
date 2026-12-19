// Package state keeps what brrito knows about each instance on disk: the
// choices it was installed with and every resource the engine created for it.
package state

import (
	"encoding/json/jsontext"
	"regexp"

	"github.com/autobrr/brrito/pkg/errors"
)

// SchemaVersion is the state file format this brrito writes. A file with a
// higher one came from a newer brrito and is refused, not guessed at.
const SchemaVersion = 1

// ErrNotFound reports an instance with no recorded state.
var ErrNotFound = errors.Sentinel("instance not found")

// Both parts of a key become directory names, so neither may hold a path
// separator or be a dot name.
var (
	rxpName  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	rxpOwner = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}\$?$`)
)

// Key identifies an instance. No two instances share both an owner and a name.
//
// An app that is installed once for the whole machine, such as one from a
// package, has no owner, and its instance an empty Owner.
type Key struct {
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

func (k Key) String() string {
	if k.Owner == "" {
		return k.Name
	}

	return k.Owner + "/" + k.Name
}

func (k Key) Validate() error {
	if k.Owner != "" && !rxpOwner.MatchString(k.Owner) {
		return errors.New("invalid instance owner '%s': must be a user name", k.Owner)
	}

	if !rxpName.MatchString(k.Name) {
		return errors.New("invalid instance name '%s': must be lowercase letters, digits and hyphens, at most 63 characters, and not start with a hyphen", k.Name)
	}

	return nil
}

// Instance is the recorded state of one instance.
type Instance struct {
	Schema int `json:"schema"`
	Key
	Recipe string `json:"recipe"`
	// RecipeDigest is the digest of the recipe that rendered the instance at
	// its last apply, and LockOrigin where the lock that picked its artifact
	// came from. LockOrigin is empty when no lock picked one: for an app from
	// a package, and for a custom build.
	// Nothing reads them yet. They are there for an update channel that
	// delivers locks apart from the recipes a brrito embeds, which has to
	// know what each instance was rendered from. A file from a brrito before
	// them has neither, and gets both at the next apply.
	RecipeDigest string `json:"recipe_digest,omitempty"`
	LockOrigin   string `json:"lock_origin,omitempty"`
	Source       string `json:"source,omitempty"`
	Version      string `json:"version,omitempty"`
	// Inputs holds every input as it was resolved, so a later apply reuses an
	// allocated port instead of picking a new one.
	Inputs map[string]string `json:"inputs,omitempty"`
	// Variants holds the value of each variant, which picked the artifact.
	Variants map[string]string `json:"variants,omitempty"`
	// URL and SHA256 name a custom build, one the user gave in place of the
	// lock's. Version is then the name the user gave it.
	URL       string     `json:"url,omitempty"`
	SHA256    string     `json:"sha256,omitempty"`
	Resources []Resource `json:"resources"`
}

// Resource records one thing the engine created for an instance. Kind and ID
// identify it, and Attrs belongs to the kind: what is needed to notice drift
// and to delete the resource without the recipe.
type Resource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	// Attrs is left out only when there is none. With omitempty a kind's
	// `{}` would be dropped too, and read back as no attrs at all.
	Attrs jsontext.Value `json:"attrs,omitzero"`
}
