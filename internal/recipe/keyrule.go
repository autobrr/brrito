package recipe

import (
	"maps"
	"regexp"
	"strings"

	"github.com/autobrr/brrito/internal/secret"
)

// KeyRule is a check the validator makes of one key on its own, in a form
// the JSON Schema generator in internal/recipe/schema reads. Each pattern is
// the validator's own regular expression and each list its own list, so the
// schema and Parse cannot disagree about them.
//
// A rule says what a value must be, never all of it: what depends on another
// key, such as a variant value the recipe lists, stays with Parse.
type KeyRule struct {
	// Required is a key Parse refuses to do without.
	Required bool
	// Const is the one value the key takes.
	Const any
	// Enum lists every value the key takes.
	Enum []string
	// Pattern is what a string matches.
	Pattern *regexp.Regexp
	// Unset is a key whose empty string Parse takes as no key at all, such
	// as a format it then fills in. The enum or the pattern holds for any
	// other value.
	Unset bool
	// MinLength and MaxLength bound a string in characters, and are unset
	// at 0.
	MinLength, MaxLength int
	// Minimum and Maximum bound a number, and are unset at 0.
	Minimum, Maximum int
	// MinItems is the fewest items a list has, unset at 0.
	MinItems int
	// Unique is a list that names a value once.
	Unique bool
	// Keys is the rule of each key of a table that maps names to values.
	Keys *KeyRule
	// Elem is the rule of each item of a list, or of each value of a table
	// that maps names to values.
	Elem *KeyRule
}

// KeyRules returns the rules of the keys of recipe.toml and versions.lock,
// by Go type and field, such as "Recipe.Name".
func KeyRules() map[string]KeyRule {
	packages := &KeyRule{Elem: &KeyRule{Pattern: rxpPackageName}, Unique: true}
	releases := &KeyRule{Enum: Releases}
	envNames := &KeyRule{Pattern: rxpEnvName}
	inputNames := &KeyRule{Pattern: rxpInputName}
	configPath := regexp.MustCompile("^" + regexp.QuoteMeta(configDirPath))

	rules := map[string]KeyRule{
		"Recipe.Schema":      {Required: true, Const: SchemaVersion},
		"Recipe.Name":        {Required: true, Pattern: rxpRecipeName},
		"Recipe.Description": {Required: true},
		"Recipe.Provides":    {Elem: &KeyRule{Pattern: rxpCapability}, Unique: true},
		"Recipe.Requires":    {Elem: &KeyRule{Pattern: rxpCapability}, Unique: true},
		"Recipe.Unsupported": {Keys: releases, Elem: &KeyRule{MinLength: 1, MaxLength: maxReason}},
		"Recipe.Inputs":      {Keys: inputNames},
		"Recipe.Variants":    {Keys: inputNames},
		"Recipe.Secrets":     {Keys: inputNames},
		"Recipe.Release": {Keys: releases, Elem: &KeyRule{
			Keys: &KeyRule{Pattern: rxpReleaseValueName},
			Elem: &KeyRule{Pattern: rxpReleaseValue},
		}},
		"Recipe.Source": {Required: true},

		"Input.Type": {Required: true, Enum: stringsOf(inputTypes)},

		"Variant.Values":  {Required: true, MinItems: 1, Unique: true, Elem: &KeyRule{Pattern: rxpVariantValue}},
		"Variant.Default": {Required: true},

		"Secret.Form":   {Enum: stringsOf(secret.Forms()), Unset: true},
		"Secret.Length": {Minimum: secret.DefaultLength, Maximum: secret.MaxLength},

		"Apt.Packages": *packages,
		"Apt.Release":  {Keys: releases, Elem: packages},
		"Apt.Stop":     {Elem: &KeyRule{Pattern: rxpUnitName}},

		"User.Name": {Required: true, Pattern: rxpUserName},
		"User.Home": {Required: true, Pattern: rxpUserHome},

		"Dir.Path": {Required: true, Pattern: configPath},

		"File.Path":   {Required: true, Pattern: configPath},
		"File.Format": {Enum: stringsOf(fileFormats), Unset: true},
		"File.Mode":   {Required: true, Enum: stringsOf(fileModes)},

		"Service.Unit":         {Pattern: rxpUnitName, Unset: true},
		"Service.Env":          {Keys: envNames},
		"Service.Capabilities": {Elem: &KeyRule{Enum: capabilities}, Unique: true},

		"Route.SkipAuth": {Elem: &KeyRule{Pattern: rxpSkipAuth}, Unique: true},
		"RoutePHP.Deny":  {Elem: &KeyRule{Pattern: rxpSkipAuth}, Unique: true},

		"Proxy.Type": {Required: true, Enum: stringsOf(proxyTypes)},

		"Hook.Script":   {Required: true},
		"Hook.Env":      {Keys: envNames},
		"Hook.Packages": *packages,
	}

	maps.Copy(rules, sourceKeyRules(packages, releases, envNames))
	maps.Copy(rules, lockKeyRules())

	return rules
}

