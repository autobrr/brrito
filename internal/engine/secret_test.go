package engine

import (
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/secret"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	keeperUnit    = "brrito-keeper.service"
	keeperConfig  = testHome + "/.config/keeper"
	keeperSecrets = testStateDir + "/secrets/ze0s/keeper.json"
)

var (
	keeperKey     = state.Key{Owner: "ze0s", Name: "keeper"}
	keeperRequest = Request{Recipe: "keeper", Owner: "ze0s"}
)

// keeperRecipe has two secrets. The seeded config holds both, as
// qBittorrent's does, and the managed file one. They are plain, since a hash
// costs each apply a key derivation, and most tests are not about the form.
const keeperRecipe = `
schema      = 1
name        = "keeper"
description = "An app with a password and a token"

[secrets.password]
description = "Password of the web UI"

[secrets.token]

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["keeper"]

[[dir]]
path = "{{config_dir}}"
perm = "0700"

[[file]]
path     = "{{config_dir}}/keeper.conf"
template = "templates/keeper.conf"
format   = "qt-ini"
mode     = "seed"
perm     = "0600"

[[file]]
path     = "{{config_dir}}/htpasswd.toml"
template = "templates/htpasswd.toml"
mode     = "managed"
perm     = "0600"

[service]
exec = "{{bin}}/keeper --config={{config_dir}}"
`

const (
	keeperConf     = "[Preferences]\nWebUI\\Password_PBKDF2=\"@ByteArray({{secrets.password}})\"\ntoken=\"{{secrets.token}}\"\n"
	keeperHtpasswd = "user = \"{{owner}}:{{secrets.password}}\"\n"
)

// hashedKeeper is the keeper recipe with a secret of each form: the password
// as qBittorrent hashes it, and a bcrypt one that the managed file holds.
func hashedKeeper(t *testing.T) *catalog.Catalog {
	t.Helper()

	r := strings.NewReplacer(
		"description = \"Password of the web UI\"\n", "description = \"Password of the web UI\"\nform        = \"qbittorrent-pbkdf2\"\n",
		"[secrets.token]\n", "[secrets.token]\n\n[secrets.basic]\nform = \"bcrypt\"\n",
	).Replace(keeperRecipe)

	return keeperCatalog(t, r, keeperConf, "user = \"{{owner}}:{{secrets.basic}}\"\n")
}

// keeperCatalog holds the keeper recipe, with recipe.toml and the templates
// as given.
func keeperCatalog(t *testing.T, recipeTOML, conf, htpasswd string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"keeper/recipe.toml":             {Data: []byte(recipeTOML)},
		"keeper/versions.lock":           {Data: []byte(demoLock)},
		"keeper/templates/keeper.conf":   {Data: []byte(conf)},
		"keeper/templates/htpasswd.toml": {Data: []byte(htpasswd)},
	})
	require.NoError(t, err)

	return c
}

func newKeeperEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	e.recipes = keeperCatalog(t, keeperRecipe, keeperConf, keeperHtpasswd)

	return e, f, repo
}

// readSecrets reads the secrets file of the keeper instance.
func readSecrets(t *testing.T, f *host.Fake) map[string]secret.Secret {
	t.Helper()

	data, err := f.ReadFile(keeperSecrets)
	require.NoError(t, err)

	secrets, err := secret.Decode(data)
	require.NoError(t, err)

	return secrets
}

func readFile(t *testing.T, f *host.Fake, name string) string {
	t.Helper()

	data, err := f.ReadFile(name)
	require.NoError(t, err)

	return string(data)
}

