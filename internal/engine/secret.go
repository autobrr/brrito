package engine

import (
	"io/fs"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/secret"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

// SecretEnvPrefix starts the name of the environment variable that gives a
// secret, as BRRITO_SECRET_WEBUI_PASSWORD gives webui_password.
const SecretEnvPrefix = "BRRITO_SECRET_"

// secretsPerm keeps the secrets file to root, who owns it.
const secretsPerm resource.Perm = 0o600

// SecretEnv is the environment variable that gives a secret.
func SecretEnv(name string) string {
	return SecretEnvPrefix + strings.ToUpper(name)
}

// resolveSecrets picks the value of each secret the recipe declares: what
// the instance keeps, or else what the request gives, or else a new one. It
// puts the form each template gets into the values.
//
// A secret the instance keeps does not change, and a request that gives
// another value is refused. A seeded config may hold a hash of the value,
// and a new value would never reach the app.
//
// For the same reason a secret the recipe no longer declares, such as one it
// renamed, stays with the instance. No template gets it, and brrito secret
// still prints it. The file is the one copy of a value whose hash a config
// may still hold.
func (e *Engine) resolveSecrets(i *instance, req Request) error {
	for _, name := range slices.Sorted(maps.Keys(req.Secrets)) {
		if _, ok := i.recipe.Secrets[name]; !ok {
			return errors.Invalid("recipe %s has no secret '%s'", i.recipe.Name, name)
		}
	}

	kept, err := e.keptSecrets(i.key, i.recorded)
	if err != nil {
		return err
	}

	i.secrets = make(map[string]secret.Secret, len(kept)+len(i.recipe.Secrets))
	maps.Copy(i.secrets, kept)

	for _, name := range slices.Sorted(maps.Keys(i.recipe.Secrets)) {
		// The environment can be set for more than one app, so its value
		// gives a secret the instance has yet to make, and never fails one
		// it keeps.
		given, isGiven := req.Secrets[name]
		if _, isKept := kept[name]; !isGiven && !isKept {
			given, isGiven = req.SecretEnv[name]
		}

		s, err := i.resolveSecret(name, kept, given, isGiven)
		if err != nil {
			return err
		}

		i.secrets[name] = s
		i.values[recipe.VarSecret(name)] = s.Rendered()
	}

	return nil
}

// keptSecrets reads the secrets an instance keeps: from its install, or from
// one that a remove without a purge left. It returns nil when there are none.
//
// State that holds the file while it is gone is an error, since a config
// seeded with one of the secrets may still be there, and a new one would not
// open it. The exception is an apply that a kill cut off, which records the
// file before it writes it.
func (e *Engine) keptSecrets(key state.Key, recorded *state.Instance) (map[string]secret.Secret, error) {
	path := e.state.SecretsPath(key)

	data, err := e.host.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.Wrap(err, "could not read secrets of instance: %s", key)
		}

		if !recordsFile(recorded, path) {
			return nil, nil //nolint:nilnil // No file holds no secrets, and a nil map reads as empty.
		}

		cutOff, err := e.cutOff(key)
		if err != nil {
			return nil, err
		}

		if !cutOff {
			return nil, errors.New("instance %s lost its secrets file %s: put it back, or remove the instance with --purge and install it again", key, path)
		}

		return nil, nil //nolint:nilnil // The apply was cut off before it wrote any.
	}

	kept, err := secret.Decode(data)
	if err != nil {
		return nil, errors.Wrap(err, "could not read secrets of instance %s from %s", key, path)
	}

	return kept, nil
}

// recordsFile reports whether state holds a file at path for the instance.
func recordsFile(recorded *state.Instance, path string) bool {
	if recorded == nil {
		return false
	}

	return slices.ContainsFunc(recorded.Resources, func(r state.Resource) bool {
		return r.Kind == resource.KindFile && r.ID == path
	})
}