// sourceKeyRules returns the rules of the keys of [source] and its tables.
func sourceKeyRules(packages, releases, envNames *KeyRule) map[string]KeyRule {
	return map[string]KeyRule{
		"Source.Default": {Required: true, Enum: Sources()},

		"Prebuilt.Format":      {Enum: prebuiltFormats, Unset: true},
		"Prebuilt.Extra":       {Keys: &KeyRule{Pattern: rxpExtraName}},
		"PrebuiltExtra.Format": {Enum: extraFormats, Unset: true},

		"Package.Name": {Required: true, Pattern: rxpPackageName},

		"Image.Image": {Required: true, Pattern: rxpRepository, MaxLength: maxRepository},
		"Image.Owner": {Required: true, Enum: stringsOf(imageOwners)},
		"Image.Env":   {Keys: envNames},

		"Image.Entrypoint": {Pattern: rxpMountPath},

		"Build.Script":              {Required: true},
		"Build.Builders":            {Required: true, MinItems: 1, Unique: true, Elem: &KeyRule{Enum: builders}},
		"BuildContainer.Image":      {Required: true},
		"BuildContainer.Packages":   {Elem: &KeyRule{Pattern: rxpImagePackage}, Unique: true},
		"BuildHost.Packages":        *packages,
		"BuildHost.Runtime":         *packages,
		"BuildHost.Release":         {Keys: releases},
		"BuildHostRelease.Packages": *packages,
		"BuildHostRelease.Runtime":  *packages,
	}
}

func lockKeyRules() map[string]KeyRule {
	arch := &KeyRule{Enum: architectures}

	return map[string]KeyRule{
		"Lock.Schema":   {Required: true, Const: LockSchemaVersion},
		"Lock.Versions": {Required: true, MinItems: 1},

		"LockVersion.Version": {Required: true, Pattern: rxpVersion},

		"Artifact.Arch":   {Required: true, Enum: architectures},
		"Artifact.URL":    {Required: true},
		"Artifact.SHA256": {Required: true, Pattern: rxpSHA256},

		"ArtifactExtra.Name":   {Required: true, Pattern: rxpExtraName},
		"ArtifactExtra.URL":    {Required: true},
		"ArtifactExtra.SHA256": {Required: true, Pattern: rxpSHA256},

		"LockImage.Arch":   {Required: true, MinItems: 1, Unique: true, Elem: arch},
		"LockImage.Image":  {Required: true},
		"LockImage.Digest": {Required: true, Pattern: rxpDigest},

		"LockBuild.Sources": {Required: true, MinItems: 1},

		"BuildSource.Name":    {Required: true, Pattern: rxpSourceName},
		"BuildSource.URL":     {Required: true},
		"BuildSource.SHA256":  {Required: true, Pattern: rxpSHA256},
		"BuildSource.Builder": {Enum: builders, Unset: true},
		"BuildSource.Arch":    {Enum: architectures, Unset: true},
	}
}

// stringsOf turns a list of a string type into strings.
func stringsOf[T ~string](values []T) []string {
	out := make([]string, len(values))
	for n, value := range values {
		out[n] = string(value)
	}

	return out
}

// orList names the values of a list as a message does: "a, b or c".
func orList[T ~string](values []T) string {
	names := stringsOf(values)
	if len(names) < 2 {
		return strings.Join(names, "")
	}

	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// JSONSchema describes a duration as the JSON Schema of a recipe has it.
// The pattern is time.ParseDuration's grammar, which the validator calls.
func (Duration) JSONSchema() map[string]any {
	return map[string]any{
		"type":        "string",
		"pattern":     durationPattern,
		"description": `A span of time as a number and a unit in quotes, such as "90s" or "5m".`,
	}
}

// durationPattern is what time.ParseDuration takes: "0", or numbers each
// with a unit, with a sign in front. Microseconds are written us, or with
// either of the two micro signs Unicode has. A JSON Schema pattern is an
// ECMAScript one, so the signs are written as they are and not as \x{b5}.
const durationPattern = `^[-+]?(0|(([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+)$`

// JSONSchema describes a permission as the JSON Schema of a recipe has it.
func (Perm) JSONSchema() map[string]any {
	return map[string]any{
		"type":        "string",
		"pattern":     rxpPerm.String(),
		"description": `A file permission as four octal digits in quotes, such as "0640".`,
	}
}

// JSONSchemaField describes a key of an input whose Go type says nothing of
// it: the default, which is a string or a whole number, as DefaultString
// takes it.
func (Input) JSONSchemaField(key string) map[string]any {
	if key != "default" {
		return nil
	}

	return map[string]any{"type": []string{"string", "integer"}}
}
