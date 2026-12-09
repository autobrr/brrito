package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

const usage = `bale

Seedbox app installer for Debian and Ubuntu.
`

func Execute() error {
	// A signal cancels the command, and an apply that is canceled still
	// puts back what it changed.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return newRootCommand(newApp()).ExecuteContext(ctx)
}

func newRootCommand(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "bale",
		Short: "bale",
		Long:  usage,
		// A failed run is not a usage mistake, and bale runs unattended where the
		// usage text would bury the error.
		SilenceUsage: true,
	}

	command.AddCommand(CommandInstall(a))
	command.AddCommand(CommandRemove(a))
	command.AddCommand(CommandRepair(a))
	command.AddCommand(CommandDoctor(a))
	command.AddCommand(CommandStatus(a))
	command.AddCommand(CommandList(a))
	command.AddCommand(CommandLogs(a))
	command.AddCommand(CommandVersion())

	return command
}
