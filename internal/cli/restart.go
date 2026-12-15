package cli

import (
	"github.com/spf13/cobra"
)

func CommandRestart(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "restart <name>",
		Short: "Restart an installed app",
		Long: `Restart an installed app.

A restart stops the app and starts it again, and waits for it to answer as an
install does, for an app whose recipe says where to ask. It starts an app that
is stopped. It changes no file of the app: to put back what was deleted or
changed, run repair. After an install or upgrade that was cut off, a restart
is refused and repair finishes the job.`,
		Example: "  brrito restart autobrr",
		Args:    cobra.ExactArgs(1),
	}

	var output string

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

		if err := e.Restart(cmd.Context(), key); err != nil {
			return err
		}

		out.line("%s is restarted", key)

		return nil
	}

	return command
}
