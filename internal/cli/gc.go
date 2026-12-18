package cli

import (
	"fmt"
	"math"
	"strings"

	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/state"

	"github.com/spf13/cobra"
)

// gcHint is the space a gc has to free before a status says so.
const gcHint = 1_000_000_000

type gcJSON struct {
	DryRun  bool         `json:"dry_run"`
	Removed []gcItemJSON `json:"removed"`
	Kept    []gcKeptJSON `json:"kept"`
	Left    []gcLeftJSON `json:"left"`
	// FreedBytes is the size of all in removed.
	FreedBytes int64 `json:"freed_bytes"`
}

// gcItemJSON is one thing a gc removed. The id is a path, or for an image
// its repository and digest.
type gcItemJSON struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Bytes int64  `json:"bytes"`
}

// gcKeptJSON is one thing no instance uses that the journal of an apply
// that was cut off still names, and the instances of those journals.
type gcKeptJSON struct {
	Kind      string   `json:"kind"`
	ID        string   `json:"id"`
	Instances []string `json:"instances"`
}

// gcLeftJSON is one thing a gc did not remove. An entry brrito did not
// make has no kind.
type gcLeftJSON struct {
	Kind   string `json:"kind,omitzero"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

func CommandGC(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "gc",
		Short: "Remove what brrito no longer uses",
		Long: `Remove what brrito no longer uses.

An upgrade leaves the version before it in the store, a remove leaves the
app's artifact or image, and a build leaves its sources and its log. Gc
removes what no installed app uses: artifacts in the store, downloads and
source tarballs in the cache, what builds left behind, and the container
images brrito pulled. It never runs by itself.

It keeps what an app would go back to after an apply that was cut off, and
says which app that is. It removes an image only when brrito pulled it and
no container uses it, and leaves what it did not make where it is, listed.
It removes no package: apt autoremove does that.`,
		Example: "  brrito gc --dry-run\n  brrito gc\n  brrito gc --output=json",
		Args:    cobra.NoArgs,
	}

	var (
		dryRun bool
		output string
	)

	command.Flags().BoolVar(&dryRun, "dry-run", false, "print what would be removed and remove nothing")
	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, _ []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		e, err := a.engine()
		if err != nil {
			return err
		}

		// A gc that failed halfway still removed what it reports.
		report, err := e.GC(cmd.Context(), dryRun)
		if report != nil {
			if printErr := out.gc(report); printErr != nil && err == nil {
				err = printErr
			}
		}

		return err
	}

	return command
}

func (p *printer) gc(report *engine.GC) error {
	if p.json {
		return p.value(newGCJSON(report))
	}

	removed, freed := "removed", "freed"
	if report.DryRun {
		removed, freed = "would remove", "would free"
	}

	for _, item := range report.Removed {
		p.line("%s %s %s (%s)", removed, item.Kind, item.ID, formatBytes(item.Bytes))
	}

	for _, kept := range report.Kept {
		p.line("kept %s %s: the journal of %s names it, from an apply that was cut off", kept.Kind, kept.ID, strings.Join(keyNames(kept.Instances), ", "))
	}

	for _, left := range report.Left {
		p.line("left %s: %s", strings.TrimSpace(left.Kind+" "+left.ID), left.Reason)
	}

	if len(report.Removed) == 0 {
		p.line("nothing to remove")

		return nil
	}

	p.line("%s %s", freed, formatBytes(report.Freed))

	return nil
}

func newGCJSON(report *engine.GC) gcJSON {
	out := gcJSON{
		DryRun:     report.DryRun,
		Removed:    make([]gcItemJSON, 0, len(report.Removed)),
		Kept:       make([]gcKeptJSON, 0, len(report.Kept)),
		Left:       make([]gcLeftJSON, 0, len(report.Left)),
		FreedBytes: report.Freed,
	}

	for _, item := range report.Removed {
		out.Removed = append(out.Removed, gcItemJSON(item))
	}

	for _, kept := range report.Kept {
		out.Kept = append(out.Kept, gcKeptJSON{Kind: kept.Kind, ID: kept.ID, Instances: keyNames(kept.Instances)})
	}

	for _, left := range report.Left {
		out.Left = append(out.Left, gcLeftJSON(left))
	}

	return out
}

func keyNames(keys []state.Key) []string {
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		names = append(names, key.String())
	}

	return names
}

// formatBytes writes a size the way df -H and podman images do, in powers
// of 1000, with one decimal below ten of a unit.
func formatBytes(n int64) string {
	const step = 1000

	units := []string{"B", "kB", "MB", "GB", "TB"}

	if n < step {
		return fmt.Sprintf("%d %s", n, units[0])
	}

	value, unit := float64(n), 0
	for unit < len(units)-1 && math.Round(value) >= step {
		value /= step
		unit++
	}

	// What rounds to ten of a unit is written as ten, and not as 10.0.
	if math.Round(value*10) < 100 {
		return fmt.Sprintf("%.1f %s", value, units[unit])
	}

	return fmt.Sprintf("%.0f %s", value, units[unit])
}
