package recipe

import (
	"bytes"
	"io/fs"
	"maps"
	"path"
	"slices"

	"github.com/autobrr/brrito/internal/secret"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/pelletier/go-toml/v2"
)

const (
	recipeFile = "recipe.toml"
	lockFile   = "versions.lock"
)

// Parse reads the recipe in fsys, a directory holding recipe.toml,
// versions.lock and the templates the recipe names, and checks all of it. A
// recipe whose app comes as a package has no versions.lock.
//
// A recipe that parses is one the engine can run: every key is known, every
// template exists and every variable in use is defined.
func Parse(fsys fs.FS) (*Recipe, error) {
	read := newReadFS(fsys)

	r, err := parseRecipe(read)
	if err != nil {
		return nil, err
	}

	if r.Lock, err = parseLock(read, r); err != nil {
		return nil, err
	}

	if r.Digest, err = read.digest(); err != nil {
		return nil, errors.Wrap(err, "invalid recipe %s", r.Name)
	}

	return r, nil
}

// parseLock reads and checks the lock of r.
func parseLock(fsys fs.FS, r *Recipe) (*Lock, error) {
	if r.Packaged() {
		// A lock would pin a version, and apt installs the one the release
		// ships. The recipe gets a lock with no versions, so that no reader
		// of it has to ask which kind of recipe this is.
		_, err := fs.Stat(fsys, lockFile)
		if err == nil {
			return nil, errors.New("invalid recipe %s: %s pins downloads, and source.package takes the version the release ships", r.Name, lockFile)
		}

		if !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.Wrap(err, "could not read recipe %s: %s", r.Name, lockFile)
		}

		return &Lock{Schema: LockSchemaVersion}, nil
	}

	var lock Lock
	if err := decode(fsys, lockFile, LockSchemaVersion, &lock); err != nil {
		return nil, errors.Wrap(err, "invalid recipe %s", r.Name)
	}

	if err := lock.validate(r); err != nil {
		return nil, errors.Wrap(&FileError{File: lockFile, Err: err}, "invalid recipe %s: %s", r.Name, lockFile)
	}

	lock.Origin = LockEmbedded

	return &lock, nil
}

// ParseUnlocked reads a recipe that has no versions.lock yet, so that brrito
// recipe bump can pin its first version. It checks what Parse checks but the
// lock, which it leaves with no versions: no install takes such a recipe.
func ParseUnlocked(fsys fs.FS) (*Recipe, error) {
	read := newReadFS(fsys)

	r, err := parseRecipe(read)
	if err != nil {
		return nil, err
	}

	r.Lock = &Lock{Schema: LockSchemaVersion}

	if r.Digest, err = read.digest(); err != nil {
		return nil, errors.Wrap(err, "invalid recipe %s", r.Name)
	}

	return r, nil
}

// parseRecipe reads and checks recipe.toml and the files it names.
func parseRecipe(fsys fs.FS) (*Recipe, error) {
	var r Recipe
	if err := decode(fsys, recipeFile, SchemaVersion, &r); err != nil {
		return nil, err
	}

	if r.Source.Prebuilt != nil && r.Source.Prebuilt.Format == "" {
		r.Source.Prebuilt.Format = FormatTarGz
	}

	if r.Source.Prebuilt != nil {
		for _, extra := range r.Source.Prebuilt.Extra {
			if extra != nil && extra.Format == "" {
				extra.Format = FormatTarGz
			}
		}
	}

	for name, s := range r.Secrets {
		if s.Form == "" {
			s.Form = secret.FormPlain
			r.Secrets[name] = s
		}
	}

	if err := r.loadTemplates(fsys); err != nil {
		return nil, err
	}

	if err := r.loadScripts(fsys); err != nil {
		return nil, err
	}

	if err := r.loadBuild(fsys); err != nil {
		return nil, err
	}

	if err := r.validate(); err != nil {
		return nil, errors.Wrap(&FileError{File: recipeFile, Err: err}, "invalid recipe %s", r.Name)
	}

	return &r, nil
}

// loadTemplates reads the template of every file, and fills in the format of
// a file that names none.
func (r *Recipe) loadTemplates(fsys fs.FS) error {
	r.Templates = make(map[string]string, len(r.Files))

	for n, file := range r.Files {
		if file.Format == "" {
			r.Files[n].Format = formatOf(file.Path)
		}

		if file.Template == "" {
			continue
		}

		// fs.FS refuses rooted and dot-dot paths, so a template cannot reach
		// outside the recipe.
		content, err := fs.ReadFile(fsys, path.Clean(file.Template))
		if err != nil {
			return errors.Wrap(err, "invalid recipe %s: could not read template of file '%s'", r.Name, file.Path)
		}

		r.Templates[file.Template] = string(content)
	}

	return nil
}

