package cli

import (
	"context"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

const usage = `brrito

Seedbox app installer for Debian and Ubuntu.

Exit status:
  0  done
  1  failed: on the machine, or brrito could not finish
  2  refused the input: a command, a flag, an argument, brrito.toml, or a value
     the recipe or the machine does not take, such as a port in use. brrito
     changes nothing for what it refuses.
`

// Exit statuses. A script that runs brrito apply can tell a file or a flag it
// has to fix from a failure on the machine, which a retry may get past.
const (
	exitFailed  = 1
	exitInvalid = 2
)

// Execute runs brrito and returns its exit status.
func Execute() int {
	ctx, stop := notifyContext()
	defer stop()

	return exitCode(execute(ctx, newRootCommand(newApp())))
}

// execute runs a command line. The root runs nothing itself, so an error it
// returns is about the command line: an unknown command, or a flag cobra
// could not parse.
func execute(ctx context.Context, root *cobra.Command) error {
	// cobra adds the completion command as it runs, after this, and its shell
	// commands write to the output the root has when they are made. Made here,
	// once the caller set the output, their arguments are checked as every
	// other command's are.
	root.InitDefaultCompletionCmd()
	markArgs(root)

	command, err := root.ExecuteContextC(ctx)
	if err != nil && command == root {
		return errors.MarkInvalid(err)
	}

	return err
}

// exitCode is 2 when all brrito refused was its input, and 1 for any failure.
func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.IsInvalid(err):
		return exitInvalid
	default:
		return exitFailed
	}
}

func newRootCommand(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "brrito",
		Short: "brrito",
		Long:  usage,
		// A failed run is not a usage mistake, and brrito runs unattended where the
		// usage text would bury the error.
		SilenceUsage: true,
	}

	command.AddCommand(CommandInit(a))
	command.AddCommand(CommandInstall(a))
	command.AddCommand(CommandApply(a))
	command.AddCommand(CommandRemove(a))
	command.AddCommand(CommandRepair(a))
	command.AddCommand(CommandUpgrade(a))
	command.AddCommand(CommandBuild(a))
	command.AddCommand(CommandRenew(a))
	command.AddCommand(CommandDoctor(a))
	command.AddCommand(CommandStatus(a))
	command.AddCommand(CommandList(a))
	command.AddCommand(CommandLogs(a))
	command.AddCommand(CommandRestart(a))
	command.AddCommand(CommandSecret(a))
	command.AddCommand(CommandGC(a))
	command.AddCommand(CommandRecipe(a))
	command.AddCommand(CommandVersion())

	// brrito recipe test runs the brrito it pushes into its machine with
	// this, for a recipe from a directory. An install on a user's machine
	// never loads a recipe from outside the binary, so the flag is hidden,
	// and refused without the variable that brrito recipe test sets.
	command.PersistentFlags().StringArrayVar(&a.recipeDirs, recipeDirFlag, nil, "a recipe directory laid over the catalog")
	_ = command.PersistentFlags().MarkHidden(recipeDirFlag)

	command.PersistentPreRunE = func(_ *cobra.Command, _ []string) error {
		if len(a.recipeDirs) == 0 {
			return nil
		}

		if !slices.Contains(a.environ, recipeTestEnv+"=1") {
			return errors.Invalid("--%s is for the brrito that brrito recipe test runs on its machine, with %s=1; brrito installs only the recipes it ships", recipeDirFlag, recipeTestEnv)
		}

		overlay, err := overlayDirs(a.recipes, a.recipeDirs)
		if err != nil {
			return err
		}

		a.recipes = overlay

		return nil
	}

	// Wrong flags are bad input, as a broken brrito.toml is. execute marks
	// wrong arguments.
	command.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return errors.MarkInvalid(err)
	})

	return command
}

// markArgs marks the argument errors of every command below c as bad input.
func markArgs(c *cobra.Command) {
	for _, sub := range c.Commands() {
		if args := sub.Args; args != nil {
			sub.Args = func(c *cobra.Command, given []string) error {
				return errors.MarkInvalid(args(c, given))
			}
		}

		markArgs(sub)
	}
}

// notifyContext returns the context every command runs under. The first
// interrupt, terminate or hangup cancels it, and an apply that is canceled
// puts back what it changed, as a failed one does. A hangup is what a closed
// SSH session sends, and by default it would end brrito in the middle of an
// apply.
//
// After the first signal every signal acts as it does by default again, so
// a second Ctrl-C ends brrito at once, undo or not. The journal lets the next
// apply of the instance pick up from there.
//
// SIGPIPE is caught and dropped. A write to stdout after its reader went
// away, as with brrito piped into head, then fails that one write, where by
// default it would end brrito too.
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
