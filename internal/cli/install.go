package cli

import (
	"cmp"
	"context"
	"strings"

	"github.com/autobrr/bale/internal/engine"
	"github.com/autobrr/bale/pkg/errors"

	"github.com/spf13/cobra"
)

func CommandInstall(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "install <recipe>",
		Short: "Install an app, or change one that is installed",
		Long: `Install an app, or change one that is installed.

The app runs as the owner, under systemd. A second instance of an app needs a
name of its own. An install that fails puts back everything it changed.

--url installs a build of your own in place of one the recipe pins, from an
https URL or an absolute path on this machine. It needs --sha256, and the
build has to come as the recipe's builds do: a .tar.gz for autobrr, the
program itself for qBittorrent. The instance keeps the build until --url names
another one or --version picks one the recipe pins.`,
		Example: `  bale install autobrr --owner ze0s
  bale install autobrr --owner ze0s --name autobrr2 --set port=7475
  bale install qbittorrent --owner ze0s --version 5.3.0 --set libtorrent=1.2
  bale install qbittorrent --owner ze0s --url /root/qbittorrent-nox --sha256 <sha256> --version 5.3.1-own
  bale install autobrr --owner ze0s --dry-run`,
		Args: cobra.ExactArgs(1),
	}

	var (
		owner   string
		name    string
		version string
		url     string
		sha256  string
		sets    []string
		dryRun  bool
		output  string
	)

	command.Flags().StringVar(&owner, "owner", "", "user the app runs as (default: the user who ran sudo)")
	command.Flags().StringVar(&name, "name", "", "instance name (default: the recipe's name)")
	command.Flags().StringVar(&version, "version", "", "version to install (default: the one installed, or the newest built for the variants), or with --url a name for the build (default: the name the build has, or custom)")
	command.Flags().StringVar(&url, "url", "", "install the build at this https URL or absolute path, in place of the recipe's")
	command.Flags().StringVar(&sha256, "sha256", "", "sha256 of the build --url names")
	command.Flags().StringArrayVar(&sets, "set", nil, "set an input or a variant as name=value, once per name")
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

		req := engine.Request{
			Recipe:  args[0],
			Owner:   cmp.Or(owner, a.sudoUser),
			Name:    name,
			Version: version,
			Set:     set,
			URL:     url,
			SHA256:  sha256,
		}

		// bale never guesses who an app belongs to.
		if req.Owner == "" {
			return errors.New("no owner: name the user the app runs as with --owner")
		}

		return a.install(cmd.Context(), out, req, dryRun)
	}

	return command
}

func (a *app) install(ctx context.Context, out *printer, req engine.Request, dryRun bool) error {
	e, err := a.engine()
	if err != nil {
		return err
	}

	if dryRun {
		plan, err := e.Plan(ctx, req)
		if err != nil {
			return err
		}

		return out.plan(plan)
	}

	e.OnEvent(out.event)

	plan, err := e.Install(ctx, req)
	if err != nil {
		return err
	}

	if plan.Changes() {
		out.line("%s %s is installed", plan.Instance.Key, build(plan.Instance))
	} else {
		out.line("%s %s is up to date", plan.Instance.Key, build(plan.Instance))
	}

	return nil
}

// parseSet reads the --set flags, each a name=value pair. A value may hold
// an equals sign of its own.
func parseSet(sets []string) (map[string]string, error) {
	values := make(map[string]string, len(sets))

	for _, set := range sets {
		name, value, ok := strings.Cut(set, "=")
		if !ok || name == "" {
			return nil, errors.New("invalid --set '%s': must be name=value", set)
		}

		if _, ok := values[name]; ok {
			return nil, errors.New("invalid --set '%s': '%s' is set twice", set, name)
		}

		values[name] = value
	}

	return values, nil
}
