package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/tools/nightly/record"
)

// issueTitle is the one issue a red night opens or updates, and a green one
// closes.
const issueTitle = "nightly: failing cells"

// detailLength is how much of a failure's detail the table and the issue
// carry. The run's log has the rest.
const detailLength = 300

var marks = map[string]string{
	record.Pass:        "✅",
	record.Fail:        "❌",
	record.Unsupported: "➖",
	untested:           "⬜",
}

// counts are a run's cells by result, and its failures by cause.
type counts struct {
	pass, fail, unsupported, untested int
	upstream, brrito                  int
}

func countCells(cells []cell) counts {
	var n counts

	for _, c := range cells {
		switch c.Result {
		case record.Pass:
			n.pass++
		case record.Fail:
			n.fail++

			if c.Cause == causeUpstream {
				n.upstream++
			} else {
				n.brrito++
			}
		case record.Unsupported:
			n.unsupported++
		default:
			n.untested++
		}
	}

	return n
}

// red reports whether a run needs the issue: a cell failed or was not run,
// or a job failed. A cell not run is red even when every job passed, since
// then a result file went missing and nothing says the recipe works.
func red(s status) bool {
	return len(s.FailedJobs) > 0 || slices.ContainsFunc(s.Cells, func(c cell) bool {
		return c.Result == record.Fail || c.Result == untested
	})
}

func columnTitle(col column) string {
	if col.Arch == "amd64" {
		return col.Release
	}

	return col.Release + " " + col.Arch
}

// readme renders the status branch's README.md: the table, recipe by
// column with a mark per source, then the failures and the runs.
func readme(s status, history []status) string {
	var b strings.Builder

	n := countCells(s.Cells)

	b.WriteString("# brrito nightly status\n\n")
	fmt.Fprintf(&b, "The nightly %s of %s on `%s`: %d cells passed, %d failed (%d upstream, %d brrito), %d not run, and %d where the recipe does not install.\n\n",
		runLink(s), s.Date, shortCommit(s.Commit), n.pass, n.fail, n.upstream, n.brrito, n.untested, n.unsupported)
	b.WriteString("Each cell is a recipe from one source on one release and architecture, taken through `TestRecipe`'s life cycle on a machine of its own: installed from its previous pin, upgraded, routed behind nginx, restarted, repaired, applied again and removed. `status.json` has the same cells, and `runs/` the last 30 runs. This branch shares no history with `main`, and the nightly workflow commits to it each night.\n\n")

	writeTable(&b, s)

	b.WriteString("\n✅ passed · ❌ failed, and whose failure it was · ➖ the recipe does not install there · ⬜ not run, as when a job died\n\n")
	b.WriteString("A failure is upstream's when a step that downloads, pulls or runs apt failed with an error of the network, a 4xx or 5xx, or a hash that differs. Any other is brrito's.\n\n")
	b.WriteString("Levels come from the last seven runs: **Tested**, every cell the recipe supports passed in each. **Unstable**, some cell failed or was not run, and the default source passed in the two newest. **Failing**, the default source failed on some release in one of the two newest. **New**, fewer than seven runs have seen the recipe. A failure upstream caused counts, since the recipe fails for its users either way.\n")

	writeFailures(&b, s)
	writeRuns(&b, history)

	return b.String()
}

// writeTable writes the table: a row per recipe TestRecipe runs, a column
// per release and architecture, and a mark per source in each cell.
func writeTable(b *strings.Builder, s status) {
	cols := columnsOf(s.Cells)

	b.WriteString("| Recipe | Level |")

	for _, col := range cols {
		fmt.Fprintf(b, " %s |", columnTitle(col))
	}

	b.WriteString("\n|---|---|")
	b.WriteString(strings.Repeat("---|", len(cols)))
	b.WriteString("\n")

	for _, row := range s.Recipes {
		if row.Missing != "" {
			continue
		}

		fmt.Fprintf(b, "| %s | %s |", row.Name, row.Level)

		for _, col := range cols {
			var parts []string

			for _, c := range s.Cells {
				if c.Recipe == row.Name && c.Release == col.Release && c.Arch == col.Arch {
					parts = append(parts, cellText(c))
				}
			}

			fmt.Fprintf(b, " %s |", strings.Join(parts, "<br>"))
		}

		b.WriteString("\n")
	}
}

// writeFailures writes each failed cell with its detail, the failed jobs,
// and the recipes the table leaves out.
func writeFailures(b *strings.Builder, s status) {
	if failures := failed(s.Cells); len(failures) > 0 {
		b.WriteString("\n## Failures\n\n| Recipe | Source | Release | Step | Cause | Detail |\n|---|---|---|---|---|---|\n")

		for _, c := range failures {
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n", c.Recipe, c.Source, columnTitle(column{c.Release, c.Arch}), orDash(c.Step), c.Cause, tableText(c.Detail))
		}
	}

	if len(s.FailedJobs) > 0 {
		b.WriteString("\n## Failed jobs\n\n")

		for _, job := range s.FailedJobs {
			fmt.Fprintf(b, "- %s\n", job)
		}
	}

	var missing []recipeRow

	for _, row := range s.Recipes {
		if row.Missing != "" {
			missing = append(missing, row)
		}
	}

	if len(missing) > 0 {
		b.WriteString("\n## Not in the table\n\n")

		for _, row := range missing {
			fmt.Fprintf(b, "- %s: %s. Its own e2e tests run in the nightly.\n", row.Name, row.Missing)
		}
	}
}

