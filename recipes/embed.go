// Package recipes holds the recipes bale ships with, one directory per app.
// Each directory has a recipe.toml, a versions.lock and the templates the
// recipe names.
package recipes

import "embed"

// FS has one directory per recipe at its root.
//
//go:embed *
var FS embed.FS
