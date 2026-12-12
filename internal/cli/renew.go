package cli

import (
	"github.com/spf13/cobra"
)

func CommandRenew(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "renew",
		Short: "Renew the certificates that are due",
		Long: `Renew the certificates that are due.

A certificate is due when a third of its time or less is left. brrito asks the
certificate authority for the next one and has nginx read it. A timer that
brrito sets up with the certificate runs this twice a day, so there is no need
to run it by hand. A certificate with more time left is left alone.`,
		Example: "  brrito renew",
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

		e.OnEvent(out.event)

		plans, err := e.Renew(cmd.Context())

		for _, plan := range plans {
			out.line("the certificate of %s is renewed", plan.Instance.Key)
		}

		if err != nil {
			return err
		}

		if len(plans) == 0 {
			out.line("no certificate is due")
		}

		if !out.json {
			return nil
		}

		renewed := make([]planJSON, 0, len(plans))
		for _, plan := range plans {
			renewed = append(renewed, newPlanJSON(plan))
		}

		return out.value(renewed)
	}

	return command
}
