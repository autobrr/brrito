package cli

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

const applyLong = `Make the machine match /etc/brrito/brrito.toml.

Each instance the file lists is installed as brrito install installs it, in the
order of the file. An instance the file does not list is removed, and its
config and data stay. An apply with nothing to change changes nothing, so it
can run again.

An instance that fails is put back as it was, and the others still run. A
hook that fails on an instance that was installed before leaves the rest of
its change in place, and runs again at the next apply. The removes wait for a
run in which every instance applies, so that a typo in a name never takes an
app away. So an instance that takes the port or the name of one the file
drops needs a brrito remove of that one first. Ctrl-C stops the apply before the
next instance, and before its removes.

With no brrito.toml yet, brrito writes one from what is installed. --config checks
another file, writes it as /etc/brrito/brrito.toml and applies it. A file whose
removes brrito would refuse, for what another instance requires, is refused
before it is written, and nothing of it is applied. A dry run plans
each instance against the machine as it is, so two new instances can show the
same free port.

The environment gives secrets, as BRRITO_SECRET_<NAME>, that an instance does
not have yet. An instance keeps the secrets it has, through a remove without
--purge too.

brrito apply exits 2 when every instance that failed was refused for what the
file asks, such as a version the recipe does not have, and 1 when any failed
on the machine. The instances that applied stay applied either way.`

