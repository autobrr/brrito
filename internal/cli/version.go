package cli

import (
	"fmt"

	"github.com/autobrr/brrito/internal/buildinfo"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

func CommandVersion() *cobra.Command {
	var command = &cobra.Command{
		Use:     "version",
		Short:   "Print version info",
		Example: "  brrito version\n  brrito version --output=json",
		Args:    cobra.NoArgs,
	}

	var output string

	command.Flags().StringVarP(&output, "output", "o", "text", "output as text or json")

	command.RunE = func(cmd *cobra.Command, args []string) error {
		switch output {
		case "json":
			info, err := buildinfo.JSON()
			if err != nil {
				return errors.Wrap(err, "could not print buildinfo as json")
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s\n", info)

		case "text", "":
			fmt.Fprint(cmd.OutOrStdout(), buildinfo.String())

		default:
			return errors.Invalid("unsupported output '%s': must be text or json", output)
		}

		return nil
	}

	return command
}
