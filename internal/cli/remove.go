package cli

import (
	"context"
	"slices"

	"github.com/autobrr/bale/internal/desired"

	"github.com/spf13/cobra"
)

func CommandRemove(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove an installed app",
		Long: `Remove an installed app.

The app's config and data stay on the machine, so that a later install picks
them up again. With --purge they go too. The instance leaves bale.toml first.`,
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
	// fails puts it back, so no later apply takes away what the user still
	// has, or removes it without the --purge asked for.
	write := f.Delete(key) || made
	if write {
		if err := a.desired.Write(f); err != nil {
			return err
		}
	}

	e.OnEvent(out.event)

	if err := e.Remove(ctx, key, purge); err != nil {
		if write {
			return a.restoreDesired(err, before)
		}

		return err
	}

	out.line("%s is removed", key)

	return nil
}
