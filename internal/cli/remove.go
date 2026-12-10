package cli

import (
	"github.com/spf13/cobra"
)

func CommandRemove(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove an installed app",
		Long: `Remove an installed app.

The app's config and data stay on the machine, so that a later install picks
them up again. With --purge they go too.`,
		Example: "  bale remove autobrr\n  bale remove autobrr --purge",
		Args:    cobra.ExactArgs(1),
	}

	var (
		purge  bool
		output string
	)

	command.Flags().BoolVar(&purge, "purge", false, "delete the app's config and data too")
	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, args []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		e, err := a.engine()
		if err != nil {
			return err
		}

		key, err := e.Find(args[0])
		if err != nil {
			return err
		}

		e.OnEvent(out.event)

		if err := e.Remove(cmd.Context(), key, purge); err != nil {
			return err
		}

		out.line("%s is removed", key)

		return nil
	}

	return command
}
