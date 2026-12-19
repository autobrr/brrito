package cli

import (
	"io/fs"

	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/schema"

	"github.com/spf13/cobra"
)

// schemaFiles are the files brrito recipe schema prints, by the name of the
// file they describe.
var schemaFiles = map[string]string{
	"recipe": schema.RecipeFile,
	"lock":   schema.LockFile,
}

func CommandRecipeSchema() *cobra.Command {
	var command = &cobra.Command{
		Use:   "schema [recipe | lock]",
		Short: "Print the JSON Schema of recipe.toml or versions.lock",
		Long: `Print the JSON Schema of a recipe's recipe.toml, or of its versions.lock
with lock. The schema is this brrito's, so an editor or a tool checks a
recipe against the keys this brrito reads.

The schema holds the keys, their types, their values where a list or a
pattern says them, and a description of each. brrito recipe lint checks the
rest, such as a rule between two keys.`,
		Example: `  brrito recipe schema
  brrito recipe schema lock > lock.schema.json`,
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		ValidArgs: []string{"recipe", "lock"},
	}

	command.RunE = func(cmd *cobra.Command, args []string) error {
		name := "recipe"
		if len(args) == 1 {
			name = args[0]
		}

		data, err := fs.ReadFile(schema.FS, schemaFiles[name])
		if err != nil {
			return errors.Wrap(err, "could not read the schema of %s", name)
		}

		if _, err := cmd.OutOrStdout().Write(data); err != nil {
			return errors.Wrap(err, "could not print the schema of %s", name)
		}

		return nil
	}

	return command
}
