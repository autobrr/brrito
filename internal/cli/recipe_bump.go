package cli

import (
	"cmp"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/autobrr/brrito/internal/buildinfo"
	"github.com/autobrr/brrito/internal/bump"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

// githubAPI is where brrito recipe bump asks GitHub, which tests point at
// a server of their own.
var githubAPI = bump.DefaultGitHubAPI

func CommandRecipeBump(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "bump <name | dir>",
		Short: "Pin the newest version of a recipe upstream has",
		Long: `Ask upstream, as the recipe's upstream.toml says, for a version newer than the
lock has, and pin it: each download with its sha256 and each image with its
digest, checked against every source of the hash upstream.toml names and
the publisher's signature. Versions past the keep of their track go. The
lock is written in its canonical form.

A version goes in once it has been out for the track's wait, two days
unless upstream.toml says otherwise, and once upstream has published it for
every variant and architecture. --version pins one version whatever its
age.

A recipe of this brrito is only looked at with --dry-run: name its
directory, such as ./recipes/sonarr, to write its lock. A directory with no
versions.lock yet gets one with the newest version.

The signature checks run cosign and gh. Without them a bump of a recipe
whose publisher signs is refused, unless --no-verify, and then nothing
checks the signatures, the pull request's CI included.

The sources of a build are not followed yet, so a new version has no build,
and a recipe the builds repo publishes is not bumped.

GITHUB_TOKEN or GH_TOKEN, when set, is sent to GitHub's API, which then
allows more than 60 requests an hour.`,
		Example: `  brrito recipe bump ./recipes/sonarr
  brrito recipe bump sonarr --dry-run
  brrito recipe bump ./recipes/qbittorrent --version 5.3.1 --output=json`,
		Args: cobra.ExactArgs(1),
	}

	var opts bumpOptions

	addOutputFlag(command, &opts.output)
	command.Flags().StringVar(&opts.version, "version", "", "pin this version, whatever its age")
	command.Flags().BoolVar(&opts.dryRun, "dry-run", false, "write nothing")
	command.Flags().BoolVar(&opts.noVerify, "no-verify", false, "skip the signature checks, which then nothing makes")

	command.RunE = func(cmd *cobra.Command, args []string) error {
		return runRecipeBump(cmd, a, args[0], opts)
	}

	return command
}

type bumpOptions struct {
	output   string
	version  string
	dryRun   bool
	noVerify bool
}

func runRecipeBump(cmd *cobra.Command, a *app, arg string, opts bumpOptions) error {
	out, err := newPrinter(cmd.OutOrStdout(), opts.output)
	if err != nil {
		return err
	}

	targets, err := lintTargets(a.recipes, []string{arg}, false)
	if err != nil {
		return err
	}

	target := targets[0]

	if target.target.Dir == "" && !opts.dryRun {
		return errors.Invalid("bump writes the lock of a recipe on disk: name its directory, such as ./recipes/%s, or look with --dry-run", target.target.Name)
	}

	// Downloads are kept here while gh and cosign check them.
	workDir, err := os.MkdirTemp("", "brrito-bump-")
	if err != nil {
		return errors.Wrap(err, "could not make a directory to download into")
	}

	defer os.RemoveAll(workDir)

	// A download may take as long as it needs, where lint's requests take
	// a few seconds: the client keeps its transport and drops its timeout.
	// A server that accepts the connection and then says nothing may not,
	// as for an install's downloads.
	transport := a.client.Transport
	if transport == nil {
		local := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // The default transport is an *http.Transport.
		local.ResponseHeaderTimeout = downloadHeaderTimeout
		transport = local
	}

	client := &http.Client{Transport: transport}

	bumper := bump.NewBumper(a.files, client, "brrito/"+buildinfo.Version, workDir)
	bumper.SetGitHub(githubAPI, githubToken(a.environ))

	report, err := bumper.Bump(cmd.Context(), bump.Target{Name: target.target.Name, FS: target.target.FS, Dir: target.target.Dir}, bump.Options{
		Version:  opts.version,
		DryRun:   opts.dryRun,
		NoVerify: opts.noVerify,
	})
	if err != nil {
		return err //nolint:wrapcheck // Bump names the recipe.
	}

	lock := filepath.Join(target.shown, "versions.lock")
	if target.target.Dir == "" {
		lock = ""
	}

	return out.bump(report, lock)
}

// githubToken is the token gh and Actions give, of the environment.
func githubToken(environ []string) string {
	var gh, actions string

	for _, kv := range environ {
		switch key, value, _ := strings.Cut(kv, "="); key {
		case "GH_TOKEN":
			gh = value
		case "GITHUB_TOKEN":
			actions = value
		}
	}

	return cmp.Or(gh, actions)
}

// bumpJSON is a run of brrito recipe bump as the bot reads it, to write
// the pull request: each pin with the sources of its hash and the check
// that passed.
type bumpJSON struct {
	Recipe  string          `json:"recipe"`
	Tracks  []bumpTrackJSON `json:"tracks"`
	Added   []bumpAddedJSON `json:"added"`
	Dropped []string        `json:"dropped"`
	Changed bool            `json:"changed"`
	Written bool            `json:"written"`
}

type bumpTrackJSON struct {
	Track  string `json:"track"`
	Status string `json:"status"`
	Locked string `json:"locked,omitzero"`
	Newest string `json:"newest,omitzero"`
	Added  string `json:"added,omitzero"`
	Detail string `json:"detail,omitzero"`
}

