package cli

import (
	"github.com/spf13/cobra"
)

const usage = `bale

Seedbox app installer for Debian and Ubuntu.
`

func Execute() error {
	return newRootCommand().Execute()
}

func newRootCommand() *cobra.Command {
	var command = &cobra.Command{
		Use:   "bale",
		Short: "bale",
		Long:  usage,
		// A failed run is not a usage mistake, and bale runs unattended where the
		// usage text would bury the error.
		SilenceUsage: true,
	}

	command.AddCommand(CommandVersion())

	return command
}