func TestInstall_Secrets(t *testing.T) {
	e, f, repo := newKeeperEngine(t)
	e.recipes = hashedKeeper(t)

	events := listen(e)

	plan, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	assert.Equal(t, []string{"basic", "password", "token"}, plan.Secrets)

	// The secrets come first, so a remove takes them last.
	assert.Equal(t, "create file "+keeperSecrets, summary(plan)[0])

	// Root alone reads them.
	info, err := f.Stat(keeperSecrets)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode.Perm())
	assert.Equal(t, [2]int{0, 0}, [2]int{info.UID, info.GID})

	secrets := readSecrets(t, f)
	require.Len(t, secrets, 3)

	// Each hash fits its value, or the apply below would make a new one.
	for name, s := range secrets {
		assert.Len(t, s.Value, 26, name)
	}

	assert.NotEqual(t, secrets["password"].Value, secrets["token"].Value)

	assert.Equal(t, secret.FormQBittorrentPBKDF2, secrets["password"].Form)
	assert.Equal(t, secret.FormPlain, secrets["token"].Form)
	assert.Equal(t, secret.FormBcrypt, secrets["basic"].Form)

	// The config gets each in the form the recipe names.
	assert.Equal(t, "[Preferences]\nWebUI\\Password_PBKDF2=\"@ByteArray("+secrets["password"].Derived+")\"\ntoken=\""+secrets["token"].Value+"\"\n",
		readFile(t, f, keeperConfig+"/keeper.conf"))
	assert.Equal(t, "user = \"ze0s:"+secrets["basic"].Derived+"\"\n", readFile(t, f, keeperConfig+"/htpasswd.toml"))

	// No value reaches state, the events or the plan.
	stateFile := readFile(t, f, testStateDir+"/instances/ze0s/keeper/state.json")
	for name, s := range secrets {
		assert.NotContains(t, stateFile, s.Value, name)
		assert.NotContains(t, strings.Join(*events, "\n"), s.Value, name)
		assert.NotContains(t, strings.Join(summary(plan), "\n"), s.Value, name)
	}

	got, err := e.Secrets(keeperKey)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"basic":    secrets["basic"].Value,
		"password": secrets["password"].Value,
		"token":    secrets["token"].Value,
	}, got)

	// The hashes keep their salts, so nothing changes on the next apply.
	before := picture(t, f, testHome, testStateDir)

	plan, err = e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "%v", summary(plan))
	assert.Equal(t, before, picture(t, f, testHome, testStateDir))

	assert.Contains(t, recordedOf(t, repo, keeperKey), "file "+keeperSecrets)
}

func TestInstall_Secrets_Given(t *testing.T) {
	tests := []struct {
		name string
		req  Request
		// hashed picks the keeper with a secret of each form.
		hashed  bool
		want    map[string]string
		wantErr string
	}{
		{
			// A plain secret reaches the config escaped, as an input does.
			name: "file",
			req:  Request{Secrets: map[string]string{"token": `a "b" \c`}},
			want: map[string]string{"token": `a "b" \c`},
		},
		{
			name: "env",
			req:  Request{SecretEnv: map[string]string{"token": "from-env", "password": "pw"}},
			want: map[string]string{"token": "from-env", "password": "pw"},
		},
		{
			name: "file_over_env",
			req: Request{
				Secrets:   map[string]string{"token": "from-file"},
				SecretEnv: map[string]string{"token": "from-env"},
			},
			want: map[string]string{"token": "from-file"},
		},
		{
			// The environment can be set for other apps too.
			name: "env_for_another_app",
			req:  Request{SecretEnv: map[string]string{"api_key": "x"}},
		},
		{
			name:    "unknown",
			req:     Request{Secrets: map[string]string{"api_key": "x"}},
			wantErr: "recipe keeper has no secret 'api_key'",
		},
		{
			name:    "empty",
			req:     Request{SecretEnv: map[string]string{"token": ""}},
			wantErr: "invalid value for secret 'token': value is empty",
		},
		{
			name:    "control_character",
			req:     Request{Secrets: map[string]string{"password": "hunter2\n"}},
			wantErr: "invalid value for secret 'password': value has a control character, such as a line break or a tab, at byte 7",
		},
		{
			// A hook's trace would print it as an octal escape.
			name:    "line_separator",
			req:     Request{Secrets: map[string]string{"password": "hunter\u20282"}},
			wantErr: "invalid value for secret 'password': value has a character that does not print, such as a line separator, at byte 6",
		},
		{
			name: "spaces_and_non_ascii",
			req:  Request{Secrets: map[string]string{"password": "hä ll\u00a0ö 🔑"}},
			want: map[string]string{"password": "hä ll\u00a0ö 🔑"},
		},
		{
			name:    "too_long_for_bcrypt",
			req:     Request{Secrets: map[string]string{"basic": strings.Repeat("x", 73)}},
			hashed:  true,
			wantErr: "could not use secret 'basic': a bcrypt hash takes at most 72 bytes of a value, and this one has 73",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newKeeperEngine(t)
			if tt.hashed {
				e.recipes = hashedKeeper(t)
			}

			req := tt.req
			req.Recipe, req.Owner = keeperRequest.Recipe, keeperRequest.Owner

			_, err := e.Install(t.Context(), req)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)

				_, err = repo.FindByKey(keeperKey)
				require.ErrorIs(t, err, state.ErrNotFound)

				_, err = f.Stat(keeperSecrets)
				require.ErrorIs(t, err, fs.ErrNotExist)

				return
			}

			require.NoError(t, err)

			secrets := readSecrets(t, f)
			for name, want := range tt.want {
				assert.Equal(t, want, secrets[name].Value, name)
				assert.True(t, secrets[name].Valid(), name)
			}

			if want, ok := tt.want["token"]; ok {
				assert.Contains(t, readFile(t, f, keeperConfig+"/keeper.conf"), `token="`+strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(want)+`"`)
			}
		})
	}
}

