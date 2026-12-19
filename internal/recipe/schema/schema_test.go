package schema

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"
	committed "github.com/autobrr/brrito/schema"

	"github.com/pelletier/go-toml/v2"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// moduleRoot is the checkout, from this package's directory.
const moduleRoot = "../../.."

func TestGenerate_Committed(t *testing.T) {
	docs, err := NewSourceDocs(os.DirFS(moduleRoot))
	require.NoError(t, err)

	files, err := Generate(docs)
	require.NoError(t, err)
	require.Len(t, files, 2)

	for _, file := range files {
		data, err := fs.ReadFile(committed.FS, file.Name)
		require.NoError(t, err)

		assert.Equal(t, string(file.Data), string(data), "schema/%s is not what the Go types give: run go generate ./internal/recipe/...", file.Name)
	}
}

// compile reads a committed schema as a validator.
func compile(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()

	data, err := fs.ReadFile(committed.FS, name)
	require.NoError(t, err)

	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)

	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(baseID+name, doc))

	s, err := compiler.Compile(baseID + name)
	require.NoError(t, err)

	return s
}

// validate checks a TOML document against a schema, as an editor would.
func validate(t *testing.T, s *jsonschema.Schema, document string) error {
	t.Helper()

	var value any
	require.NoError(t, toml.Unmarshal([]byte(document), &value))

	// The validator takes JSON's types, so the document goes through JSON
	// as an editor's language server reads it.
	data, err := json.Marshal(value)
	require.NoError(t, err)

	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)

	return s.Validate(instance)
}

func TestSchema_Shipped(t *testing.T) {
	recipeSchema := compile(t, committed.RecipeFile)
	lockSchema := compile(t, committed.LockFile)

	entries, err := fs.ReadDir(recipes.FS, ".")
	require.NoError(t, err)

	var checked int

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		for file, s := range map[string]*jsonschema.Schema{"recipe.toml": recipeSchema, "versions.lock": lockSchema} {
			data, err := fs.ReadFile(recipes.FS, path.Join(entry.Name(), file))
			if errors.Is(err, fs.ErrNotExist) && file == "versions.lock" {
				continue
			}

			require.NoError(t, err)

			assert.NoError(t, validate(t, s, string(data)), "%s/%s", entry.Name(), file)

			checked++
		}
	}

	assert.NotZero(t, checked)
}

// shippedWith returns a shipped recipe with one text of one of its files
// replaced.
func shippedWith(t *testing.T, name, file, old, replacement string) fstest.MapFS {
	t.Helper()

	sub, err := fs.Sub(recipes.FS, name)
	require.NoError(t, err)

	fsys := fstest.MapFS{}

	err = fs.WalkDir(sub, ".", func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		data, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}

		fsys[p] = &fstest.MapFile{Data: data, Mode: 0o644}

		return nil
	})
	require.NoError(t, err)

	data := string(fsys[file].Data)
	require.Contains(t, data, old)

	fsys[file].Data = []byte(strings.Replace(data, old, replacement, 1))

	return fsys
}

// The schema is never stricter than Parse: an editor that underlines a
// recipe lint passes is worse than one that misses a mistake.
func TestSchema_AcceptsWhatParseAccepts(t *testing.T) {
	schemas := map[string]*jsonschema.Schema{
		"recipe.toml":   compile(t, committed.RecipeFile),
		"versions.lock": compile(t, committed.LockFile),
	}

	tests := map[string]struct{ recipe, file, old, new string }{
		// An empty string Parse takes as no key, and fills in or skips.
		"empty download format": {"autobrr", "recipe.toml", "[source.prebuilt]\n", "[source.prebuilt]\nformat = \"\"\n"},
		"empty file format":     {"autobrr", "recipe.toml", `template = "templates/config.toml"`, "template = \"templates/config.toml\"\nformat = \"\""},
		"empty secret form":     {"qbittorrent", "recipe.toml", `form        = "qbittorrent-pbkdf2"`, `form = ""`},
		"empty service unit":    {"autobrr", "recipe.toml", "[service]\n", "[service]\nunit = \"\"\n"},
		"empty source builder":  {"qbittorrent", "versions.lock", "name   = \"qbittorrent\"\n", "name   = \"qbittorrent\"\nbuilder = \"\"\n"},
		"empty source arch":     {"qbittorrent", "versions.lock", "name   = \"qbittorrent\"\n", "name   = \"qbittorrent\"\narch = \"\"\n"},
		// A key that is not required, left out.
		"no homepage": {"autobrr", "recipe.toml", `homepage`, `# homepage`},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			fsys := shippedWith(t, test.recipe, test.file, test.old, test.new)

			_, err := recipe.Parse(fsys)
			require.NoError(t, err)

			assert.NoError(t, validate(t, schemas[test.file], string(fsys[test.file].Data)))
		})
	}
}

