package cli

import (
	"github.com/spf13/cobra"
)

func CommandRepair(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "repair <name>",
		Short: "Put an installed app back the way brrito installed it",
		Long: `Put an installed app back the way brrito installed it.

A repair keeps the version, the variants and the inputs of the app, and a
custom build. It writes again what was deleted or changed, and starts the app
if it is stopped. To see what a repair would do, run doctor.`,
		Example: "  brrito repair autobrr",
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

		plan, err := e.Repair(cmd.Context(), key)
		if err != nil {
			return err
		}

		if plan.Changes() {
			out.line("%s is repaired", key)
		} else {
			out.line("%s needs no repair", key)
		}

		routeHint(cmd.Context(), out, e, plan)

		return nil
	}

	return command
}