// An instance keeps its secrets, through a reinstall and a remove that does
// not purge. Its seeded config holds their hashes and would not take others.
func TestInstall_Secrets_Kept(t *testing.T) {
	e, f, _ := newKeeperEngine(t)

	given := Request{Recipe: "keeper", Owner: "ze0s", Secrets: map[string]string{"token": "first"}}

	_, err := e.Install(t.Context(), given)
	require.NoError(t, err)

	secrets := readSecrets(t, f)

	// The value it has can be given again, as a rerun of the same command does.
	plan, err := e.Install(t.Context(), given)
	require.NoError(t, err)
	assert.False(t, plan.Changes())

	other := Request{Recipe: "keeper", Owner: "ze0s", Secrets: map[string]string{"token": "second"}}

	_, err = e.Install(t.Context(), other)
	require.EqualError(t, err, "instance ze0s/keeper has secret 'token' already, and brrito does not change a secret: install without a value for it")

	events := listen(e)

	require.NoError(t, e.Remove(t.Context(), keeperKey, false))

	assert.Equal(t, []string{"step keep file " + keeperSecrets, "step_done keep file " + keeperSecrets}, (*events)[len(*events)-2:])
	assert.Equal(t, secrets, readSecrets(t, f))

	_, err = e.Install(t.Context(), other)
	require.EqualError(t, err, "instance ze0s/keeper keeps secret 'token' from an install that was removed without --purge, and brrito does not change a secret: install without a value for it")

	// The environment can be set for another app, and gives no secret the
	// instance keeps. A dry run is enough to see the plan take it.
	plan, err = e.Plan(t.Context(), Request{Recipe: "keeper", Owner: "ze0s", SecretEnv: map[string]string{"token": "second"}})
	require.NoError(t, err)
	assert.Equal(t, "none file "+keeperSecrets, summary(plan)[0])

	// A reinstall finds them, and the config that stayed with them.
	config := readFile(t, f, keeperConfig+"/keeper.conf")

	plan, err = e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.Equal(t, "none file "+keeperSecrets, summary(plan)[0])
	assert.Equal(t, secrets, readSecrets(t, f))
	assert.Equal(t, config, readFile(t, f, keeperConfig+"/keeper.conf"))

	require.NoError(t, e.Remove(t.Context(), keeperKey, true))
	assert.Equal(t, map[string]string{
		testStateDir:                "dir 0755 0:0",
		testStateDir + "/instances": "dir 0755 0:0",
		testStateDir + "/lock":      "file 0600 0:0 ",
		testStateDir + "/secrets":   "dir 0755 0:0",
	}, picture(t, f, testStateDir))
}

