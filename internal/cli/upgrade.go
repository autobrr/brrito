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

const upgradeLong = `Move installed apps to the newest version this brrito pins.

With no name every installed app that /etc/brrito/brrito.toml lists is upgraded,
and with names only those. An app moves to the newest version its entry in
the file allows, and never to an older one: an entry that would move the app
down is refused, and brrito install --version is what moves one down.

The entry's version is the limit. With none, or with latest, the app takes
the newest version there is. A line such as 5.1 keeps it on the newest 5.1,
and a full version such as 5.1.2 keeps it where it is. brrito install --version
changes the limit. A newer brrito pins newer versions, and no other command
moves an app to one: install, apply and repair keep the version an app runs
while its entry allows it.

The app stops while brrito copies the files its recipe names as data, such as
its database, and starts on the new version. When it does not come up, brrito
puts back the version before and those files, as they were.

An app that runs a build of your own, from --url, is left alone, and so is
one that comes as a package, which apt upgrades. An app that fails is put
back and the others still run. What else an app's entry asks for is applied
with the upgrade, as brrito apply does.

With --output=json the events of each app are followed by its plan, which
names the version it ran and the one it runs now. An app the upgrade leaves
out has neither.`

func CommandUpgrade(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "upgrade [name...]",
		Short: "Move installed apps to the newest version brrito pins",
		Long:  upgradeLong,
		Example: `  brrito upgrade
  brrito upgrade sonarr autobrr
  brrito upgrade --dry-run`,
	}

	var (
		dryRun bool
		output string
	)

	command.Flags().BoolVar(&dryRun, "dry-run", false, "print what would change and change nothing")
	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, args []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		return a.upgrade(cmd.Context(), out, args, dryRun)
	}

	return command
}

func (a *app) upgrade(ctx context.Context, out *printer, names []string, dryRun bool) error {
	e, err := a.engine()
	if err != nil {
		return err
	}

	unlock, err := a.lockDesired(dryRun)
	if err != nil {
		return err
	}

	defer unlock()

	f, made, err := a.desiredFile(ctx, e)
	if err != nil {
		return err
	}

	entries, err := a.upgradable(ctx, out, e, f, names)
	if err != nil {
		return err
	}

	if !dryRun {
		if made {
			if err := a.desired.Write(f); err != nil {
				return err
			}
		}

		e.OnEvent(out.event)
	}

	var failed []error

	for n, entry := range entries {
		if ctx.Err() != nil {
			return errors.Join(append(failed, errors.Wrap(ctx.Err(), "upgraded none of %s", joinEntries(entries[n:])))...)
		}

		req := request(entry, nil, secretEnv(a.environ))
		req.Upgrade = true

		if err := a.upgradeOne(ctx, out, e, req, dryRun); err != nil {
			failed = append(failed, err)
		}
	}

	return errors.Join(failed...)
}

// upgradeOne upgrades one instance, or with dryRun prints what that would
// do.
func (a *app) upgradeOne(ctx context.Context, out *printer, e engineService, req engine.Request, dryRun bool) error {
	if dryRun {
		plan, err := e.Plan(ctx, req)
		if err != nil {
			return err
		}

		if err := out.instancePlan(plan); err != nil {
			return err
		}

		heldBack(out, a.desired.Path(), plan)

		return nil
	}

	plan, err := e.Install(ctx, req)
	if err != nil {
		return err
	}

	// After the events of the apply, a program gets the plan that was
	// applied: the version before and after, and what holds the app back.
	if out.json {
		return out.value(newPlanJSON(plan))
	}

	name := plan.Instance.String()

	switch {
	case plan.Running != plan.Instance.Version:
		out.line("%s is moved from %s to %s", name, plan.Running, plan.Instance.Version)
	case plan.Changes():
		out.line("%s stays on %s, and is changed as %s asks", name, plan.Instance.Version, a.desired.Path())
	default:
		out.line("%s is up to date on %s", name, plan.Instance.Version)
	}

	heldBack(out, a.desired.Path(), plan)

	return nil
}

// heldBack says that a newer version exists than the entry of an instance
// allows. Nothing else would tell why an upgrade left the app where it is.
func heldBack(out *printer, path string, plan *engine.Plan) {
	if plan.HeldFrom != "" {
		out.line("%s is held from %s by its version in %s", plan.Instance.String(), plan.HeldFrom, path)
	}
}

// upgradable returns the entries an upgrade applies, in the order an apply
// takes them: those of the names, or of every instance. It says why it
// leaves one out, and it refuses a name it cannot upgrade.
func (a *app) upgradable(ctx context.Context, out *printer, e engineService, f *desired.File, names []string) ([]desired.Instance, error) {
	statuses, err := e.List(ctx)
	if err != nil {
		return nil, err
	}

	installed := make(map[state.Key]state.Instance, len(statuses))
	for _, status := range statuses {
		installed[status.Instance.Key] = status.Instance
	}

	named, err := a.named(e, f, names)
	if err != nil {
		return nil, err
	}

	ordered, err := desired.Ordered(f.Instances, e.Recipe, ranFrom(e, statuses))
	if err != nil {
		return nil, errors.Wrap(err, "invalid %s", a.desired.Path())
	}

	var entries []desired.Instance

	for _, entry := range ordered {
		key := entry.Key()

		if len(names) > 0 && !slices.Contains(named, key) {
			continue
		}

		instance, ok := installed[key]

		switch r, err := e.Recipe(entry.Recipe); {
		case !ok:
			out.line("%s is not installed, and brrito apply installs it", key)
		case err == nil && r.Packaged():
			out.line("%s comes as a package, which apt upgrades", key)
		case instance.URL != "" || entry.URL != "":
			out.line("%s runs a build of your own, which only --url or --version changes", key)
		default:
			entries = append(entries, entry)
		}
	}

	if len(names) == 0 {
		a.unlisted(out, f, statuses)
	}

	return entries, nil
}

// unlisted says which installed apps the file does not list. Those are the
// ones the next apply removes, and an upgrade is no way around that.
func (a *app) unlisted(out *printer, f *desired.File, statuses []engine.Status) {
	for _, status := range statuses {
		if _, listed := f.Find(status.Instance.Key); !listed {
			out.line("%s is not in %s, and is left as it is", status.Instance.Key, a.desired.Path())
		}
	}
}

// named returns the instances the names stand for. Each has to be installed
// and in the file: an instance the file does not list is one the next apply
// removes.
func (a *app) named(e engineService, f *desired.File, names []string) ([]state.Key, error) {
	keys := make([]state.Key, 0, len(names))

	for _, name := range names {
		key, err := e.Find(name)
		if err != nil {
			return nil, err
		}

		if _, listed := f.Find(key); !listed {
			return nil, errors.Invalid("instance %s is not in %s: brrito install adds it", key, a.desired.Path())
		}

		keys = append(keys, key)
	}

	return keys, nil
}
