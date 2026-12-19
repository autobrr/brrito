package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// maxParallel is the e2e job's max-parallel, which the expected wait counts
// with.
const maxParallel = 10

// summary says what runs and why, as Markdown.
func (p *plan) summary() string {
	var b strings.Builder

	b.WriteString("## e2e plan\n\n")

	for _, why := range p.why {
		fmt.Fprintf(&b, "- %s\n", why)
	}

	if len(p.jobs) == 0 {
		b.WriteString("\nNo e2e job runs.\n")

		return b.String()
	}

	b.WriteString("\n| Job | Recipes | Run | Expect | Minutes |\n|---|---|---|---|---|\n")

	var total float64

	for _, j := range p.jobs {
		fmt.Fprintf(&b, "| e2e (%s, %s) | %s | %s | %s | %.1f |\n", j.Name, j.Label, cell(j.Recipes), cell(j.Run), cell(j.Expect), j.Minutes)
		total += j.Minutes
	}

	jobs := "jobs"
	if len(p.jobs) == 1 {
		jobs = "job"
	}

	fmt.Fprintf(&b, "\n%d %s, about %.0f runner-minutes, and about %.0f minutes from the first job to the last at %d at a time.\n",
		len(p.jobs), jobs, total, p.wait(), maxParallel)

	return b.String()
}

func cell(s string) string {
	if s == "" {
		return " "
	}

	return "`" + strings.ReplaceAll(s, "|", `\|`) + "`"
}

// wait returns how long the jobs take from the first to the last, when the
// longest start first and maxParallel run at once.
func (p *plan) wait() float64 {
	minutes := make([]float64, 0, len(p.jobs))
	for _, j := range p.jobs {
		minutes = append(minutes, j.Minutes)
	}

	slices.SortFunc(minutes, func(a, b float64) int { return cmp.Compare(b, a) })

	slots := make([]float64, min(maxParallel, len(minutes)))

	for _, m := range minutes {
		i := slices.Index(slots, slices.Min(slots))
		slots[i] += m
	}

	return slices.Max(slots)
}
