package cli

import (
	"github.com/spf13/cobra"
)

func CommandStatus(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:     "status <name>",
		Short:   "Show an installed app and whether it is up",
		Example: "  brrito status autobrr\n  brrito status autobrr --output=json",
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

		status, err := e.Status(cmd.Context(), key)
		if err != nil {
			return err
		}

		if err := out.status(status); err != nil {
			return err
		}

		// The hint is for a person, and costs a walk of what is left over.
		if out.json {
			return nil
		}

		// Best effort: a status that could not add up what is left over is
		// still a status.
		if reclaimable, err := e.Reclaimable(cmd.Context()); err == nil && reclaimable > gcHint {
			out.line("")
			out.line("brrito gc would free %s", formatBytes(reclaimable))
		}

		return nil
	}

	return command
}

func CommandList(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:     "list",
		Short:   "List installed apps",
		Example: "  brrito list\n  brrito list --output=json",
		Args:    cobra.NoArgs,
	}

	var output string

	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, _ []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		e, err := a.engine()
		if err != nil {
			return err
		}

		statuses, err := e.List(cmd.Context())
		if err != nil {
			return err
		}

		return out.list(statuses)
	}

	return command
}
