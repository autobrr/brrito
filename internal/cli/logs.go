package cli

import (
	"fmt"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

const defaultLogLines = 100

func CommandLogs(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:     "logs <name>",
		Short:   "Print the last log lines of an installed app",
		Example: "  brrito logs autobrr\n  brrito logs autobrr --lines=500",
		Args:    cobra.ExactArgs(1),
	}

	var lines int

	command.Flags().IntVarP(&lines, "lines", "n", defaultLogLines, "number of lines to print")

	command.RunE = func(cmd *cobra.Command, args []string) error {
		if lines < 1 {
			return errors.Invalid("invalid --lines %d: must be at least 1", lines)
		}

		e, err := a.engine()
		if err != nil {
			return err
		}

		key, err := e.Find(args[0])
		if err != nil {
			return err
		}

		logs, err := e.Logs(cmd.Context(), key, lines)
		if err != nil {
			return err
		}

		fmt.Fprint(cmd.OutOrStdout(), logs)

		return nil
	}

	return command
}
