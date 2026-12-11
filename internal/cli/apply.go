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

An instance that fails is put back as it was, and the others still run. The
removes then wait for a run in which every instance applies, so that a typo in
a name never takes an app away.

With no bale.toml yet, bale writes one from what is installed. --config checks
another file, writes it as /etc/bale/bale.toml and applies it.

The environment gives secrets, as BALE_SECRET_<NAME>, to the instances an
apply creates. An instance that is installed keeps its secrets.`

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
  libtorrent = "1.2"`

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

	recorded := make(map[state.Key]struct{}, len(statuses))
	for _, status := range statuses {
		recorded[status.Instance.Key] = struct{}{}
	}

	unlisted := unlisted(f, statuses)

	if dryRun {
		return a.planAll(ctx, out, e, f, recorded, unlisted)
	}

	if write {
		if err := a.desired.Write(f); err != nil {
			return err
		}
	}

	e.OnEvent(out.event)

	failed := a.installAll(ctx, out, e, f, recorded)
	if len(failed) > 0 && len(unlisted) > 0 {
		failed = append(failed, errors.New("removed none of %s, which %s does not list, since an instance failed", joinKeys(unlisted), a.desired.Path()))

		return errors.Join(failed...)
	}

	for _, key := range unlisted {
		if err := e.Remove(ctx, key, false); err != nil {
			failed = append(failed, err)

			continue
		}

		out.line("%s is removed", key)
	}

	return errors.Join(failed...)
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

	return f, true, nil
}

// installAll applies each entry and returns what failed. The engine puts
// back an instance that fails, but for a hook that failed on one that was
// there, and the next one runs.
func (a *app) installAll(ctx context.Context, out *printer, e engineService, f *desired.File, recorded map[state.Key]struct{}) []error {
	var failed []error

	for _, entry := range f.Instances {
		plan, err := e.Install(ctx, request(entry, nil, a.secretEnvFor(entry, recorded)))
		if err != nil {
			failed = append(failed, err)

			continue
		}

		installed(out, plan)
	}

	return failed
}

// planAll prints what an apply would do.
func (a *app) planAll(ctx context.Context, out *printer, e engineService, f *desired.File, recorded map[state.Key]struct{}, unlisted []state.Key) error {
	var failed []error

	for _, entry := range f.Instances {
		plan, err := e.Plan(ctx, request(entry, nil, a.secretEnvFor(entry, recorded)))
		if err != nil {
			failed = append(failed, err)

			continue
		}

		if err := out.instancePlan(plan); err != nil {
			return err
		}
	}

	for _, key := range unlisted {
		if err := out.remove(key); err != nil {
			return err
		}
	}

	return errors.Join(failed...)
}

// secretEnvFor gives the environment's secrets to an instance the apply
// creates. One that is installed keeps its secrets, and a value the
// environment holds for another app would only fail it.
func (a *app) secretEnvFor(entry desired.Instance, recorded map[state.Key]struct{}) map[string]string {
	if _, ok := recorded[entry.Key()]; ok {
		return nil
	}

	return secretEnv(a.environ)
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

func joinKeys(keys []state.Key) string {
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		names = append(names, key.String())
	}

	return strings.Join(names, ", ")
}
