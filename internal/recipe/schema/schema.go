// Package schema generates the JSON Schema of recipe.toml and versions.lock
// from the Go types recipe.Parse decodes them into: a key from each field's
// toml tag, its type from the field's type, its description from the field's
// doc comment, and the enums and patterns from recipe.KeyRules.
//
// The files it writes are committed under schema/ at the module's root, and
// brrito embeds them from there. brrito never runs this package: the doc
// comments come from the source, which only a checkout has.
package schema

//go:generate go run ./gen -root ../../..

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
	committed "github.com/autobrr/brrito/schema"
)

const (
	// draft is the JSON Schema version of the files. Draft 7 is the newest
	// that Taplo and VS Code's JSON support both read in full.
	draft = "http://json-schema.org/draft-07/schema#"
	// baseID is where the files are on brrito's main branch.
	baseID = "https://raw.githubusercontent.com/autobrr/brrito/main/schema/"
)

// Docs gives the doc comments of Go types and of their fields, as plain
// text with a blank line between paragraphs. A type or field without one
// gives "".
type Docs interface {
	Type(t reflect.Type) (string, error)
	Field(t reflect.Type, field string) (string, error)
}

// File is one schema file.
type File struct {
	Name string
	Data []byte
}

// Generate returns the schema of recipe.toml and that of versions.lock.
func Generate(docs Docs) ([]File, error) {
	roots := []struct {
		file        string
		t           reflect.Type
		title       string
		description string
	}{
		{
			committed.RecipeFile, reflect.TypeFor[recipe.Recipe](), "brrito recipe",
			"A recipe.toml: one app as brrito installs it. brrito recipe lint checks what this schema cannot, such as a rule between two keys.",
		},
		{
			committed.LockFile, reflect.TypeFor[recipe.Lock](), "brrito versions.lock",
			"A versions.lock: every version of an app brrito can install, and each download, image and build source of it, pinned by its hash.",
		},
	}

	files := make([]File, 0, len(roots))

	// One generator for both files, so that a rule used by neither is
	// caught.
	g := newGenerator(docs, recipe.KeyRules())

	for _, root := range roots {
		object, err := g.object(root.t)
		if err != nil {
			return nil, errors.Wrap(err, "could not generate %s", root.file)
		}

		object["$schema"] = draft
		object["$id"] = baseID + root.file
		object["title"] = root.title
		object["description"] = root.description

		data, err := encode(object)
		if err != nil {
			return nil, errors.Wrap(err, "could not encode %s", root.file)
		}

		files = append(files, File{Name: root.file, Data: data})
	}

	if err := g.unused(); err != nil {
		return nil, err
	}

	return files, nil
}

// selfSchemer is a type with its own TOML form, such as a duration written
// as a string, which describes itself.
type selfSchemer interface {
	JSONSchema() map[string]any
}

// fieldSchemer is a struct with a field whose Go type says nothing of what
// the TOML holds, such as an any, which describes that field. It returns nil
// for every other field.
type fieldSchemer interface {
	JSONSchemaField(key string) map[string]any
}

type generator struct {
	docs  Docs
	rules map[string]recipe.KeyRule
	used  map[string]bool
}

func newGenerator(docs Docs, rules map[string]recipe.KeyRule) *generator {
	return &generator{docs: docs, rules: rules, used: make(map[string]bool, len(rules))}
}

// unused refuses a rule of a field the types do not have, such as one left
// behind by a rename, which would leave the schema without it unnoticed.
func (g *generator) unused() error {
	for _, name := range slices.Sorted(maps.Keys(g.rules)) {
		if !g.used[name] {
			return errors.New("key rule %s names no field of a type the schema has", name)
		}
	}

	return nil
}

// schema describes a value of a Go type.
func (g *generator) schema(t reflect.Type) (map[string]any, error) {
	if s, ok := selfSchema(t); ok {
		return s, nil
	}

	if t.Kind() == reflect.Pointer {
		return g.schema(t.Elem())
	}

	if t.Kind() == reflect.Struct {
		return g.object(t)
	}

	if t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		return g.container(t)
	}

	kind, ok := scalars[t.Kind()]
	if !ok {
		return nil, errors.New("%s is a %s, which the schema has no type for: give it a JSONSchema method", t, t.Kind())
	}

	s := map[string]any{"type": kind}
	if err := g.describe(s, t); err != nil {
		return nil, err
	}

	return s, nil
}