const applyExample = `  brrito apply
  brrito apply --dry-run
  brrito apply --config /root/brrito.toml

  # /etc/brrito/brrito.toml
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
		Short:   "Make the machine match brrito.toml",
		Long:    applyLong,
		Example: applyExample,
		Args:    cobra.NoArgs,
	}

	var (
		config string
		dryRun bool
		output string
	)

	command.Flags().StringVar(&config, "config", "", "apply this file, which becomes /etc/brrito/brrito.toml")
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

	_, err = a.applyFile(ctx, out, e, applying{
		file:   f,
		name:   cmp.Or(config, a.desired.Path()),
		write:  write,
		dryRun: dryRun,
		done:   installed,
	})

	return err
}

// applying is one apply of a file that is read and checked.
type applying struct {
	file *desired.File
	// name is what an error calls the file.
	name string
	// write is set for a file that is not the one on disk, which the apply
	// writes ahead of its first install.
	write bool
	// dryRun prints what the apply would do, and changes nothing.
	dryRun bool
	// done says what the apply of one instance did.
	done func(out *printer, plan *engine.Plan)
}

// applyFile makes the machine match a file. It is the part of brrito apply that
// comes after reading the file, which brrito init runs with the file its
// answers made. The caller holds the lock on the file, but for a dry run.
//
// It returns the plan of each instance it applied, or with dryRun of each it
// could plan.
func (a *app) applyFile(ctx context.Context, out *printer, e engineService, run applying) ([]*engine.Plan, error) {
	statuses, err := e.List(ctx)
	if err != nil {
		return nil, err
	}

	// An entry that provides what another needs goes ahead of it. The file
	// stays as it was written.
	entries, err := desired.Ordered(run.file.Instances, e.Recipe, ranFrom(e, statuses))
	if err != nil {
		return nil, errors.Wrap(err, "invalid %s", run.name)
	}

	unlisted := unlisted(e, run.file, statuses)

	// A proxy the file drops for another goes ahead of the installs. The
	// two take the same ports, and the engine installs no second one.
	swapped, unlisted := swappedProxies(e, entries, statuses, unlisted)

	if run.dryRun {
		return a.planAll(ctx, out, e, entries, swapped, unlisted)
	}

	// Nothing is changed for a proxy the engine refuses: the one the
	// machine has would be gone by the time the install said so.
	if err := a.planIncoming(ctx, e, entries, swapped); err != nil {
		return nil, err
	}

	if run.write {
		// A remove the engine refuses would fail every apply of the file, so
		// a file that is not the machine's yet does not become it. The
		// installs wait too: applied, they would be instances the file on
		// the machine does not list, and the next apply would remove them.
		if err := checkRemoves(e, swapped, unlisted); err != nil {
			return nil, errors.Join(err, errors.Invalid("applied none of %s, and %s stays as it was", run.name, a.desired.Path()))
		}

		if err := a.desired.Write(run.file); err != nil {
			return nil, err
		}
	}

	e.OnEvent(out.event)

	// The proxy takes the routes of its apps with it, and each app gets
	// its route from the next one when it is applied below. A hook that
	// failed on one of those apps leaves the proxy removed all the same.
	failed := a.removeAll(ctx, out, e, swapped)
	if !removedAll(failed) {
		return nil, errors.Join(append(failed, errors.Invalid("applied none of %s, since %s is still there", joinEntries(entries), joinKeys(swapped)))...)
	}

	plans, later := a.installAll(ctx, out, e, entries, proxyLeaves(e, statuses, unlisted), run.done)

	failed = append(failed, later...)
	if len(failed) > 0 && len(unlisted) > 0 {
		return plans, errors.Join(append(failed, a.keptUnlisted(unlisted))...)
	}

	return plans, errors.Join(append(failed, a.removeAll(ctx, out, e, unlisted)...)...)
}

// planIncoming plans the proxy that takes the place of the ones in swapped,
// as if those were gone, and returns what the engine refuses of it: an
// input that is no domain, a version the lock does not have. A dry run
// shows the same error.
//
// What only the install finds, such as a unit that does not start, still
// leaves the machine with no proxy until the next apply. brrito does not put
// the old one back, since the two take the same ports.
func (a *app) planIncoming(ctx context.Context, e engineService, entries []desired.Instance, swapped []state.Key) error {
	if len(swapped) == 0 {
		return nil
	}

	var (
		incoming []desired.Instance
		failed   []error
	)

	for n, entry := range entries {
		if r, err := e.Recipe(entry.Recipe); err != nil || r.Proxy == nil {
			continue
		}

		req := request(entry, nil, secretEnv(a.environ))
		req.Provided = providedBy(e, entries[:n], entry.Owner)
		req.Leaving = swapped

		if _, err := e.Plan(ctx, req); err != nil {
			incoming = append(incoming, entry)
			failed = append(failed, err)
		}
	}

	if len(failed) == 0 {
		return nil
	}

	// It follows from the errors before it, so it leaves the exit status
	// to them.
	return errors.Join(append(failed, errors.Invalid("kept %s, since %s cannot take its place", joinKeys(swapped), joinEntries(incoming)))...)
}

// swappedProxies splits the instances the file does not list into the
// proxies it drops for another proxy, and the rest. A proxy the file drops
// for none goes with the rest, after the installs.
func swappedProxies(e engineService, entries []desired.Instance, statuses []engine.Status, unlisted []state.Key) (swapped, rest []state.Key) {
	isProxy := func(name string) bool {
		r, err := e.Recipe(name)

		return err == nil && r.Proxy != nil
	}

	if !slices.ContainsFunc(entries, func(entry desired.Instance) bool { return isProxy(entry.Recipe) }) {
		return nil, unlisted
	}

	for _, key := range unlisted {
		installed := slices.IndexFunc(statuses, func(status engine.Status) bool { return status.Instance.Key == key })

		if installed >= 0 && isProxy(statuses[installed].Instance.Recipe) {
			swapped = append(swapped, key)
		} else {
			rest = append(rest, key)
		}
	}

	return swapped, rest
}

// checkRemoves returns what the engine refuses of the removes an apply
// makes: those of swapped ahead of the installs, and those of unlisted after
// them.
func checkRemoves(e engineService, swapped, unlisted []state.Key) error {
	gone, failed := removable(e, swapped, nil)
	_, refused := removable(e, unlisted, gone)

	return errors.Join(append(failed, refused...)...)
}

// removable asks the engine about the remove of each of keys in turn, with
// the instances in gone and the keys before it taken as removed. It returns
// gone with the keys the engine would remove, and why it refuses the rest.
func removable(e engineService, keys, gone []state.Key) ([]state.Key, []error) {
	var failed []error

	for _, key := range keys {
		if err := e.CheckRemove(key, gone); err != nil {
			failed = append(failed, err)

			continue
		}

		gone = append(gone, key)
	}

	return gone, failed
}

// removedAll reports whether every remove went through. A hook that failed
// on an app the instance served leaves the instance removed all the same.
func removedAll(failed []error) bool {
	return !slices.ContainsFunc(failed, func(err error) bool {
		_, hook := errors.AsType[*engine.HookError](err)

		return !hook
	})
}

// removeAll removes the instances the file does not list, and returns what
// failed. A canceled apply stops before the next.
func (a *app) removeAll(ctx context.Context, out *printer, e engineService, unlisted []state.Key) []error {
	var failed []error

	for n, key := range unlisted {
		if ctx.Err() != nil {
			return append(failed, errors.Wrap(ctx.Err(), "removed none of %s", joinKeys(unlisted[n:])))
		}

		// A hook that fails on an app the instance served leaves the
		// instance removed all the same.
		err := e.Remove(ctx, key, false)
		if err != nil {
			failed = append(failed, err)

			if _, hook := errors.AsType[*engine.HookError](err); !hook {
				continue
			}
		}

		out.line("%s is removed", key)
	}

	return failed
}

// proxyLeaves reports whether the apply removes a proxy, and with it the
// routes of the apps it installs first.
func proxyLeaves(e engineService, statuses []engine.Status, unlisted []state.Key) bool {
	return slices.ContainsFunc(statuses, func(status engine.Status) bool {
		if !slices.Contains(unlisted, status.Instance.Key) {
			return false
		}

		r, err := e.Recipe(status.Instance.Recipe)

		return err == nil && r.Proxy != nil
	})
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

// installAll applies each entry, and returns the plans of those that applied
// and what failed the others. The engine puts back an instance that fails,
// but for a hook that failed on one that was there, and the next one runs. A
// canceled apply stops before the next.
//
// The environment's secrets go to every entry. The engine takes one only for
// a secret an instance has yet to make, so a value meant for another app
// never fails one that is installed.
//
// unrouted is set when the apply goes on to remove the proxy. An app is
// then not said to be served at a route it is about to lose.
func (a *app) installAll(ctx context.Context, out *printer, e engineService, entries []desired.Instance, unrouted bool, done func(*printer, *engine.Plan)) ([]*engine.Plan, []error) {
	var (
		plans  []*engine.Plan
		failed []error
	)

	for n, entry := range entries {
		if ctx.Err() != nil {
			return plans, append(failed, errors.Wrap(ctx.Err(), "applied none of %s", joinEntries(entries[n:])))
		}

		plan, err := e.Install(ctx, request(entry, nil, secretEnv(a.environ)))
		if err != nil {
			failed = append(failed, err)

			continue
		}

		if unrouted {
			plan.Route = ""
		}

		done(out, plan)

		plans = append(plans, plan)
	}

	return plans, failed
}

// planAll prints what an apply would do, and returns the plans it could
// make. Each entry is planned against the machine as it is, but for what the entries ahead of it provide. Two new
// entries can so show the same free port, which the apply gives to the
// first of them.
//
// A remove the engine would refuse, for what another instance requires of
// the one to go, is an error here as it is in the apply.
//
// swapped are the proxies the apply removes ahead of the installs, for the
// proxy that takes their place, and unlisted the rest it removes after.
func (a *app) planAll(ctx context.Context, out *printer, e engineService, entries []desired.Instance, swapped, unlisted []state.Key) ([]*engine.Plan, error) {
	plans, failed := a.plans(ctx, e, entries, swapped)

	gone, refused := removable(e, swapped, nil)
	failed = append(failed, refused...)

	// An apply that fails an entry removes nothing.
	if len(failed) == 0 {
		gone, refused = removable(e, unlisted, gone)
		failed = append(failed, refused...)
	} else if len(unlisted) > 0 {
		failed = append(failed, a.keptUnlisted(unlisted))
	}

	// The remove of a proxy takes the routes it serves away first, which
	// the plans of those apps then show.
	if len(gone) > len(swapped) {
		if after, err := a.plans(ctx, e, entries, gone); len(err) == 0 {
			plans = after
		}
	}

	for _, plan := range plans {
		if err := out.instancePlan(plan); err != nil {
			return plans, err
		}
	}

	for _, key := range gone {
		if err := out.remove(key); err != nil {
			return plans, err
		}
	}

	return plans, errors.Join(failed...)
}

// plans plans every entry, as if the instances in leaving were about to be
// removed. It returns the plans it could make and what failed the others.
func (a *app) plans(ctx context.Context, e engineService, entries []desired.Instance, leaving []state.Key) ([]*engine.Plan, []error) {
	var (
		plans  []*engine.Plan
		failed []error
	)

	for n, entry := range entries {
		req := request(entry, nil, secretEnv(a.environ))
		req.Provided = providedBy(e, entries[:n], entry.Owner)
		req.Ahead = aheadOf(e, entries[:n], entry.Owner)
		req.Proxy = proxyAmong(e, entries[:n])
		req.Leaving = leaving

		plan, err := e.Plan(ctx, req)
		if err != nil {
			failed = append(failed, err)

			continue
		}

		plans = append(plans, plan)
	}

	return plans, failed
}

// providedBy names what the entries provide to an instance of owner. A dry
// run plans an entry as if the ones ahead of it were applied, as far as what
// they provide goes.
func providedBy(e engineService, entries []desired.Instance, owner string) []string {
	var provided []string

	for _, entry := range entries {
		if entry.Owner != "" && entry.Owner != owner {
			continue
		}

		if r, err := e.Recipe(entry.Recipe); err == nil {
			provided = append(provided, r.Provides...)
		}
	}

	return provided
}

// aheadOf returns the entries of an owner by name, with what the recipe of
// each provides, for an entry of the same owner that names one of them as
// the instance it drives.
func aheadOf(e engineService, entries []desired.Instance, owner string) map[string][]string {
	ahead := make(map[string][]string)

	for _, entry := range entries {
		if entry.Owner != owner {
			continue
		}

		if r, err := e.Recipe(entry.Recipe); err == nil {
			ahead[entry.Key().Name] = r.Provides
		}
	}

	return ahead
}

// proxyAmong names the recipe of the proxy among the entries, or none.
func proxyAmong(e engineService, entries []desired.Instance) string {
	for _, entry := range entries {
		if r, err := e.Recipe(entry.Recipe); err == nil && r.Proxy != nil {
			return r.Name
		}
	}

	return ""
}

// ranFrom names the kind of source each installed instance runs from. One
// whose recipe brrito no longer has keeps what state records of it.
func ranFrom(e engineService, statuses []engine.Status) map[state.Key]string {
	ran := make(map[state.Key]string, len(statuses))

	for _, status := range statuses {
		ran[status.Instance.Key] = status.Instance.Source

		if r, err := e.Recipe(status.Instance.Recipe); err == nil {
			ran[status.Instance.Key] = r.RanFrom(status.Instance.Source)
		}
	}

	return ran
}

// unlisted returns the instances state has and the file does not list, in
// the order a remove takes them: that of state, but for an instance that
// needs what another provides, which goes before that one. Instances that
// each need the other have no such order and keep that of state, and the
// engine lets either of them go.
func unlisted(e engineService, f *desired.File, statuses []engine.Status) []state.Key {
	var instances []desired.Instance

	for _, status := range statuses {
		if _, listed := f.Find(status.Instance.Key); !listed {
			key := status.Instance.Key

			instances = append(instances, desired.Instance{Recipe: status.Instance.Recipe, Owner: key.Owner, Name: key.Name})
		}
	}

	// An order to install them in, read from its end.
	slices.Reverse(instances)

	ordered, err := desired.Ordered(instances, e.Recipe, ranFrom(e, statuses))
	if err != nil {
		ordered = instances
	}

	slices.Reverse(ordered)

	keys := make([]state.Key, 0, len(ordered))
	for _, instance := range ordered {
		keys = append(keys, instance.Key())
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