const testRecipe = `schema      = 1
name        = "tool"
description = "A tool"

[inputs.port]
type    = "port"
default = 8080

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["tool"]

[[dir]]
path = "{{config_dir}}"
perm = "0700"

[[file]]
path     = "{{config_dir}}/config.toml"
template = "templates/config.toml"
mode     = "seed"

[service]
exec = "{{bin}}/tool --port {{inputs.port}}"

[health]
http    = "/"
port    = "{{inputs.port}}"
timeout = "5m"
`

func TestSchema_Recipe(t *testing.T) {
	s := compile(t, committed.RecipeFile)

	require.NoError(t, validate(t, s, testRecipe))

	// want is what the error says, with the key it is about.
	tests := map[string]struct{ old, new, want string }{
		"misspelt key":          {`description = "A tool"`, `desc = "A tool"`, `additional properties 'desc' not allowed`},
		"no description":        {`description = "A tool"`, ``, `missing property 'description'`},
		"schema as a string":    {`schema      = 1`, `schema = "1"`, `at '/schema': got string, want integer`},
		"another schema":        {`schema      = 1`, `schema = 2`, `at '/schema': value must be 1`},
		"name in capitals":      {`name        = "tool"`, `name = "Tool"`, `at '/name': 'Tool' does not match`},
		"perm as a number":      {`perm = "0700"`, `perm = 700`, `at '/dir/0/perm': got number, want string`},
		"duration in words":     {`timeout = "5m"`, `timeout = "5 minutes"`, `at '/health/timeout': '5 minutes' does not match`},
		"unknown input type":    {`type    = "port"`, `type = "password"`, `at '/inputs/port/type': value must be one of`},
		"default as a bool":     {`default = 8080`, `default = true`, `at '/inputs/port/default': got boolean`},
		"unknown source":        {`default = "prebuilt"`, `default = "zip"`, `at '/source/default': value must be one of`},
		"bins as a string":      {`bins = ["tool"]`, `bins = "tool"`, `at '/source/prebuilt/bins': got string, want array`},
		"path outside":          {`path = "{{config_dir}}"`, `path = "/etc/tool"`, `at '/dir/0/path': '/etc/tool' does not match`},
		"unknown file mode":     {`mode     = "seed"`, `mode = "once"`, `at '/file/0/mode': value must be one of`},
		"unknown key in health": {`http    = "/"`, `url = "/"`, `at '/health': additional properties 'url' not allowed`},
		"unsupported release":   {`[inputs.port]`, "[unsupported]\n\"debian-11\" = \"too old\"\n\n[inputs.port]", `invalid propertyName 'debian-11'`},
		"input name":            {`[inputs.port]`, `[inputs.Port]`, `invalid propertyName 'Port'`},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			require.Contains(t, testRecipe, test.old)

			assert.ErrorContains(t, validate(t, s, strings.Replace(testRecipe, test.old, test.new, 1)), test.want)
		})
	}
}

const testLock = `schema = 1

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/tool-1.0.0-amd64.tar.gz"
sha256 = "1111111111111111111111111111111111111111111111111111111111111111"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "ghcr.io/example/tool:1.0.0"
digest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
`

func TestSchema_Lock(t *testing.T) {
	s := compile(t, committed.LockFile)

	require.NoError(t, validate(t, s, testLock))

	tests := map[string]struct{ old, new, want string }{
		"misspelt key":     {`sha256 = "1111`, `sha = "1111`, `additional properties 'sha' not allowed`},
		"unknown arch":     {`arch   = "amd64"`, `arch = "x86_64"`, `at '/version/0/prebuilt/0/arch': value must be one of`},
		"short hash":       {`sha256 = "1111111111111111111111111111111111111111111111111111111111111111"`, `sha256 = "1111"`, `at '/version/0/prebuilt/0/sha256': '1111' does not match`},
		"arch twice":       {`arch   = ["amd64", "arm64"]`, `arch = ["amd64", "amd64"]`, `at '/version/0/image/0/arch': items at 0 and 1 are equal`},
		"digest no prefix": {`digest = "sha256:`, `digest = "`, `at '/version/0/image/0/digest'`},
		"version in space": {`version = "1.0.0"`, `version = "1.0 beta"`, `at '/version/0/version': '1.0 beta' does not match`},
		"unknown builder":  {"digest = \"sha256:2222222222222222222222222222222222222222222222222222222222222222\"\n", "digest = \"sha256:2222222222222222222222222222222222222222222222222222222222222222\"\n\n[[version.build]]\n\n[[version.build.source]]\nname = \"tool\"\nurl = \"x\"\nsha256 = \"1\"\nbuilder = \"none\"\n", `at '/version/0/build/0/source/0/builder'`},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			require.Contains(t, testLock, test.old)

			assert.ErrorContains(t, validate(t, s, strings.Replace(testLock, test.old, test.new, 1)), test.want)
		})
	}
}

