// Command gen writes the JSON Schema of recipe.toml and versions.lock into
// schema/ at the module's root. go generate ./internal/recipe/... runs it.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/autobrr/brrito/internal/recipe/schema"
	"github.com/autobrr/brrito/pkg/errors"
)

func main() {
	root := flag.String("root", ".", "the module's root")
	flag.Parse()

	if err := run(*root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(root string) error {
	docs, err := schema.NewSourceDocs(os.DirFS(root))
	if err != nil {
		return errors.Wrap(err, "could not read the source in %s", root)
	}

	files, err := schema.Generate(docs)
	if err != nil {
		return errors.Wrap(err, "could not generate the schema")
	}

	for _, file := range files {
		name := filepath.Join(root, "schema", file.Name)

		if err := os.WriteFile(name, file.Data, 0o644); err != nil { //nolint:gosec // A committed file, readable as every other in the checkout.
			return errors.Wrap(err, "could not write %s", name)
		}
	}

	return nil
}
