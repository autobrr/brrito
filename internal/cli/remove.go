package cli

import (
	"context"
	"slices"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

func CommandRemove(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove an installed app",
		Long: `Remove an installed app.

The app's config and data stay on the machine, so that a later install picks
them up again. With --purge they go too.

The instance leaves brrito.toml first. A remove that fails before its first
step puts the entry back. One that fails later leaves it out, and says how to
finish: run the same brrito remove again. Until then, brrito apply removes the
rest, but keeps config and data whatever --purge asked.`,
		Example: "  brrito remove autobrr\n  brrito remove autobrr --purge",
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

		return a.remove(cmd.Context(), out, args[0], purge)
	}

	return command
}

func (a *app) remove(ctx context.Context, out *printer, name string, purge bool) error {
	e, err := a.engine()
	if err != nil {
		return err
	}

	unlock, err := a.lockDesired(false)
	if err != nil {
		return err
	}

	defer unlock()

	key, err := e.Find(name)
	if err != nil {
		return err
	}

	f, made, err := a.desiredFile(ctx, e)
	if err != nil {
		return err
	}

	before := &desired.File{Instances: slices.Clone(f.Instances)}

	// The entry goes first. A kill before the remove ends leaves an instance
	// the file no longer lists, which the next apply removes. A remove that
	// fails before its first step puts the entry back, so no later apply
	// takes away what the user still has. One that fails later leaves it
	// out, or the next apply would install again what is left.
	write := f.Delete(key) || made
	if write {
		if err := a.desired.Write(f); err != nil {
			return err
		}
	}

	e.OnEvent(out.event)

	if err := e.Remove(ctx, key, purge); err != nil {
		_, untouched := errors.AsType[*engine.UntouchedError](err)
		_, hook := errors.AsType[*engine.HookError](err)

		switch {
		case hook:
			// The instance is gone. The hook is of an app that the proxy
			// served, whose route went with it.
			out.line("%s is removed", key)

			return err
		case !untouched:
			return errors.Wrap(err, "%s", unfinished(key, name, purge))
		case write:
			return a.restoreDesired(err, before)
		default:
			return err
		}
	}

	out.line("%s is removed", key)

	return nil
}

// unfinished says how to finish a remove that failed after its first step.
// An apply removes the rest too, but without --purge, and the instance is
// gone for a brrito remove after it.
func unfinished(key state.Key, name string, purge bool) string {
	if purge {
		return "the remove of " + key.String() + " did not finish: brrito remove " + name + " --purge takes the rest, and a brrito apply before it keeps the config and data"
	}

	return "the remove of " + key.String() + " did not finish: brrito remove " + name + " or the next brrito apply takes the rest"
}