// scalars are the JSON Schema types of the Go kinds that hold one value.
var scalars = map[reflect.Kind]string{
	reflect.String: "string",
	reflect.Bool:   "boolean",
	reflect.Int:    "integer",
	reflect.Int8:   "integer",
	reflect.Int16:  "integer",
	reflect.Int32:  "integer",
	reflect.Int64:  "integer",
	reflect.Uint:   "integer",
	reflect.Uint8:  "integer",
	reflect.Uint16: "integer",
	reflect.Uint32: "integer",
	reflect.Uint64: "integer",
}

// container describes a slice, a TOML array, or a map with string keys, a
// table of names.
func (g *generator) container(t reflect.Type) (map[string]any, error) {
	if t.Kind() == reflect.Map && t.Key().Kind() != reflect.String {
		return nil, errors.New("%s has keys that are not strings, which TOML has no table of", t)
	}

	elem, err := g.schema(t.Elem())
	if err != nil {
		return nil, err
	}

	s := map[string]any{"type": "array", "items": elem}
	if t.Kind() == reflect.Map {
		s = map[string]any{"type": "object", "additionalProperties": elem}
	}

	if err := g.describe(s, t); err != nil {
		return nil, err
	}

	return s, nil
}

// selfSchema is the schema a type gives of itself, by a method of either
// its value or its pointer, as the decoder finds UnmarshalText on either.
func selfSchema(t reflect.Type) (map[string]any, bool) {
	if t.Kind() == reflect.Pointer {
		return nil, false
	}

	if s, ok := reflect.TypeAssert[selfSchemer](reflect.New(t)); ok {
		return maps.Clone(s.JSONSchema()), true
	}

	return nil, false
}

// describe gives a schema the doc comment of its named type.
func (g *generator) describe(s map[string]any, t reflect.Type) error {
	if t.Name() == "" || t.PkgPath() == "" {
		return nil
	}

	doc, err := g.docs.Type(t)
	if err != nil {
		return errors.Wrap(err, "could not read the doc comment of %s", t)
	}

	if doc != "" {
		s["description"] = doc
	}

	return nil
}

// object describes a struct, a TOML table. The decoder refuses a key the
// struct has no field for, and so does the schema.
func (g *generator) object(t reflect.Type) (map[string]any, error) {
	properties := map[string]any{}

	var required []string

	fields, _ := reflect.TypeAssert[fieldSchemer](reflect.New(t))

	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}

		key, _, _ := strings.Cut(f.Tag.Get("toml"), ",")

		switch {
		case key == "-":
			continue
		case f.Anonymous:
			return nil, errors.New("%s.%s is embedded, which the schema does not follow", t.Name(), f.Name)
		case key == "":
			return nil, errors.New("%s.%s has no toml tag", t.Name(), f.Name)
		}

		s, isRequired, err := g.field(t, f, key, fields)
		if err != nil {
			return nil, err
		}

		properties[key] = s

		if isRequired {
			required = append(required, key)
		}
	}

	s := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}

	if len(required) > 0 {
		s["required"] = required
	}

	if err := g.describe(s, t); err != nil {
		return nil, err
	}

	return s, nil
}

// field describes one field of a struct, and says whether the struct
// cannot do without it.
func (g *generator) field(t reflect.Type, f reflect.StructField, key string, fields fieldSchemer) (map[string]any, bool, error) {
	var s map[string]any
	if fields != nil {
		s = maps.Clone(fields.JSONSchemaField(key))
	}

	if s == nil {
		var err error
		if s, err = g.schema(f.Type); err != nil {
			return nil, false, errors.Wrap(err, "%s.%s", t.Name(), f.Name)
		}
	}

	// The field's own comment says more of the key than its type's does.
	doc, err := g.docs.Field(t, f.Name)
	if err != nil {
		return nil, false, errors.Wrap(err, "could not read the doc comment of %s.%s", t.Name(), f.Name)
	}

	if doc != "" {
		s["description"] = doc
	}

	name := t.Name() + "." + f.Name

	rule, ok := g.rules[name]
	if !ok {
		return s, false, nil
	}

	g.used[name] = true

	if err := apply(s, rule); err != nil {
		return nil, false, errors.Wrap(err, "key rule %s", name)
	}

	return s, rule.Required, nil
}

