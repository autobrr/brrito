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
	ctx, stop := notifyContext()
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
	command.AddCommand(CommandApply(a))
	command.AddCommand(CommandRemove(a))
	command.AddCommand(CommandRepair(a))
	command.AddCommand(CommandDoctor(a))
	command.AddCommand(CommandStatus(a))
	command.AddCommand(CommandList(a))
	command.AddCommand(CommandLogs(a))
	command.AddCommand(CommandSecret(a))
	command.AddCommand(CommandVersion())

	return command
}

// notifyContext returns the context every command runs under. The first
// interrupt, terminate or hangup cancels it, and an apply that is canceled
// puts back what it changed, as a failed one does. A hangup is what a closed
// SSH session sends, and by default it would end bale in the middle of an
// apply.
//
// After the first signal every signal acts as it does by default again, so
// a second Ctrl-C ends bale at once, undo or not. The journal lets the next
// apply of the instance pick up from there.
//
// SIGPIPE is caught and dropped. A write to stdout after its reader went
// away, as with bale piped into head, then fails that one write, where by
// default it would end bale too.
func notifyContext() (context.Context, context.CancelFunc) {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)

	ctx, cancel := context.WithCancel(context.Background())

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)

	go func() {
		select {
		case <-signals:
			// The defaults come back before the cancel. The other way round, a
			// second signal could reach this channel after the cancel and be
			// lost.
			signal.Stop(signals)
			cancel()
		case <-ctx.Done():
			signal.Stop(signals)
		}
	}()

	return ctx, cancel
}