// writeRuns lists the runs the branch keeps.
func writeRuns(b *strings.Builder, history []status) {
	b.WriteString("\n## Runs\n\n| Date | Run | Commit | Passed | Failed | Not run |\n|---|---|---|---|---|---|\n")

	for _, run := range history {
		n := countCells(run.Cells)
		fmt.Fprintf(b, "| %s | %s | `%s` | %d | %d | %d |\n", run.Date, runLink(run), shortCommit(run.Commit), n.pass, n.fail, n.untested)
	}
}

// issue renders the body of the issue of a red night: the failed cells,
// upstream's and brrito's apart, and the failed jobs.
func issue(s status, repoURL string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "The nightly %s of %s on `%s` is red. The nightly updates this issue each red night and closes it on the next green one. The table is on the [`status` branch](%s/tree/status).\n", runLink(s), s.Date, shortCommit(s.Commit), repoURL)

	failures := failed(s.Cells)

	for _, group := range []struct{ cause, title string }{
		{causeBrrito, "brrito's"},
		{causeUpstream, "Upstream's: a download, pull or apt step that the far end or the network failed"},
	} {
		var lines []string

		for _, c := range failures {
			if c.Cause != group.cause {
				continue
			}

			if len(lines) == issueLines {
				lines = append(lines, fmt.Sprintf("- and %d more, in the table", countCause(failures, group.cause)-issueLines))

				break
			}

			lines = append(lines, fmt.Sprintf("- **%s** %s on %s, %s step: %s", c.Recipe, c.Source, columnTitle(column{c.Release, c.Arch}), orDash(c.Step), inline(c.Detail)))
		}

		if len(lines) > 0 {
			fmt.Fprintf(&b, "\n## %s\n\n%s\n", group.title, strings.Join(lines, "\n"))
		}
	}

	if n := countCells(s.Cells); n.untested > 0 {
		fmt.Fprintf(&b, "\n## Not run\n\n%d cells have no result: a job died, timed out or was cancelled, or a result file did not reach the report.\n", n.untested)
	}

	if len(s.FailedJobs) > 0 {
		b.WriteString("\n## Failed jobs\n\n")

		for _, job := range s.FailedJobs {
			fmt.Fprintf(&b, "- %s\n", job)
		}
	}

	return b.String()
}

// issueLines is how many failed cells of one cause the issue lists. A line
// is about 400 bytes at most, so both causes stay well inside the 65,536
// characters GitHub takes for an issue's body, on the night that everything
// failed.
const issueLines = 60

func countCause(cells []cell, cause string) int {
	n := 0

	for _, c := range cells {
		if c.Cause == cause {
			n++
		}
	}

	return n
}

func failed(cells []cell) []cell {
	return slices.DeleteFunc(slices.Clone(cells), func(c cell) bool { return c.Result != record.Fail })
}

// columnsOf returns the table's columns, and any other a record named.
func columnsOf(cells []cell) []column {
	cols := columns()

	for _, c := range cells {
		col := column{Release: c.Release, Arch: c.Arch}
		if !slices.Contains(cols, col) {
			cols = append(cols, col)
		}
	}

	return cols
}

func cellText(c cell) string {
	text := marks[c.Result] + " " + c.Source
	if c.Result == record.Fail {
		text += " (" + c.Cause + ")"
	}

	return text
}

func runLink(s status) string {
	if s.URL == "" {
		return fmt.Sprintf("run %d", s.Run)
	}

	return fmt.Sprintf("[run %d](%s)", s.Run, s.URL)
}

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}

	return commit
}

func orDash(s string) string {
	if s == "" {
		return "–"
	}

	return s
}

// inline shortens a detail to one line of Markdown: its first line, which
// is brrito's error, and its last, where the end of a command's output is,
// cut to detailLength characters.
func inline(detail string) string {
	lines := strings.Split(strings.TrimSpace(detail), "\n")

	text := strings.TrimSpace(lines[0])
	if len(lines) > 1 {
		text += " … " + strings.TrimSpace(lines[len(lines)-1])
	}

	if runes := []rune(text); len(runes) > detailLength {
		text = string(runes[:detailLength]) + "…"
	}

	return "`" + strings.ReplaceAll(text, "`", "'") + "`"
}

// tableText is inline for a table cell, whose pipes end the cell.
func tableText(detail string) string {
	return strings.ReplaceAll(inline(detail), "|", `\|`)
}