// apply adds a rule to the schema of a value, and refuses a rule that does
// not fit the value's type, such as a pattern of a number.
func apply(s map[string]any, rule recipe.KeyRule) error {
	kind, _ := s["type"].(string)

	if err := applyScalar(s, kind, rule); err != nil {
		return err
	}

	if rule.MinItems > 0 || rule.Unique {
		if kind != "array" {
			return errors.New("minItems and uniqueItems are for a list, and the key is a %s", kind)
		}

		setBound(s, "minItems", rule.MinItems)

		if rule.Unique {
			s["uniqueItems"] = true
		}
	}

	if rule.Keys != nil {
		if kind != "object" || s["properties"] != nil {
			return errors.New("a rule of keys is for a table of names, and the key is a %s", kind)
		}

		names := map[string]any{"type": "string"}
		if err := apply(names, *rule.Keys); err != nil {
			return errors.Wrap(err, "keys")
		}

		s["propertyNames"] = names
	}

	if rule.Elem != nil {
		return applyElem(s, kind, *rule.Elem)
	}

	return nil
}

// applyScalar adds what a rule says of one value.
func applyScalar(s map[string]any, kind string, rule recipe.KeyRule) error {
	if rule.Const != nil {
		s["const"] = rule.Const
	}

	stringy := rule.Pattern != nil || rule.MinLength > 0 || rule.MaxLength > 0 || rule.Unset
	if stringy && kind != "string" {
		return errors.New("a pattern, a length or unset is for a string, and the key is a %s", kind)
	}

	if (rule.Minimum > 0 || rule.Maximum > 0) && kind != "integer" {
		return errors.New("a minimum or a maximum is for a number, and the key is a %s", kind)
	}

	// An empty string that Parse takes as no key gets past the enum or the
	// pattern, which then hold for every other value.
	values := s
	if rule.Unset {
		values = map[string]any{}
		s["anyOf"] = []any{map[string]any{"const": ""}, values}
	}

	if rule.Enum != nil {
		values["enum"] = rule.Enum
	}

	if rule.Pattern != nil {
		values["pattern"] = rule.Pattern.String()
	}

	setBound(s, "minLength", rule.MinLength)
	setBound(s, "maxLength", rule.MaxLength)
	setBound(s, "minimum", rule.Minimum)
	setBound(s, "maximum", rule.Maximum)

	return nil
}

// setBound sets a bound a rule has, which 0 leaves unset.
func setBound(s map[string]any, key string, bound int) {
	if bound > 0 {
		s[key] = bound
	}
}

// applyElem adds a rule to each item of a list, or each value of a table of
// names.
func applyElem(s map[string]any, kind string, rule recipe.KeyRule) error {
	var elem map[string]any

	switch kind {
	case "array":
		elem, _ = s["items"].(map[string]any)
	case "object":
		elem, _ = s["additionalProperties"].(map[string]any)
	}

	if elem == nil {
		return errors.New("a rule of items is for a list or a table of names, and the key is a %s", kind)
	}

	if err := apply(elem, rule); err != nil {
		return errors.Wrap(err, "items")
	}

	return nil
}

// encode writes a schema as indented JSON, with its keys sorted, so that a
// change to a type is a small diff of the file. The descriptions keep their
// < and >, which name placeholders such as <source>.
func encode(s map[string]any) ([]byte, error) {
	var buf bytes.Buffer

	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")

	if err := encoder.Encode(s); err != nil {
		return nil, errors.Wrap(err, "could not encode schema")
	}

	return buf.Bytes(), nil
}
