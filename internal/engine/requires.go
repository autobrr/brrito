package engine

import (
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

// installed is an instance on the machine with the recipe it came from and
// the resources state records of it.
type installed struct {
	key       state.Key
	recipe    *recipe.Recipe
	resources []state.Resource
}

// meets reports whether the instance provides the capability to an instance
// of owner. An app serves its own owner, and an app of the machine serves
// everyone. One user's app is never wired to another user's.
func (i installed) meets(capability, owner string) bool {
	return slices.Contains(i.recipe.Provides, capability) && (i.key.Owner == "" || i.key.Owner == owner)
}

// others returns every instance on the machine but self. An instance whose
// recipe left the catalog is left out: nothing says what it provides or
// requires.
func (e *Engine) others(self state.Key) ([]installed, error) {
	keys, err := e.state.List()
	if err != nil {
		return nil, errors.Wrap(err, "could not list instances")
	}

	var others []installed

	for _, key := range keys {
		if key == self {
			continue
		}

		other, err := e.state.FindByKey(key)
		if err != nil {
			return nil, errors.Wrap(err, "could not read instance: %s", key)
		}

		r, err := e.recipes.FindByName(other.Recipe)
		if err != nil {
			continue
		}

		others = append(others, installed{key: key, recipe: r, resources: other.Resources})
	}

	return others, nil
}

// checkRequires refuses a new instance that requires what no instance on the
// machine provides to its owner. brrito installs no provider on its own:
// brrito.toml lists what the user asked for.
//
// An instance that is installed is not asked again. What it requires was
// there at its install, and a remove of the provider is refused while it
// stands. If the provider's recipe has left the catalog since, or the
// instance's recipe has come to require more, refusing the instance would
// only keep brrito from reporting on it and repairing it.
//
// provided names capabilities to take as provided all the same.
func (e *Engine) checkRequires(r *recipe.Recipe, key state.Key, recorded *state.Instance, provided []string) error {
	if len(r.Requires) == 0 || recorded != nil {
		return nil
	}

	others, err := e.others(key)
	if err != nil {
		return err
	}

	for _, capability := range r.Requires {
		if slices.Contains(provided, capability) {
			continue
		}

		if slices.ContainsFunc(others, func(other installed) bool { return other.meets(capability, key.Owner) }) {
			continue
		}

		return errors.Invalid("recipe %s requires %s, which nothing installed provides to %s: %s", r.Name, capability, key, e.howToProvide(capability))
	}

	return nil
}

// howToProvide names the recipes that provide a capability.
func (e *Engine) howToProvide(capability string) string {
	var names []string

	for _, r := range e.recipes.List() {
		if slices.Contains(r.Provides, capability) {
			names = append(names, r.Name)
		}
	}

	if len(names) == 0 {
		return "no recipe provides it"
	}

	return "install " + strings.Join(names, " or ") + " first"
}

// CheckRemove reports whether a remove of an instance would be refused for
// what other instances require of it. gone names instances to take as
// removed already, as the ones a dry run removes ahead of this one.
func (e *Engine) CheckRemove(key state.Key, gone []state.Key) error {
	instance, err := e.state.FindByKey(key)
	if err != nil {
		return errors.Wrap(err, "could not remove instance: %s", key)
	}

	if err := e.checkRequired(key, instance.Recipe, gone); err != nil {
		return errors.Wrap(err, "could not remove instance: %s", key)
	}

	return nil
}

// checkRequired refuses the remove of an instance that another one requires
// and that nothing else would stand in for. recipeName is the recipe the
// instance came from, and gone names instances that no longer count.
//
// An instance that itself requires what only the other provides is not held
// back by it. Neither of the two could go first, and brrito would keep both
// for good.
func (e *Engine) checkRequired(key state.Key, recipeName string, gone []state.Key) error {
	r, err := e.recipes.FindByName(recipeName)
	if err != nil || len(r.Provides) == 0 {
		// A recipe that left the catalog provides nothing brrito knows of.
		return nil //nolint:nilerr // See above.
	}

	others, err := e.others(key)
	if err != nil {
		return err
	}

	others = slices.DeleteFunc(others, func(other installed) bool { return slices.Contains(gone, other.key) })
	self := installed{key: key, recipe: r}
	all := append([]installed{self}, others...)

	for _, other := range others {
		for _, capability := range other.recipe.Requires {
			if !self.meets(capability, other.key.Owner) {
				continue
			}

			standIn := slices.ContainsFunc(others, func(third installed) bool {
				return third.meets(capability, other.key.Owner)
			})
			if standIn || reliesOn(self, other.key, all, nil) {
				continue
			}

			return errors.Invalid("%s requires %s, which %s alone provides: remove %s first", other.key, capability, key, other.key)
		}
	}

	return nil
}

// reliesOn reports whether an instance requires what target alone provides
// to it, itself or through the one provider of something else it requires.
// seen holds the instances on the way here, so a ring of them ends.
func reliesOn(i installed, target state.Key, all []installed, seen []state.Key) bool {
	if slices.Contains(seen, i.key) {
		return false
	}

	seen = append(seen, i.key)

	for _, capability := range i.recipe.Requires {
		var providers []installed

		for _, other := range all {
			if other.key != i.key && other.meets(capability, i.key.Owner) {
				providers = append(providers, other)
			}
		}

		if len(providers) != 1 {
			continue
		}

		if providers[0].key == target || reliesOn(providers[0], target, all, seen) {
			return true
		}
	}

	return false
}