// loadScripts reads the script of every hook, which fs.FS keeps inside the
// recipe as it does a template.
func (r *Recipe) loadScripts(fsys fs.FS) error {
	hooks := r.Hooks.Each()
	r.Scripts = make(map[string]string, len(hooks))

	for _, name := range slices.Sorted(maps.Keys(hooks)) {
		script := hooks[name].Script
		if script == "" {
			return errors.New("invalid recipe %s: hook %s has no script", r.Name, name)
		}

		content, err := fs.ReadFile(fsys, path.Clean(script))
		if err != nil {
			return errors.Wrap(err, "invalid recipe %s: could not read script of hook %s", r.Name, name)
		}

		r.Scripts[script] = string(content)
	}

	return nil
}

// loadBuild reads the build's script and its patches, which fs.FS keeps
// inside the recipe as it does a template. Each path is checked before it is
// read, so a path outside build/ gets the message that says where it goes.
func (r *Recipe) loadBuild(fsys fs.FS) error {
	r.Patches = map[string]string{}

	build := r.Source.Build
	if build == nil {
		return nil
	}

	if build.Script == "" {
		return errors.New("invalid recipe %s: source.build has no script", r.Name)
	}

	if err := checkScriptPath(build.Script); err != nil {
		return errors.Wrap(err, "invalid recipe %s", r.Name)
	}

	content, err := fs.ReadFile(fsys, build.Script)
	if err != nil {
		return errors.Wrap(err, "invalid recipe %s: could not read script of source.build", r.Name)
	}

	r.Scripts[build.Script] = string(content)

	for _, patch := range build.Patches {
		if err := checkPatchPath(patch); err != nil {
			return errors.Wrap(err, "invalid recipe %s", r.Name)
		}

		content, err := fs.ReadFile(fsys, patch)
		if err != nil {
			return errors.Wrap(err, "invalid recipe %s: could not read patch of source.build", r.Name)
		}

		r.Patches[patch] = string(content)
	}

	return r.checkUnlistedPatches(fsys)
}

// checkUnlistedPatches refuses a file in build/patches/ that the recipe does
// not list. It would be shipped and never applied, where a user's patch
// directory applies every file in it.
func (r *Recipe) checkUnlistedPatches(fsys fs.FS) error {
	err := fs.WalkDir(fsys, buildPatchDir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() || slices.Contains(r.Source.Build.Patches, name) {
			return nil
		}

		return errors.New("%s is in %s/ and not in source.build patches: list it, or take it out", name, buildPatchDir)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "invalid recipe %s", r.Name)
	}

	return nil
}

// Decode reads a TOML file of a recipe's directory beside recipe.toml,
// such as upstream.toml, as Parse reads its own: the schema it names first,
// then every key, with unknown keys refused. An error is a *FileError.
func Decode(fsys fs.FS, name string, schema int, target any) error {
	return decode(fsys, name, schema, target)
}

// decode reads one TOML file strictly: a key the target has no field for is
// an error, so a typo in a recipe is caught and not silently ignored.
//
// The schema number is read on its own first. A file of a newer schema has
// keys this brrito does not know, and it is refused for its schema and not for
// the first of those keys.
func decode(fsys fs.FS, name string, schema int, target any) error {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return &FileError{File: name, Err: errors.Wrap(err, "could not read %s", name)}
	}

	var header struct {
		Schema int `toml:"schema"`
	}
	if err := toml.Unmarshal(data, &header); err != nil {
		return parseError(name, err)
	}

	if header.Schema != schema {
		return &FileError{File: name, Err: errors.New("%s has schema %d, and this brrito reads %d", name, header.Schema, schema)}
	}

	decoder := toml.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(target); err != nil {
		return parseError(name, err)
	}

	return nil
}

// FileError is an error in one file of a recipe, at the line the TOML
// decoder found it on when it gave one. Its message is the error's own, so
// a caller that has no use for the file and line prints what it did before.
type FileError struct {
	// File is the path in the recipe, such as recipe.toml.
	File string
	// Line counts from 1, and is 0 when the error is about no one line.
	Line int
	Err  error
}

func (e *FileError) Error() string {
	return e.Err.Error()
}

func (e *FileError) Unwrap() error {
	return e.Err
}

func parseError(name string, err error) error {
	// Both error types render the offending lines with a marker, which
	// tells a recipe author more than the one-line message does.
	if strict, ok := errors.AsType[*toml.StrictMissingError](err); ok {
		line := 0
		if len(strict.Errors) > 0 {
			line, _ = strict.Errors[0].Position()
		}

		return &FileError{File: name, Line: line, Err: errors.New("could not parse %s: unknown key\n%s", name, strict.String())}
	}

	if syntax, ok := errors.AsType[*toml.DecodeError](err); ok {
		line, _ := syntax.Position()

		return &FileError{File: name, Line: line, Err: errors.New("could not parse %s\n%s", name, syntax.String())}
	}

	return &FileError{File: name, Err: errors.Wrap(err, "could not parse %s", name)}
}