func TestInstall_Secrets_Length(t *testing.T) {
	e, f, _ := newKeeperEngine(t)

	longer := strings.Replace(keeperRecipe, "[secrets.token]\n", "[secrets.token]\nlength = 64\n", 1)
	e.recipes = keeperCatalog(t, longer, keeperConf, keeperHtpasswd)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	// A secret takes the length its recipe names, and one that names none
	// the default.
	secrets := readSecrets(t, f)
	assert.Regexp(t, `^[A-Z2-7]{64}$`, secrets["token"].Value)
	assert.Regexp(t, `^[A-Z2-7]{26}$`, secrets["password"].Value)

	// A value the user gives is not held to the length.
	other := state.Key{Owner: "ze0s", Name: "keeper2"}

	_, err = e.Install(t.Context(), Request{Recipe: "keeper", Owner: "ze0s", Name: other.Name, Secrets: map[string]string{"token": "short"}})
	require.NoError(t, err)

	given, err := e.Secrets(other)
	require.NoError(t, err)
	assert.Equal(t, "short", given["token"])
}

// A recipe that changes the length of a secret leaves the value an instance
// keeps, since brrito does not change a secret.
func TestInstall_Secrets_LengthChanged(t *testing.T) {
	e, f, _ := newKeeperEngine(t)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	before := readSecrets(t, f)
	require.Len(t, before["token"].Value, 26)

	longer := strings.Replace(keeperRecipe, "[secrets.token]\n", "[secrets.token]\nlength = 64\n", 1)
	e.recipes = keeperCatalog(t, longer, keeperConf, keeperHtpasswd)

	plan, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "%v", summary(plan))
	assert.Equal(t, before, readSecrets(t, f))
}

// A value generated longer than bcrypt takes cannot move to that form. The
// error says it is the kept value against the recipe's new form, which only
// a purge gets past.
func TestInstall_Secrets_LengthPastNewForm(t *testing.T) {
	e, f, _ := newKeeperEngine(t)

	e.recipes = keeperCatalog(t, strings.Replace(keeperRecipe, "[secrets.password]\n", "[secrets.password]\nlength = 100\n", 1), keeperConf, keeperHtpasswd)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	before := readSecrets(t, f)
	require.Len(t, before["password"].Value, 100)

	e.recipes = keeperCatalog(t, strings.Replace(keeperRecipe, "[secrets.password]\n", "[secrets.password]\nform = \"bcrypt\"\n", 1), keeperConf, keeperHtpasswd)

	_, err = e.Install(t.Context(), keeperRequest)
	require.EqualError(t, err, "could not use secret 'password' that instance ze0s/keeper keeps in the form bcrypt its recipe now asks for: a bcrypt hash takes at most 72 bytes of a value, and this one has 100")
	assert.Equal(t, before, readSecrets(t, f))
}

func TestInstall_Secrets_Lost(t *testing.T) {
	e, f, _ := newKeeperEngine(t)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	require.NoError(t, f.Remove(keeperSecrets))

	const wantErr = "instance ze0s/keeper lost its secrets file " + keeperSecrets + ": put it back, or remove the instance with --purge and install it again"

	_, err = e.Install(t.Context(), keeperRequest)
	require.EqualError(t, err, wantErr)

	_, err = e.Doctor(t.Context(), keeperKey)
	require.EqualError(t, err, wantErr)

	_, err = e.Secrets(keeperKey)
	require.EqualError(t, err, wantErr)

	// The way out the error names.
	require.NoError(t, e.Remove(t.Context(), keeperKey, true))

	_, err = e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
}

// An apply records a file before it writes it. One killed in between leaves
// state with a secrets file that never was, and the next apply makes it.
func TestInstall_Secrets_KilledBeforeWrite(t *testing.T) {
	e, f, repo := newKeeperEngine(t)
	e.host = &killedBefore{Fake: f, path: keeperSecrets}

	assert.PanicsWithValue(t, "killed", func() {
		_, _ = e.Install(t.Context(), keeperRequest)
	})

	assert.Equal(t, []string{"file " + keeperSecrets}, recordedOf(t, repo, keeperKey))

	e, _, _ = withEngine(t, f)
	e.recipes = keeperCatalog(t, keeperRecipe, keeperConf, keeperHtpasswd)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	for name, s := range readSecrets(t, f) {
		assert.True(t, s.Valid(), name)
	}
}