type bumpAddedJSON struct {
	Version  string             `json:"version"`
	Prebuilt []bumpPrebuiltJSON `json:"prebuilt"`
	Image    []bumpImageJSON    `json:"image"`
	Skipped  []bumpSkippedJSON  `json:"skipped"`
}

type bumpPrebuiltJSON struct {
	Arch      string            `json:"arch"`
	Variants  map[string]string `json:"variants,omitzero"`
	URL       string            `json:"url"`
	SHA256    string            `json:"sha256"`
	Checksums []string          `json:"checksums"`
	Verified  string            `json:"verified"`
	Extra     []bumpExtraJSON   `json:"extra,omitzero"`
}

type bumpExtraJSON struct {
	Name      string   `json:"name"`
	Version   string   `json:"version"`
	URL       string   `json:"url"`
	SHA256    string   `json:"sha256"`
	Checksums []string `json:"checksums"`
	Verified  string   `json:"verified"`
}

type bumpImageJSON struct {
	Variants map[string]string `json:"variants,omitzero"`
	Image    string            `json:"image"`
	Digest   string            `json:"digest"`
	Verified string            `json:"verified"`
}

type bumpSkippedJSON struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// bump prints what a run found and pinned. lock is the lock's path as the
// user named the directory, and empty for a recipe of the binary.
func (p *printer) bump(report *bump.Report, lock string) error {
	if p.json {
		return p.value(newBumpJSON(report))
	}

	name := report.Recipe

	for _, t := range report.Tracks {
		p.line("%s: %s: %s", name, t.Track, trackLine(t))
	}

	for _, added := range report.Added {
		for _, pin := range added.Prebuilt {
			label := strings.TrimSpace(pin.Arch + " " + recipe.FormatVariants(pin.Variants))

			p.line("%s: %s prebuilt %s: %s sha256 %s from %s, signature %s",
				name, added.Version, label, pin.URL, pin.SHA256, strings.Join(pin.Checksums, ", "), pin.Verified)

			for _, extra := range pin.Extras {
				p.line("%s: %s prebuilt %s extra %s %s: %s sha256 %s from %s, signature %s",
					name, added.Version, label, extra.Name, extra.Version, extra.URL, extra.SHA256, strings.Join(extra.Checksums, ", "), extra.Verified)
			}
		}

		for _, pin := range added.Images {
			p.line("%s: %s image: %s@%s, signature %s", name, added.Version, pin.Image, pin.Digest, pin.Verified)
		}

		for _, skipped := range added.Skipped {
			p.line("%s: %s %s: %s", name, added.Version, skipped.Kind, skipped.Reason)
		}
	}

	for _, version := range report.Dropped {
		p.line("%s: dropped %s", name, version)
	}

	switch {
	case !report.Changed():
		p.line("%s: nothing to bump", name)
	case report.Written:
		p.line("%s: wrote %s", name, lock)
	default:
		p.line("%s: dry run, so the lock is as it was", name)
	}

	return nil
}

func trackLine(t bump.TrackReport) string {
	switch t.Status {
	case bump.StatusAdded:
		if t.Locked == "" {
			return "added " + t.Added
		}

		return "added " + t.Added + ", the lock's newest was " + t.Locked
	case bump.StatusCurrent:
		line := "current"
		if t.Locked != "" {
			line += " at " + t.Locked
		}

		if t.Detail != "" {
			line += ": " + t.Detail
		}

		return line
	default:
		return t.Status + ": " + t.Detail
	}
}

func newBumpJSON(report *bump.Report) bumpJSON {
	doc := bumpJSON{
		Recipe:  report.Recipe,
		Tracks:  make([]bumpTrackJSON, 0, len(report.Tracks)),
		Added:   make([]bumpAddedJSON, 0, len(report.Added)),
		Dropped: append([]string{}, report.Dropped...),
		Changed: report.Changed(),
		Written: report.Written,
	}

	for _, t := range report.Tracks {
		doc.Tracks = append(doc.Tracks, bumpTrackJSON{Track: t.Track, Status: t.Status, Locked: t.Locked, Newest: t.Newest, Added: t.Added, Detail: t.Detail})
	}

	for _, added := range report.Added {
		entry := bumpAddedJSON{
			Version:  added.Version,
			Prebuilt: make([]bumpPrebuiltJSON, 0, len(added.Prebuilt)),
			Image:    make([]bumpImageJSON, 0, len(added.Images)),
			Skipped:  make([]bumpSkippedJSON, 0, len(added.Skipped)),
		}

		for _, pin := range added.Prebuilt {
			prebuilt := bumpPrebuiltJSON{Arch: pin.Arch, Variants: pin.Variants, URL: pin.URL, SHA256: pin.SHA256, Checksums: pin.Checksums, Verified: pin.Verified}

			for _, extra := range pin.Extras {
				prebuilt.Extra = append(prebuilt.Extra, bumpExtraJSON{Name: extra.Name, Version: extra.Version, URL: extra.URL, SHA256: extra.SHA256, Checksums: extra.Checksums, Verified: extra.Verified})
			}

			entry.Prebuilt = append(entry.Prebuilt, prebuilt)
		}

		for _, pin := range added.Images {
			entry.Image = append(entry.Image, bumpImageJSON{Variants: pin.Variants, Image: pin.Image, Digest: pin.Digest, Verified: pin.Verified})
		}

		for _, skipped := range added.Skipped {
			entry.Skipped = append(entry.Skipped, bumpSkippedJSON{Kind: skipped.Kind, Reason: skipped.Reason})
		}

		doc.Added = append(doc.Added, entry)
	}

	return doc
}
