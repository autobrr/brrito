// Package recipes holds the recipes brrito ships with, one directory per app.
// Each directory has a recipe.toml and the templates the recipe names. An app
// brrito downloads has a versions.lock too, and one that comes as a package of
// the distro has none.
package recipes

import "embed"

// FS has one directory per recipe at its root.
//
// The all: prefix keeps a template whose name starts with a dot or an
// underscore, such as templates/.env. A plain pattern leaves those out.
//
//go:embed all:*
var FS embed.FS