// killedBefore is a machine on which brrito dies right before it writes one
// file.
type killedBefore struct {
	*host.Fake

	path string
}

func (h *killedBefore) WriteFile(name string, data []byte, perm fs.FileMode) error {
	if name == h.path {
		panic("killed")
	}

	return h.Fake.WriteFile(name, data, perm)
}

func TestInstall_Secrets_RolledBack(t *testing.T) {
	e, f, repo := newKeeperEngine(t)
	f.FailUnit(keeperUnit)

	_, err := e.Install(t.Context(), keeperRequest)
	require.ErrorContains(t, err, "could not apply unit: "+keeperUnit)

	// The secrets go with the rest, and the directories made for them.
	assert.Equal(t, noInstances(), picture(t, f, testStateDir))

	_, err = repo.FindByKey(keeperKey)
	require.ErrorIs(t, err, state.ErrNotFound)
}

// A value someone wrote into the file is held to what a given one is.
func TestInstall_Secrets_KeptInvalid(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{
			name:    "control_character",
			value:   "a\nb",
			wantErr: "could not use secret 'token' that instance ze0s/keeper keeps: value has a control character, such as a line break or a tab, at byte 1",
		},
		{
			name:    "empty",
			wantErr: "could not use secret 'token' that instance ze0s/keeper keeps: value is empty",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newKeeperEngine(t)

			_, err := e.Install(t.Context(), keeperRequest)
			require.NoError(t, err)

			secrets := readSecrets(t, f)
			secrets["token"] = secret.Secret{Value: tt.value, Form: secret.FormPlain}

			data, err := secret.Encode(secrets)
			require.NoError(t, err)
			require.NoError(t, f.WriteFile(keeperSecrets, data, 0o600))

			_, err = e.Install(t.Context(), keeperRequest)
			require.EqualError(t, err, tt.wantErr)
		})
	}
}

// A secret whose recipe now names another form gets that form of the value
// it has. One whose hash no longer fits its value, as after an edit of the
// file, gets a new hash.
func TestInstall_Secrets_Derived(t *testing.T) {
	e, f, _ := newKeeperEngine(t)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	value := readSecrets(t, f)["password"].Value

	e.recipes = keeperCatalog(t, strings.Replace(keeperRecipe, "[secrets.password]\n", "[secrets.password]\nform = \"qbittorrent-pbkdf2\"\n", 1), keeperConf, keeperHtpasswd)

	plan, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	password := readSecrets(t, f)["password"]
	assert.Equal(t, value, password.Value)
	assert.Equal(t, secret.FormQBittorrentPBKDF2, password.Form)
	assert.True(t, password.Valid())
	assert.Equal(t, "user = \"ze0s:"+password.Derived+"\"\n", readFile(t, f, keeperConfig+"/htpasswd.toml"))

	// The seeded config keeps the form it was seeded with.
	assert.Equal(t, []string{
		"update file " + keeperSecrets,
		"none package ca-certificates",
		"none artifact " + testStateDir + "/instances/ze0s/keeper/current",
		"none dir " + keeperConfig,
		"none file " + keeperConfig + "/keeper.conf",
		"update file " + keeperConfig + "/htpasswd.toml",
		"none unit " + keeperUnit,
	}, summary(plan))

	secrets := readSecrets(t, f)
	password.Value = "edited"
	secrets["password"] = password

	data, err := secret.Encode(secrets)
	require.NoError(t, err)
	require.NoError(t, f.WriteFile(keeperSecrets, data, 0o600))

	_, err = e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	edited := readSecrets(t, f)["password"]
	assert.Equal(t, "edited", edited.Value)
	assert.True(t, edited.Valid())
	assert.NotEqual(t, password.Derived, edited.Derived)
	assert.Equal(t, "user = \"ze0s:"+edited.Derived+"\"\n", readFile(t, f, keeperConfig+"/htpasswd.toml"))
}

