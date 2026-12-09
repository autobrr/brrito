package recipe

import (
	"bytes"
	"io/fs"
	"path"

	"github.com/autobrr/bale/pkg/errors"

	"github.com/pelletier/go-toml/v2"
)

const (
	recipeFile = "recipe.toml"
	lockFile   = "versions.lock"
)

// Parse reads the recipe in fsys, a directory holding recipe.toml,
// versions.lock and the templates the recipe names, and checks all of it.
//
// A recipe that parses is one the engine can run: every key is known, every
// template exists and every variable in use is defined.
func Parse(fsys fs.FS) (*Recipe, error) {
	var r Recipe
	if err := decode(fsys, recipeFile, &r); err != nil {
		return nil, err
	}

	r.Templates = make(map[string]string, len(r.Files))

	for _, file := range r.Files {
		if file.Template == "" {
			continue
		}

		// fs.FS refuses rooted and dot-dot paths, so a template cannot reach
		// outside the recipe.
		content, err := fs.ReadFile(fsys, path.Clean(file.Template))
		if err != nil {
			return nil, errors.Wrap(err, "invalid recipe %s: could not read template of file '%s'", r.Name, file.Path)
		}

		r.Templates[file.Template] = string(content)
	}

	if err := r.validate(); err != nil {
		return nil, errors.Wrap(err, "invalid recipe %s", r.Name)
	}

	var lock Lock
	if err := decode(fsys, lockFile, &lock); err != nil {
		return nil, errors.Wrap(err, "invalid recipe %s", r.Name)
	}

	if err := lock.validate(r.Source); err != nil {
		return nil, errors.Wrap(err, "invalid recipe %s: %s", r.Name, lockFile)
	}

	r.Lock = &lock

	return &r, nil
}

// decode reads one TOML file strictly: a key the target has no field for is
// an error, so a typo in a recipe is caught and not silently ignored.
func decode(fsys fs.FS, name string, target any) error {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return errors.Wrap(err, "could not read %s", name)
	}

	decoder := toml.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(target); err != nil {
		// Both error types render the offending lines with a marker, which
		// tells a recipe author more than the one-line message does.
		if strict, ok := errors.AsType[*toml.StrictMissingError](err); ok {
			return errors.New("could not parse %s: unknown key\n%s", name, strict.String())
		}

		if syntax, ok := errors.AsType[*toml.DecodeError](err); ok {
			return errors.New("could not parse %s\n%s", name, syntax.String())
		}

		return errors.Wrap(err, "could not parse %s", name)
	}

	return nil
}
