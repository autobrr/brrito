package cli

import (
	"context"
	"strings"

	"github.com/autobrr/bale/internal/desired"
	"github.com/autobrr/bale/internal/engine"
	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/pkg/errors"

	"github.com/spf13/cobra"
)

const applyLong = `Make the machine match /etc/bale/bale.toml.

Each instance the file lists is installed as bale install installs it, in the
order of the file. An instance the file does not list is removed, and its
config and data stay. An apply with nothing to change changes nothing, so it
can run again.

An instance that fails is put back as it was, and the others still run. A
hook that fails on an instance that was installed before leaves the rest of
its change in place, and runs again at the next apply. The removes wait for a
run in which every instance applies, so that a typo in a name never takes an
app away. So an instance that takes the port or the name of one the file
drops needs a bale remove of that one first. Ctrl-C stops the apply before the
next instance, and before its removes.

With no bale.toml yet, bale writes one from what is installed. --config checks
another file, writes it as /etc/bale/bale.toml and applies it. A dry run plans
each instance against the machine as it is, so two new instances can show the
same free port.

The environment gives secrets, as BALE_SECRET_<NAME>, that an instance does
not have yet. An instance keeps the secrets it has, through a remove without
--purge too.

bale apply exits 2 when every instance that failed was refused for what the
file asks, such as a version the recipe does not have, and 1 when any failed
on the machine. The instances that applied stay applied either way.`

const applyExample = `  bale apply
  bale apply --dry-run
  bale apply --config /root/bale.toml

  # /etc/bale/bale.toml
  schema = 1

  [[instance]]
  recipe = "autobrr"
  owner  = "ze0s"

  [[instance]]
  recipe  = "qbittorrent"
  owner   = "ze0s"
  version = "5.3.0"

  [instance.set]
  libtorrent = "1.2"

  [[instance]]
  recipe = "nginx"`

func CommandApply(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:     "apply",
		Short:   "Make the machine match bale.toml",
		Long:    applyLong,
		Example: applyExample,
		Args:    cobra.NoArgs,
	}

	var (
		config string
		dryRun bool
		output string
	)

	command.Flags().StringVar(&config, "config", "", "apply this file, which becomes /etc/bale/bale.toml")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "print what would change and change nothing")
	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, _ []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		return a.apply(cmd.Context(), out, config, dryRun)
	}

	return command
}

func (a *app) apply(ctx context.Context, out *printer, config string, dryRun bool) error {
	e, err := a.engine()
	if err != nil {
		return err
	}

	unlock, err := a.lockDesired(dryRun)
	if err != nil {
		return err
	}

	defer unlock()

	f, write, err := a.applied(ctx, e, config)
	if err != nil {
		return err
	}

	statuses, err := e.List(ctx)
	if err != nil {
		return err
	}

	unlisted := unlisted(f, statuses)

	if dryRun {
		return a.planAll(ctx, out, e, f, unlisted)
	}

	if write {
		if err := a.desired.Write(f); err != nil {
			return err
		}
	}

	e.OnEvent(out.event)

	failed := a.installAll(ctx, out, e, f)
	if len(failed) > 0 && len(unlisted) > 0 {
		return errors.Join(append(failed, a.keptUnlisted(unlisted))...)
	}

	for n, key := range unlisted {
		if ctx.Err() != nil {
			return errors.Join(append(failed, errors.Wrap(ctx.Err(), "removed none of %s", joinKeys(unlisted[n:])))...)
		}

		if err := e.Remove(ctx, key, false); err != nil {
			failed = append(failed, err)

			continue
		}

		out.line("%s is removed", key)
	}

	return errors.Join(failed...)
}

// keptUnlisted says why the apply removed none of the instances the file
// does not list. It follows from the errors before it, so it is marked as
// bad input to leave the exit status to them.
func (a *app) keptUnlisted(unlisted []state.Key) error {
	return errors.Invalid("removed none of %s, which %s does not list, since not every instance applied", joinKeys(unlisted), a.desired.Path())
}

// applied returns the file to apply, and whether it has to be written first:
// the one --config names, or one made from state.
func (a *app) applied(ctx context.Context, e engineService, config string) (*desired.File, bool, error) {
	if config == "" {
		return a.desiredFile(ctx, e)
	}

	f, err := a.desired.ReadFrom(config)
	if err != nil {
		return nil, false, err
	}

	return f, true, checkRecipes(e, f, config)
}

// installAll applies each entry and returns what failed. The engine puts
// back an instance that fails, but for a hook that failed on one that was
// there, and the next one runs. A canceled apply stops before the next.
//
// The environment's secrets go to every entry. The engine takes one only for
// a secret an instance has yet to make, so a value meant for another app
// never fails one that is installed.
func (a *app) installAll(ctx context.Context, out *printer, e engineService, f *desired.File) []error {
	var failed []error

	for n, entry := range f.Instances {
		if ctx.Err() != nil {
			return append(failed, errors.Wrap(ctx.Err(), "applied none of %s", joinEntries(f.Instances[n:])))
		}

		plan, err := e.Install(ctx, request(entry, nil, secretEnv(a.environ)))
		if err != nil {
			failed = append(failed, err)

			continue
		}

		installed(out, plan)
	}

	return failed
}

// planAll prints what an apply would do. Each entry is planned against the
// machine as it is, so two new entries can show the same free port, which
// the apply gives to the first of them.
func (a *app) planAll(ctx context.Context, out *printer, e engineService, f *desired.File, unlisted []state.Key) error {
	var failed []error

	for _, entry := range f.Instances {
		plan, err := e.Plan(ctx, request(entry, nil, secretEnv(a.environ)))
		if err != nil {
			failed = append(failed, err)

			continue
		}

		if err := out.instancePlan(plan); err != nil {
			return err
		}
	}

	if len(failed) > 0 && len(unlisted) > 0 {
		return errors.Join(append(failed, a.keptUnlisted(unlisted))...)
	}

	for _, key := range unlisted {
		if err := out.remove(key); err != nil {
			return err
		}
	}

	return errors.Join(failed...)
}

// unlisted returns the instances state has and the file does not list, in
// the order of state.
func unlisted(f *desired.File, statuses []engine.Status) []state.Key {
	var keys []state.Key

	for _, status := range statuses {
		if _, listed := f.Find(status.Instance.Key); !listed {
			keys = append(keys, status.Instance.Key)
		}
	}

	return keys
}

func joinEntries(entries []desired.Instance) string {
	keys := make([]state.Key, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.Key())
	}

	return joinKeys(keys)
}

func joinKeys(keys []state.Key) string {
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		names = append(names, key.String())
	}

	return strings.Join(names, ", ")
}