// A secret the recipe renames keeps its value under the old name, since the
// seeded config still holds it, and the new name gets a value of its own.
func TestInstall_Secrets_Renamed(t *testing.T) {
	e, f, _ := newKeeperEngine(t)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	secrets := readSecrets(t, f)

	renamed := strings.Replace(keeperRecipe, "[secrets.token]\n", "[secrets.api_token]\n", 1)
	e.recipes = keeperCatalog(t, renamed, strings.Replace(keeperConf, "secrets.token", "secrets.api_token", 1), keeperHtpasswd)

	plan, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.Equal(t, []string{"api_token", "password", "token"}, plan.Secrets)

	got := readSecrets(t, f)
	assert.Equal(t, secrets["password"], got["password"])
	assert.Equal(t, secrets["token"], got["token"])
	assert.NotEqual(t, secrets["token"].Value, got["api_token"].Value)
	assert.Contains(t, readFile(t, f, keeperConfig+"/keeper.conf"), secrets["token"].Value)

	values, err := e.Secrets(keeperKey)
	require.NoError(t, err)
	assert.Equal(t, secrets["token"].Value, values["token"])
}

// A recipe that drops all its secrets leaves them with the instance, as it
// leaves a seeded config: what the config holds may have been made from
// them. A purge takes them with the rest.
func TestInstall_Secrets_Dropped(t *testing.T) {
	e, f, repo := newKeeperEngine(t)

	_, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)

	secrets := readSecrets(t, f)

	without := strings.Replace(keeperRecipe, `[secrets.password]
description = "Password of the web UI"

[secrets.token]
`, "", 1)
	e.recipes = keeperCatalog(t, without, "[Preferences]\n", "user = \"{{owner}}\"\n")

	plan, err := e.Install(t.Context(), keeperRequest)
	require.NoError(t, err)
	assert.Equal(t, []string{"password", "token"}, plan.Secrets)
	assert.Contains(t, summary(plan), "none file "+keeperSecrets)

	assert.Equal(t, secrets, readSecrets(t, f))
	assert.Contains(t, recordedOf(t, repo, keeperKey), "file "+keeperSecrets)

	got, err := e.Secrets(keeperKey)
	require.NoError(t, err)
	assert.Len(t, got, 2)

	require.NoError(t, e.Remove(t.Context(), keeperKey, true))

	_, err = f.ReadFile(keeperSecrets)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestSecrets(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	// An instance whose recipe has no secrets keeps none.
	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	got, err := e.Secrets(demoKey)
	require.NoError(t, err)
	assert.Empty(t, got)

	_, err = e.Secrets(keeperKey)
	require.ErrorIs(t, err, state.ErrNotFound)

	// A file brrito cannot read says so, and not what it holds.
	const path = testStateDir + "/secrets/ze0s/demo.json"

	require.NoError(t, f.MkdirAll(testStateDir+"/secrets/ze0s", 0o755))

	for content, want := range map[string]string{
		`{"schema": 1, "secrets": {"x": {"value": "hunter2"`:                   "not a JSON object with a schema",
		`{"schema": 1, "secrets": {"x": {"value": "hunter2", "form": 7}}}`:     "the file is not as brrito writes it",
		`{"schema": 1, "secrets": {"x": {"value": "hunter2", "form": "md5"}}}`: "could not read secret 'x': unknown form 'md5': must be plain, qbittorrent-pbkdf2, bcrypt or deluge-sha1",
		`{"schema": 2, "secrets": {"x": {"value": "hunter2"}}}`:                "could not read secrets: schema 2 is newer than this brrito, which reads up to 1",
		`{"secrets": {"x": {"value": "hunter2"}}}`:                             "could not read secrets: no schema version",
	} {
		require.NoError(t, f.WriteFile(path, []byte(content), 0o600))

		_, err = e.Secrets(demoKey)
		require.ErrorContains(t, err, "could not read secrets of instance ze0s/demo from "+path+": ")
		require.ErrorContains(t, err, want)
		assert.NotContains(t, err.Error(), "hunter2")
	}

	require.NoError(t, f.Remove(testStateDir+"/secrets/ze0s/demo.json"))
	require.NoError(t, f.Mkdir(testStateDir+"/secrets/ze0s/demo.json", 0o755))

	_, err = e.Secrets(demoKey)
	require.ErrorIs(t, err, syscall.EISDIR)
}