// walk calls fn on every schema of a key in a schema file, with the key's
// path.
func walk(s map[string]any, at string, fn func(at string, s map[string]any)) {
	fn(at, s)

	if properties, ok := s["properties"].(map[string]any); ok {
		for key, property := range properties {
			if p, ok := property.(map[string]any); ok {
				walk(p, at+"."+key, fn)
			}
		}
	}

	for _, inner := range []string{"items", "additionalProperties"} {
		if p, ok := s[inner].(map[string]any); ok {
			walk(p, at+"[]", fn)
		}
	}
}

// anyOf returns the schemas a value may match one of.
func anyOf(s map[string]any) []any {
	list, _ := s["anyOf"].([]any)

	return list
}

func readSchema(t *testing.T, name string) map[string]any {
	t.Helper()

	data, err := fs.ReadFile(committed.FS, name)
	require.NoError(t, err)

	var s map[string]any
	require.NoError(t, json.Unmarshal(data, &s))

	return s
}

// An editor shows the description of a key while it is typed, so a field
// without a doc comment leaves a key unexplained.
func TestSchema_EveryKeyDescribed(t *testing.T) {
	for _, name := range []string{committed.RecipeFile, committed.LockFile} {
		var missing []string

		walk(readSchema(t, name), "", func(at string, s map[string]any) {
			properties, _ := s["properties"].(map[string]any)
			for key, property := range properties {
				if p, _ := property.(map[string]any); p["description"] == nil {
					missing = append(missing, strings.TrimPrefix(at+"."+key, "."))
				}
			}
		})

		slices.Sort(missing)
		assert.Empty(t, missing, "%s: give these fields a doc comment", name)
	}
}

// A JSON Schema pattern is an ECMAScript regular expression, and the
// validator's are Go's. The two agree on what the validator's patterns use,
// and these are the parts of Go's syntax that ECMAScript reads otherwise or
// not at all.
func TestSchema_PatternsAreECMAScript(t *testing.T) {
	goOnly := regexp.MustCompile(`\(\?|\\x\{|\\[AzpPQE]|\[\[:`)

	for _, name := range []string{committed.RecipeFile, committed.LockFile} {
		walk(readSchema(t, name), name, func(at string, s map[string]any) {
			for _, p := range append([]any{s}, anyOf(s)...) {
				if pattern, ok := p.(map[string]any)["pattern"].(string); ok {
					assert.NotRegexp(t, goOnly, pattern, at)
				}
			}

			if names, ok := s["propertyNames"].(map[string]any); ok {
				if pattern, ok := names["pattern"].(string); ok {
					assert.NotRegexp(t, goOnly, pattern, at)
				}
			}
		})
	}
}

type fakeDocs struct{}

func (fakeDocs) Type(reflect.Type) (string, error)          { return "", nil }
func (fakeDocs) Field(reflect.Type, string) (string, error) { return "", nil }

type testTable struct {
	Kept   string            `toml:"kept"`
	Origin string            `toml:"-"`
	Values map[string]string `toml:"values"`
}

func TestGenerate_SkipsWhatTheDecoderSkips(t *testing.T) {
	s, err := newGenerator(fakeDocs{}, nil).object(reflect.TypeFor[testTable]())
	require.NoError(t, err)

	properties, ok := s["properties"].(map[string]any)
	require.True(t, ok)

	assert.ElementsMatch(t, []string{"kept", "values"}, slices.Collect(maps.Keys(properties)))
	assert.Equal(t, false, s["additionalProperties"])
}

func TestGenerate_Lock_NoOrigin(t *testing.T) {
	properties, ok := readSchema(t, committed.LockFile)["properties"].(map[string]any)
	require.True(t, ok)

	assert.ElementsMatch(t, []string{"schema", "version"}, slices.Collect(maps.Keys(properties)))
}

func TestGenerate_UnusedRule(t *testing.T) {
	g := newGenerator(fakeDocs{}, map[string]recipe.KeyRule{"testTable.Gone": {Required: true}})

	_, err := g.object(reflect.TypeFor[testTable]())
	require.NoError(t, err)

	assert.EqualError(t, g.unused(), "key rule testTable.Gone names no field of a type the schema has")
}

func TestGenerate_RuleOfAnotherType(t *testing.T) {
	g := newGenerator(fakeDocs{}, map[string]recipe.KeyRule{"testTable.Values": {MinItems: 1}})

	_, err := g.object(reflect.TypeFor[testTable]())
	assert.ErrorContains(t, err, "key rule testTable.Values: minItems and uniqueItems are for a list, and the key is a object")
}

// brrito embeds the files and never generates them, so the binary carries
// no Go parser.
func TestBrrito_NoSourceParsing(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command to list brrito's packages with")
	}

	out, err := exec.CommandContext(t.Context(), goTool, "list", "-deps", "github.com/autobrr/brrito/cmd/brrito").Output()
	require.NoError(t, err)

	deps := strings.Fields(string(out))

	assert.Contains(t, deps, "github.com/autobrr/brrito/schema")
	assert.NotContains(t, deps, "github.com/autobrr/brrito/internal/recipe/schema")
	assert.NotContains(t, deps, "go/parser")
}
