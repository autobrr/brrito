// Package catalog is the set of recipes brrito can install.
package catalog

import (
	"io/fs"
	"maps"
	"slices"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
)

// ErrNotFound reports a recipe name the catalog does not have.
var ErrNotFound = errors.Sentinel("recipe not found")

type Catalog struct {
	recipes map[string]*recipe.Recipe
}

// NewCatalog parses every recipe in fsys, which holds one directory per
// recipe. One recipe that does not parse fails the whole catalog, so a broken
// recipe is found at build time by the tests and not on a user's machine.
func NewCatalog(fsys fs.FS) (*Catalog, error) {
	names, err := Names(fsys)
	if err != nil {
		return nil, err
	}

	c := &Catalog{
		recipes: make(map[string]*recipe.Recipe, len(names)),
	}

	for _, name := range names {
		r, err := Load(fsys, name)
		if err != nil {
			return nil, err
		}

		c.recipes[r.Name] = r
	}

	return c, nil
}

// Load parses the recipe in the directory of its name in fsys, and holds
// the recipe's name to the directory's.
func Load(fsys fs.FS, name string) (*recipe.Recipe, error) {
	dir, err := fs.Sub(fsys, name)
	if err != nil {
		return nil, errors.Wrap(err, "could not open recipe: %s", name)
	}

	r, err := recipe.Parse(dir)
	if err != nil {
		return nil, errors.Wrap(err, "could not load recipe: %s", name)
	}

	if r.Name != name {
		return nil, errors.New("could not load recipe %s: its name is '%s', which must match the directory", name, r.Name)
	}

	return r, nil
}

// FindByName returns one recipe, or an error that matches ErrNotFound.
func (c *Catalog) FindByName(name string) (*recipe.Recipe, error) {
	r, ok := c.recipes[name]
	if !ok {
		return nil, errors.Wrap(ErrNotFound, "could not find recipe: %s", name)
	}

	return r, nil
}

// List returns every recipe, sorted by name.
func (c *Catalog) List() []*recipe.Recipe {
	recipes := make([]*recipe.Recipe, 0, len(c.recipes))
	for _, name := range slices.Sorted(maps.Keys(c.recipes)) {
		recipes = append(recipes, c.recipes[name])
	}

	return recipes
}
