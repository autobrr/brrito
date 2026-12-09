// Package recipes holds the recipes bale ships with, one directory per app.
// Each directory has a recipe.toml, a versions.lock and the templates the
// recipe names.
package recipes

import "embed"

// FS has one directory per recipe at its root.
//
// The all: prefix keeps a template whose name starts with a dot or an
// underscore, such as templates/.env. A plain pattern leaves those out.
//
//go:embed all:*
var FS embed.FS
