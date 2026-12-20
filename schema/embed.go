// Package schema holds the JSON Schema of recipe.toml and of versions.lock.
// go generate ./internal/recipe/... writes both from the Go types that
// recipe.Parse decodes into, and brrito recipe schema prints them.
package schema

import "embed"

// The names of the files in FS.
const (
	RecipeFile = "recipe.schema.json"
	LockFile   = "lock.schema.json"
)

// FS has RecipeFile and LockFile at its root.
//
//go:embed *.schema.json
var FS embed.FS
