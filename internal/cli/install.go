package cli

import (
	"cmp"
	"context"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

const installLong = `Install an app, or change one that is installed.

The app runs as the owner, under systemd. A second instance of an app needs a
name of its own. An app that comes as a package of the distro, such as nginx,
is installed once for the machine: it takes no --owner, --name, --version or
--url, and gets the version the release ships.

An app that also comes as a container image runs in a container with
--source image, which needs Podman: brrito install podman. The container is
on the machine's own network and runs under systemd, as brrito-<name>.service,
like any other instance. It sees the app's config directory and one directory
with the owner's data, at the path it has on the machine: the owner's home,
or the one --set data_root names. An instance stays on the source it was
installed from. To move one, remove it and install it with the other source,
which keeps its config directory.

An app that brrito can compile is built on this machine with --source build,
from the sources the recipe pins by their sha256, in a container with no
network or, with --set builder=host, on the machine against the release's own
libraries. With no builder set it is the first the recipe lists that this
machine can run, and the instance stays on it. Every .patch file in
/etc/brrito/patches/<name>/<source>/ is applied to that source before the
build, in name order, where <name> is the instance's and a file straight in
/etc/brrito/patches/<name>/ is for the source named after the recipe. --set
patches=<directory> names another directory, which two instances can share.
The build comes before anything else changes: one that fails, as on a patch
that no longer applies, leaves the app running as it was. A change to the
patches is a change to the instance, which the next install, apply or repair
builds, and brrito doctor reports.

An install that fails puts back everything it changed, short of removing a
package it installed, which it leaves to apt autoremove. One exception is a
hook that fails on an instance that was installed before: the rest of the
change stays, and the next install or repair runs the hook again.

The flags go into the instance's entry in /etc/brrito/brrito.toml, which brrito
apply reads, and the entry is what brrito installs. So an instance keeps the
--version, --url and --set it was given until another install changes them.

--version takes a version, a line of versions such as 5.3, or latest. A new
app gets the newest version within it, and with no --version the newest there
is. An installed app keeps the version it runs while --version allows it, and
brrito upgrade moves it to a newer one. So --version 5.3 keeps an app on the 5.3
releases, a full version keeps it on that one, and latest lifts the limit.

--url installs a build of your own in place of one the recipe pins, from an
https URL or an absolute path on this machine. It needs --sha256, and the
build has to come as the recipe's builds do: a .tar.gz for autobrr, the
program itself for qBittorrent. The instance keeps the build until --url names
another one or --version picks one the recipe pins.

Secrets, such as qBittorrent's web UI password, are made at the first install
and kept for root, and brrito secret prints them. To give one yourself, put it
in a file for --secret-file, or in the environment as BRRITO_SECRET_<NAME>, as
BRRITO_SECRET_WEBUI_PASSWORD for webui_password. sudo leaves the environment
behind unless --preserve-env names the variable. A secret is never an
argument, which every user can read in ps. An instance keeps its secrets as
they are.`

func CommandInstall(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "install <recipe>",
		Short: "Install an app, or change one that is installed",
		Long:  installLong,
		Example: `  brrito install autobrr --owner ze0s
  brrito install autobrr --owner ze0s --name autobrr2 --set port=7475
  brrito install qbittorrent --owner ze0s --version 5.3.0 --set libtorrent=1.2
  brrito install sonarr --owner ze0s --version 4
  brrito install qbittorrent --owner ze0s --url /root/qbittorrent-nox --sha256 <sha256> --version 5.3.1-own
  brrito install qbittorrent --owner ze0s --secret-file webui_password=/root/qbittorrent-password
  brrito install autobrr --owner ze0s --source image --set data_root=/mnt/media
  brrito install qbittorrent --owner ze0s --name qbittorrent-racing --source build --set builder=host
  brrito install autobrr --owner ze0s --dry-run
  brrito install nginx`,
		Args: cobra.ExactArgs(1),
	}

	var (
		owner   string
		name    string
		source  string
		version string
		url     string
		sha256  string
		sets    []string
		secrets []string
		dryRun  bool
		output  string
	)

	command.Flags().StringVar(&owner, "owner", "", "user the app runs as (default: the user who ran sudo, and none for an app from a package)")
	command.Flags().StringVar(&name, "name", "", "instance name (default: the recipe's name)")
	command.Flags().StringVar(&source, "source", "", "what the app is installed from, such as prebuilt, image, which runs it in a container, or build, which compiles it here (default: the one it was installed from, or the recipe's default)")
	command.Flags().StringVar(&version, "version", "", "version to install and to keep to: a version, a line such as 5.3, or latest (default: the one installed, or the newest built for the variants), or with --url a name for the build (default: the name the build has, or custom)")
	command.Flags().StringVar(&url, "url", "", "install the build at this https URL or absolute path, in place of the recipe's")
	command.Flags().StringVar(&sha256, "sha256", "", "sha256 of the build --url names")
	command.Flags().StringArrayVar(&sets, "set", nil, "set an input or a variant as name=value, once per name")
	command.Flags().StringArrayVar(&secrets, "secret-file", nil, "give a secret as name=path, of a file that holds it, once per name")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "print what would change and change nothing")
	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, args []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		set, err := parseSet(sets)
		if err != nil {
			return err
		}

		given, err := readSecretFiles(secrets)
		if err != nil {
			return err
		}

		req := engine.Request{
			Recipe:    args[0],
			Owner:     owner,
			Name:      name,
			Source:    source,
			Version:   version,
			Set:       set,
			URL:       url,
			SHA256:    sha256,
			Secrets:   given,
			SecretEnv: secretEnv(a.environ),
		}

		return a.install(cmd.Context(), out, req, dryRun)
	}

	return command
}

