// Package recipe reads and checks recipes. A recipe is data: it declares what
// an app needs, and the engine decides how that becomes files, units and
// ports on a machine.
package recipe

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/bale/pkg/errors"
)

// SchemaVersion is the recipe format this bale reads.
const SchemaVersion = 1

var (
	// A recipe's name is also the default name of its instances, so it
	// follows the rule for instance names.
	rxpRecipeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	rxpInputName  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Recipe is one app as recipe.toml declares it, with its lock file and its
// templates loaded.
type Recipe struct {
	Schema      int              `toml:"schema"`
	Name        string           `toml:"name"`
	Description string           `toml:"description"`
	Homepage    string           `toml:"homepage"`
	Inputs      map[string]Input `toml:"inputs"`
	Source      Source           `toml:"source"`
	Dirs        []Dir            `toml:"dir"`
	Files       []File           `toml:"file"`
	Service     *Service         `toml:"service"`
	Health      *Health          `toml:"health"`

	// Lock is the recipe's versions.lock.
	Lock *Lock `toml:"-"`
	// Templates holds the content of every template a file refers to, by the
	// path the recipe gives.
	Templates map[string]string `toml:"-"`
}

type InputType string

const (
	InputTypeString InputType = "string"
	InputTypePort   InputType = "port"
)

func (t InputType) String() string {
	return string(t)
}

// Input is a value the user can set at install.
type Input struct {
	Type        InputType `toml:"type"`
	Description string    `toml:"description"`
	// Default is what the input is when the user does not set it. An input
	// without one is required, except a port: the engine picks a free one.
	// For a port the default is a preference, and the engine takes the next
	// free port when it is taken.
	Default any `toml:"default"`
}

// DefaultString returns the default as the engine stores every input, and
// whether the input has one.
func (i Input) DefaultString() (string, bool) {
	switch v := i.Default.(type) {
	case string:
		return v, true
	case int64:
		return strconv.FormatInt(v, 10), true
	default:
		return "", false
	}
}

// Source lists the ways to obtain the app and names the one used by default.
type Source struct {
	Default  string    `toml:"default"`
	Prebuilt *Prebuilt `toml:"prebuilt"`
}

// Prebuilt is a ready-made download per architecture, pinned in the lock file.
type Prebuilt struct {
	// Bins are the executables inside the download, as paths relative to its
	// root. They are what {{bin}} holds.
	Bins []string `toml:"bins"`
}

type Dir struct {
	Path string `toml:"path"`
	Perm Perm   `toml:"perm"`
}

type FileMode string

const (
	// FileModeSeed writes the file once and then leaves it to the app.
	FileModeSeed FileMode = "seed"
	// FileModeManaged keeps the engine as owner: drift is reported and repaired.
	FileModeManaged FileMode = "managed"
)

func (m FileMode) String() string {
	return string(m)
}

type File struct {
	Path string `toml:"path"`
	// Template is the path of the file's template inside the recipe.
	Template string   `toml:"template"`
	Mode     FileMode `toml:"mode"`
	Perm     Perm     `toml:"perm"`
}

type Service struct {
	// Exec is the command line that starts the app in the foreground.
	Exec string `toml:"exec"`
}

// Health is how the engine knows the app is up after it started the service.
type Health struct {
	// HTTP is the path of an endpoint that answers 2xx once the app is ready.
	HTTP string `toml:"http"`
	// Port is the port the endpoint is on, usually an input.
	Port string `toml:"port"`
}

// Perm is a file permission, written in a recipe as an octal string such as "0640".
type Perm fs.FileMode

func (p *Perm) UnmarshalText(text []byte) error {
	value, err := strconv.ParseUint(string(text), 8, 32)
	if err != nil || value > 0o777 || len(text) != 4 || text[0] != '0' {
		return errors.New("invalid permission '%s': must be four octal digits such as 0640", text)
	}

	*p = Perm(value)

	return nil
}

// Or returns the permission, or fallback when the recipe set none.
func (p Perm) Or(fallback fs.FileMode) fs.FileMode {
	if p == 0 {
		return fallback
	}

	return fs.FileMode(p)
}

// Variables returns every variable the recipe may use: the engine's own and
// one per input.
func (r *Recipe) Variables() []string {
	names := slices.Clone(engineVariables)

	inputs := make([]string, 0, len(r.Inputs))
	for name := range r.Inputs {
		inputs = append(inputs, prefixInput+name)
	}

	slices.Sort(inputs)

	return append(names, inputs...)
}

func (r *Recipe) validate() error {
	if r.Schema != SchemaVersion {
		return errors.New("schema is %d, and this bale reads %d", r.Schema, SchemaVersion)
	}

	if !rxpRecipeName.MatchString(r.Name) {
		return errors.New("invalid name '%s': must be lowercase letters, digits and hyphens", r.Name)
	}

	if r.Description == "" || strings.ContainsAny(r.Description, "\r\n") {
		return errors.New("description must be one line and not empty")
	}

	checks := []func() error{
		r.validateInputs,
		r.validateSource,
		r.validateDirs,
		r.validateFiles,
		r.validateService,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}

	return nil
}

func (r *Recipe) validateInputs() error {
	for name, input := range r.Inputs {
		if !rxpInputName.MatchString(name) {
			return errors.New("invalid input name '%s': must be lowercase letters, digits and underscores", name)
		}

		if err := input.validate(); err != nil {
			return errors.Wrap(err, "input %s", name)
		}
	}

	return nil
}

func (i Input) validate() error {
	value, ok := i.DefaultString()
	if i.Default != nil && !ok {
		return errors.New("default must be a string or a whole number")
	}

	switch i.Type {
	case InputTypeString:
		if _, isString := i.Default.(string); i.Default != nil && !isString {
			return errors.New("default of a string input must be a string")
		}
	case InputTypePort:
		if !ok {
			return nil
		}

		if port, err := strconv.Atoi(value); err != nil || port < 1 || port > 65535 {
			return errors.New("default '%s' is not a port between 1 and 65535", value)
		}
	default:
		return errors.New("unknown type '%s': must be string or port", i.Type)
	}

	return nil
}

func (r *Recipe) validateSource() error {
	if r.Source.Prebuilt == nil {
		return errors.New("source has no kind: declare [source.prebuilt]")
	}

	// prebuilt is the only kind so far, so it is also the only valid default.
	if r.Source.Default != "prebuilt" {
		return errors.New("source default '%s' is not a kind this recipe declares", r.Source.Default)
	}

	if len(r.Source.Prebuilt.Bins) == 0 {
		return errors.New("source.prebuilt lists no bins")
	}

	for _, bin := range r.Source.Prebuilt.Bins {
		if bin == "" || path.IsAbs(bin) || path.Clean(bin) != bin || strings.HasPrefix(bin, "..") {
			return errors.New("source.prebuilt bin '%s' must be a plain path relative to the download", bin)
		}
	}

	return nil
}

func (r *Recipe) validateDirs() error {
	seen := make(map[string]struct{}, len(r.Dirs))

	for _, dir := range r.Dirs {
		if err := r.validatePath(dir.Path); err != nil {
			return errors.Wrap(err, "dir '%s'", dir.Path)
		}

		if _, ok := seen[dir.Path]; ok {
			return errors.New("dir '%s' is declared twice", dir.Path)
		}

		seen[dir.Path] = struct{}{}
	}

	return nil
}

func (r *Recipe) validateFiles() error {
	seen := make(map[string]struct{}, len(r.Files))

	for _, file := range r.Files {
		if err := r.validatePath(file.Path); err != nil {
			return errors.Wrap(err, "file '%s'", file.Path)
		}

		if _, ok := seen[file.Path]; ok {
			return errors.New("file '%s' is declared twice", file.Path)
		}

		seen[file.Path] = struct{}{}

		if file.Mode != FileModeSeed && file.Mode != FileModeManaged {
			return errors.New("file '%s' has mode '%s': must be seed or managed", file.Path, file.Mode)
		}

		content, ok := r.Templates[file.Template]
		if !ok {
			return errors.New("file '%s' has no template", file.Path)
		}

		if err := r.validateText(content); err != nil {
			return errors.Wrap(err, "template %s", file.Template)
		}
	}

	return nil
}

func (r *Recipe) validateService() error {
	if r.Service == nil {
		if r.Health != nil {
			return errors.New("health needs a service to check")
		}

		return nil
	}

	if strings.TrimSpace(r.Service.Exec) == "" {
		return errors.New("service has no exec")
	}

	if err := r.validateText(r.Service.Exec); err != nil {
		return errors.Wrap(err, "service exec")
	}

	if r.Health == nil {
		return nil
	}

	if !strings.HasPrefix(r.Health.HTTP, "/") {
		return errors.New("health http '%s' must be a path that starts with /", r.Health.HTTP)
	}

	if r.Health.Port == "" {
		return errors.New("health has no port")
	}

	if err := r.validateText(r.Health.Port); err != nil {
		return errors.Wrap(err, "health port")
	}

	return nil
}

// validatePath holds a recipe to the rule that no path is spelled out: each
// one starts at a directory the engine places.
func (r *Recipe) validatePath(text string) error {
	if !strings.HasPrefix(text, "{{"+VarConfigDir+"}}") {
		return errors.New("path must start with {{%s}}", VarConfigDir)
	}

	rest := strings.TrimPrefix(text, "{{"+VarConfigDir+"}}")
	if rest != "" && (!strings.HasPrefix(rest, "/") || path.Clean(rest) != rest || strings.Contains(rest, "/../") || strings.HasSuffix(rest, "/..")) {
		return errors.New("path must be a plain path below {{%s}}", VarConfigDir)
	}

	return r.validateText(text)
}

// validateText checks that text only uses variables this recipe has.
func (r *Recipe) validateText(text string) error {
	names, err := Variables(text)
	if err != nil {
		return err
	}

	known := r.Variables()

	for _, name := range names {
		if !slices.Contains(known, name) {
			return errors.New("unknown variable '%s'", name)
		}
	}

	return nil
}