// resolveSecret picks the value of one secret. The form the instance keeps
// is reused while it still fits, so the hash and its salt stay as they are.
func (i *instance) resolveSecret(name string, kept map[string]secret.Secret, given string, isGiven bool) (secret.Secret, error) {
	form := i.recipe.Secrets[name].Form
	have, isKept := kept[name]

	// The value is a secret, so no error says what it is.
	if isGiven {
		if err := checkSecret(given); err != nil {
			return secret.Secret{}, errors.MarkInvalid(errors.Wrap(err, "invalid value for secret '%s'", name))
		}
	}

	value := given

	switch {
	case isKept && isGiven && given != have.Value:
		if i.recorded == nil {
			return secret.Secret{}, errors.Invalid("instance %s keeps secret '%s' from an install that was removed without --purge, and brrito does not change a secret: install without a value for it", i.key, name)
		}

		return secret.Secret{}, errors.Invalid("instance %s has secret '%s' already, and brrito does not change a secret: install without a value for it", i.key, name)
	case isKept:
		if err := checkSecret(have.Value); err != nil {
			return secret.Secret{}, errors.Wrap(err, "could not use secret '%s' that instance %s keeps", name, i.key)
		}

		value = have.Value
	case !isGiven:
		value = i.recipe.Secrets[name].Generate()
	}

	if isKept && have.Form == form && have.Valid() {
		return have, nil
	}

	return i.newSecret(name, form, value, isKept && have.Form != form)
}

// newSecret puts a value into the form the recipe asks for. moved says the
// instance keeps the value in another form.
func (i *instance) newSecret(name string, form secret.Form, value string, moved bool) (secret.Secret, error) {
	s, err := secret.New(form, value)
	if err == nil {
		return s, nil
	}

	// A kept value can fail a form the recipe moved it to, such as one
	// generated longer than bcrypt takes. Only a purge gives it a new one.
	if moved {
		return secret.Secret{}, errors.Wrap(err, "could not use secret '%s' that instance %s keeps in the form %s its recipe now asks for", name, i.key, form)
	}

	return secret.Secret{}, errors.Wrap(err, "could not use secret '%s'", name)
}

// checkSecret holds a value to what a template can take and a terminal can
// print. A hook's trace prints a character bash cannot print, such as a line
// separator, as an octal escape, which the redaction of hook output does not
// look for. So a secret takes printable characters and spaces only.
func checkSecret(value string) error {
	if value == "" {
		return errors.New("value is empty")
	}

	if err := recipe.CheckValue(value); err != nil {
		return err //nolint:wrapcheck // The caller names the secret.
	}

	if i := strings.IndexFunc(value, func(r rune) bool { return !unicode.IsGraphic(r) }); i >= 0 {
		return errors.New("value has a character that does not print, such as a line separator, at byte %d", i)
	}

	return nil
}

// secretsFile is the resource that keeps the instance's secrets. Root owns
// it, so its owner is root's.
func (e *Engine) secretsFile(i *instance) (*resource.File, error) {
	data, err := secret.Encode(i.secrets)
	if err != nil {
		return nil, errors.Wrap(err, "could not keep secrets of instance: %s", i.key)
	}

	return resource.NewFile(e.host, e.state.SecretsPath(i.key), data, resource.ModeKeep, secretsPerm, resource.Owner{}), nil
}

// Secrets returns the value of each secret an instance keeps, by name. The
// map is empty and not nil for an instance that keeps none, so it reads as
// an empty object in JSON.
func (e *Engine) Secrets(key state.Key) (map[string]string, error) {
	instance, err := e.state.FindByKey(key)
	if err != nil {
		return nil, errors.Wrap(err, "could not read instance: %s", key)
	}

	kept, err := e.keptSecrets(key, instance)
	if err != nil {
		return nil, err
	}

	values := make(map[string]string, len(kept))
	for name, s := range kept {
		values[name] = s.Value
	}

	return values, nil
}

// secretValues are the instance's secrets in each form a template gets them,
// which a hook's error leaves out.
func (i *instance) secretValues() []string {
	values := make([]string, 0, 2*len(i.secrets))

	for _, s := range i.secrets {
		values = append(values, s.Value)

		if rendered := s.Rendered(); rendered != s.Value {
			values = append(values, rendered)
		}
	}

	return values
}