// install folds the request into the instance's entry in brrito.toml, writes
// the file and applies the entry. The entry is what the engine gets, so an
// instance installed with --version or --url keeps it through a later
// install that names neither.
func (a *app) install(ctx context.Context, out *printer, req engine.Request, dryRun bool) error {
	e, err := a.engine()
	if err != nil {
		return err
	}

	if req.Owner, err = a.owner(e, req); err != nil {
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

	before := &desired.File{Instances: slices.Clone(f.Instances)}

	entry, err := f.Ask(asked(req))
	if err != nil {
		return errors.Wrap(err, "could not add instance to %s", a.desired.Path())
	}

	req = request(entry, req.Secrets, req.SecretEnv)

	if dryRun {
		plan, err := e.Plan(ctx, req)
		if err != nil {
			return err
		}

		return out.plan(plan)
	}

	// The file goes first. A kill before the apply ends leaves it ahead of
	// the machine, and the next apply carries on. A file the install leaves
	// as it was is not written, and keeps its comments.
	write := made || !before.Equal(f)
	if write {
		if err := a.writeAsked(ctx, e, req, f); err != nil {
			return err
		}
	}

	e.OnEvent(out.event)

	// A hook that failed on an instance that was there leaves the rest of
	// the apply in place, which the file then says.
	plan, err := e.Install(ctx, req)
	if _, kept := errors.AsType[*engine.HookError](err); err != nil && write && !kept {
		return a.restoreDesired(err, before)
	}

	if err != nil {
		return err
	}

	installed(out, plan)

	routeHint(ctx, out, e, plan)

	return nil
}

// writeAsked writes the file that holds the entry of an install, once the
// engine has planned the request. What the engine refuses of it, such as a
// version the recipe does not have, is refused before the write. A file put
// back after the refusal would lose its comments, and a machine that had
// none would keep the one made for the install.
func (a *app) writeAsked(ctx context.Context, e engineService, req engine.Request, f *desired.File) error {
	if _, err := e.Plan(ctx, req); err != nil {
		return err
	}

	return a.desired.Write(f)
}

// routeHint says that the apps with a route need an apply to get one from
// the proxy an install brought. An install changes the one instance it
// names, and the routes belong to the others.
func routeHint(ctx context.Context, out *printer, e engineService, plan *engine.Plan) {
	if !plan.StartsProxy() {
		return
	}

	if apps := routed(ctx, e); len(apps) > 0 {
		out.line("brrito apply routes %s through %s", strings.Join(apps, " and "), plan.Instance.Name)
	}
}

// routed names the instances on the machine whose recipes declare a route.
// One that cannot be read is left out: this only words a hint.
func routed(ctx context.Context, e engineService) []string {
	statuses, err := e.List(ctx)
	if err != nil {
		return nil
	}

	var names []string

	for _, status := range statuses {
		if r, err := e.Recipe(status.Instance.Recipe); err == nil && r.Route != nil {
			names = append(names, status.Instance.Name)
		}
	}

	return names
}

// owner is who the instance of a request belongs to: the user --owner names,
// or else the one who ran sudo. An app that is installed once for the machine
// has no owner, so nobody stands in for the --owner it was not given. A
// recipe brrito does not have is the engine's to refuse.
//
// What such an app refuses of a request, whatever the machine holds, is
// refused here: before the file is read, and so before it is written.
func (a *app) owner(e engineService, req engine.Request) (string, error) {
	if r, err := e.Recipe(req.Recipe); err == nil && r.Machine() {
		if err := desired.CheckEntry(r, asked(req)); err != nil {
			return "", err //nolint:wrapcheck // The refusal names the recipe and says all there is.
		}

		return req.Owner, nil
	}

	// brrito never guesses who an app belongs to.
	owner := cmp.Or(req.Owner, a.sudoUser)
	if owner == "" {
		return "", errors.Invalid("no owner: name the user the app runs as with --owner")
	}

	return owner, nil
}

// installed says what an apply of one instance did, and where its secrets
// and its web UI are.
func installed(out *printer, plan *engine.Plan) {
	applied(out, plan)
	secretHint(out, plan)

	if plan.Route != "" {
		out.line("%s is served at %s", plan.Instance.Name, plan.Route)
	}
}

// applied says what an apply of one instance did.
func applied(out *printer, plan *engine.Plan) {
	if plan.Changes() {
		out.line("%s is installed", label(plan.Instance))
	} else {
		out.line("%s is up to date", label(plan.Instance))
	}
}

// secretHint names the command that prints an instance's secrets. The output
// may end up in a log, so it never holds a value.
func secretHint(out *printer, plan *engine.Plan) {
	if len(plan.Secrets) > 0 {
		out.line("brrito secret %s prints its %s", plan.Instance.Name, strings.Join(plan.Secrets, " and "))
	}
}

// maxSecretSize is the most a file given with --secret-file may hold. A
// secret is a line, and a larger file is the wrong one.
const maxSecretSize = 4096

// readSecretFiles reads the --secret-file flags, each a name=path pair. A
// file holds the secret on one line, and the line break at its end is no
// part of it. No error says what a file holds.
func readSecretFiles(flags []string) (map[string]string, error) {
	secrets := make(map[string]string, len(flags))

	for _, flag := range flags {
		name, path, ok := strings.Cut(flag, "=")
		if !ok || name == "" || path == "" {
			return nil, errors.Invalid("invalid --secret-file '%s': must be name=path", flag)
		}

		if _, ok := secrets[name]; ok {
			return nil, errors.Invalid("invalid --secret-file '%s': '%s' is given twice", flag, name)
		}

		value, err := readSecretFile(path)
		if err != nil {
			return nil, errors.Wrap(err, "could not read secret '%s'", name)
		}

		secrets[name] = value
	}

	return secrets, nil
}

func readSecretFile(path string) (string, error) {
	// A file that is not there is bad input, as a --config that is not
	// there is. Any other error reading it is a failure.
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errors.MarkInvalid(errors.Wrap(err, "could not open secret file"))
	}

	if err != nil {
		return "", errors.Wrap(err, "could not open secret file")
	}

	defer f.Close()

	// A pipe, such as <(...), is fine, and a directory is the wrong path.
	if info, err := f.Stat(); err == nil && info.IsDir() {
		return "", errors.Invalid("secret file %s is a directory", path)
	}

	// A pipe or a device could go on without end, so the read stops one byte
	// past the most a secret may hold.
	data, err := io.ReadAll(io.LimitReader(f, maxSecretSize+1))
	if err != nil {
		return "", errors.Wrap(err, "could not read secret file: %s", path)
	}

	if len(data) > maxSecretSize {
		return "", errors.Invalid("secret file %s holds more than %d bytes", path, maxSecretSize)
	}

	value := strings.TrimSuffix(string(data), "\n")

	return strings.TrimSuffix(value, "\r"), nil
}

// secretEnv returns the secrets the environment gives, by name. A variable
// whose name is not BRRITO_SECRET_ and a secret's name in capitals is no
// secret's.
func secretEnv(environ []string) map[string]string {
	secrets := make(map[string]string)

	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")

		rest, ok := strings.CutPrefix(key, engine.SecretEnvPrefix)
		if !ok || rest == "" {
			continue
		}

		name := strings.ToLower(rest)
		if engine.SecretEnv(name) == key {
			secrets[name] = value
		}
	}

	return secrets
}

// parseSet reads the --set flags, each a name=value pair. A value may hold
// an equals sign of its own.
func parseSet(sets []string) (map[string]string, error) {
	values := make(map[string]string, len(sets))

	for _, set := range sets {
		name, value, ok := strings.Cut(set, "=")
		if !ok || name == "" {
			return nil, errors.Invalid("invalid --set '%s': must be name=value", set)
		}

		if _, ok := values[name]; ok {
			return nil, errors.Invalid("invalid --set '%s': '%s' is set twice", set, name)
		}

		values[name] = value
	}

	return values, nil
}
