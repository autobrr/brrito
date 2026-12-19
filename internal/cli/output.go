package cli

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

const (
	outputText = "text"
	outputJSON = "json"
)

func addOutputFlag(command *cobra.Command, output *string) {
	command.Flags().StringVarP(output, "output", "o", outputText, "output as text or json")
}

// printer writes what a command has to say, for a person or for a program.
type printer struct {
	w    io.Writer
	json bool
}

func newPrinter(w io.Writer, output string) (*printer, error) {
	switch output {
	case outputText, "":
		return &printer{w: w}, nil
	case outputJSON:
		return &printer{w: w, json: true}, nil
	default:
		return nil, errors.Invalid("unsupported output '%s': must be text or json", output)
	}
}

// line writes one line of text. A program that reads JSON gets none of them.
func (p *printer) line(format string, args ...any) {
	if p.json {
		return
	}

	fmt.Fprintf(p.w, format+"\n", args...)
}

// value writes one JSON value on a line of its own.
func (p *printer) value(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return errors.Wrap(err, "could not encode output")
	}

	fmt.Fprintf(p.w, "%s\n", data)

	return nil
}

type eventJSON struct {
	Type   string `json:"type"`
	Owner  string `json:"owner"`
	Name   string `json:"name"`
	Action string `json:"action,omitzero"`
	Kind   string `json:"kind,omitzero"`
	ID     string `json:"id,omitzero"`
	URL    string `json:"url,omitzero"`
	// Builder and Log are of a build event: the builder that compiles, and
	// the file the build's output goes to.
	Builder string `json:"builder,omitzero"`
	Log     string `json:"log,omitzero"`
	// Attempt is of a retry event: the try of the download that failed.
	Attempt int    `json:"attempt,omitzero"`
	Error   string `json:"error,omitzero"`
}

// event writes what the engine does while it does it. As JSON every event
// is a line, which is the stream a provisioning tool follows.
func (p *printer) event(event engine.Event) {
	if p.json {
		line := eventJSON{
			Type:    event.Type.String(),
			Owner:   event.Instance.Owner,
			Name:    event.Instance.Name,
			Action:  event.Action.String(),
			Kind:    event.Kind,
			ID:      event.ID,
			URL:     event.URL,
			Builder: event.Builder,
			Log:     event.Log,
			Attempt: event.Attempt,
		}

		if event.Err != nil {
			line.Error = event.Err.Error()
		}

		// The listener has no way to fail. A line that cannot be written
		// shows up as a failed write of whatever the command prints last.
		_ = p.value(line)

		return
	}

	switch event.Type {
	case engine.EventStep:
		p.line("%s %s %s", event.Action, event.Kind, event.ID)
	case engine.EventRestart:
		p.line("restart %s %s", event.Kind, event.ID)
	case engine.EventHealthWait:
		p.line("wait up to %s for %s", shortDuration(event.Timeout), event.URL)
	case engine.EventBuild:
		p.line("build %s on the %s builder, which can take a while: its output goes to %s", event.ID, event.Builder, event.Log)
	case engine.EventRollback:
		p.line("failed, undoing the changes")
	case engine.EventRetry:
		p.line("download failed, trying again in %s: %s", shortDuration(event.Delay), event.Err)
	case engine.EventStepDone, engine.EventHealthy, engine.EventBuilt:
	}
}

// planJSON is a plan. Recipe, version and inputs are left out only in a
// doctor report for an instance that could not be planned. Running is the
// version the instance runs, when the plan moves it to another. held_from
// is the newest version, when the instance's version constraint keeps it on
// an older one. Variants are left out for an app that has none, the URL for
// a build from the lock, and the route for an app no proxy serves.
type planJSON struct {
	Owner    string            `json:"owner"`
	Name     string            `json:"name"`
	Recipe   string            `json:"recipe,omitzero"`
	Source   string            `json:"source,omitzero"`
	Version  string            `json:"version,omitzero"`
	Running  string            `json:"running,omitzero"`
	HeldFrom string            `json:"held_from,omitzero"`
	Inputs   map[string]string `json:"inputs,omitzero"`
	Variants map[string]string `json:"variants,omitzero"`
	URL      string            `json:"url,omitzero"`
	Health   string            `json:"health,omitzero"`
	Route    string            `json:"route,omitzero"`
	Build    *buildJSON        `json:"build,omitzero"`
	Changes  bool              `json:"changes"`
	Steps    []stepJSON        `json:"steps"`
}

// buildJSON is what an instance brrito compiles is built on and with: the
// builder, the user's patches as source/name in the order they apply, and
// the recipe's patches the build leaves out.
type buildJSON struct {
	Builder string   `json:"builder"`
	Patches []string `json:"patches"`
	Skipped []string `json:"skipped,omitzero"`
}

func newBuildJSON(built *engine.Build) *buildJSON {
	if built == nil {
		return nil
	}

	// No patches is an empty list and not a null, for whoever reads it.
	return &buildJSON{Builder: built.Builder, Patches: append([]string{}, built.Patches...), Skipped: built.Skipped}
}

type stepJSON struct {
	Action      string           `json:"action"`
	Kind        string           `json:"kind"`
	ID          string           `json:"id"`
	Differences []differenceJSON `json:"differences,omitempty"`
}

type differenceJSON struct {
	Field string `json:"field"`
	Have  string `json:"have"`
	Want  string `json:"want"`
}

func newPlanJSON(plan *engine.Plan) planJSON {
	out := planJSON{
		Owner:    plan.Instance.Owner,
		Name:     plan.Instance.Name,
		Recipe:   plan.Instance.Recipe,
		Source:   plan.Instance.Source,
		Version:  plan.Instance.Version,
		HeldFrom: plan.HeldFrom,
		Inputs:   plan.Instance.Inputs,
		Variants: plan.Instance.Variants,
		URL:      plan.Instance.URL,
		Health:   plan.Health,
		Route:    plan.Route,
		Build:    newBuildJSON(plan.Build),
		Changes:  plan.Changes(),
		Steps:    make([]stepJSON, 0, len(plan.Steps)),
	}

	if plan.Running != plan.Instance.Version {
		out.Running = plan.Running
	}

	for _, step := range plan.Steps {
		line := stepJSON{
			Action: step.Action.String(),
			Kind:   step.Kind,
			ID:     step.ID,
		}

		for _, difference := range step.Differences {
			line.Differences = append(line.Differences, differenceJSON(difference))
		}

		out.Steps = append(out.Steps, line)
	}

	return out
}

// plan writes what an apply would do. In text the steps that need nothing
// are left out.
func (p *printer) plan(plan *engine.Plan) error {
	if p.json {
		return p.value(newPlanJSON(plan))
	}

	if !plan.Changes() {
		p.line("%s is up to date", label(plan.Instance))

		return nil
	}

	p.steps(plan, "")

	return nil
}

// instancePlan writes what an apply of one of several instances would do,
// under the instance's name.
func (p *printer) instancePlan(plan *engine.Plan) error {
	if p.json || !plan.Changes() {
		return p.plan(plan)
	}

	p.line("%s", label(plan.Instance))
	p.steps(plan, "  ")

	return nil
}

type removeJSON struct {
	Owner  string `json:"owner"`
	Name   string `json:"name"`
	Remove bool   `json:"remove"`
}

// remove writes that an apply would remove an instance.
func (p *printer) remove(key state.Key) error {
	if p.json {
		return p.value(removeJSON{Owner: key.Owner, Name: key.Name, Remove: true})
	}

	p.line("remove %s", key)

	return nil
}

// build names what an instance runs: the version, and the value of each
// variant. Two instances of one version on other variants run other builds.
func build(instance state.Instance) string {
	if len(instance.Variants) == 0 {
		return instance.Version
	}

	return instance.Version + " " + recipe.FormatVariants(instance.Variants)
}

// label names an instance and what it runs. An app from a package runs the
// version apt installed, which brrito does not record.
func label(instance state.Instance) string {
	if instance.Version == "" {
		return instance.String()
	}

	return instance.String() + " " + build(instance)
}

// steps writes the steps of a plan that change something, each followed by
// what differs.
func (p *printer) steps(plan *engine.Plan, indent string) {
	for _, step := range plan.Steps {
		if step.Action == engine.ActionNone {
			continue
		}

		p.line("%s%s %s %s", indent, step.Action, step.Kind, step.ID)

		// Which builder compiles is the machine's to pick, and one takes
		// minutes where the other takes half an hour.
		if step.Kind == "artifact" && plan.Build != nil {
			p.line("%s  build: %s", indent, plan.Build.Where())
		}

		for _, difference := range step.Differences {
			p.line("%s  %s: %s -> %s", indent, difference.Field, difference.Have, difference.Want)
		}
	}
}

type statusJSON struct {
	Owner    string            `json:"owner"`
	Name     string            `json:"name"`
	Recipe   string            `json:"recipe"`
	Source   string            `json:"source,omitzero"`
	Version  string            `json:"version"`
	Inputs   map[string]string `json:"inputs"`
	Variants map[string]string `json:"variants,omitzero"`
	URL      string            `json:"url,omitzero"`
	Build    *buildJSON        `json:"build,omitzero"`
	Unit     string            `json:"unit,omitzero"`
	Enabled  bool              `json:"enabled"`
	Active   string            `json:"active,omitzero"`
	Health   *healthJSON       `json:"health,omitzero"`
}

type healthJSON struct {
	URL    string `json:"url"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitzero"`
}

func newStatusJSON(status *engine.Status) statusJSON {
	out := statusJSON{
		Owner:    status.Instance.Owner,
		Name:     status.Instance.Name,
		Recipe:   status.Instance.Recipe,
		Source:   status.Instance.Source,
		Version:  status.Instance.Version,
		Inputs:   status.Instance.Inputs,
		Variants: status.Instance.Variants,
		URL:      status.Instance.URL,
		Build:    newBuildJSON(status.Build),
		Unit:     status.Unit,
		Enabled:  status.Enabled,
		Active:   status.Active,
	}

	if status.Health != nil {
		out.Health = &healthJSON{
			URL:    status.Health.URL,
			OK:     status.Health.OK,
			Detail: status.Health.Detail,
		}
	}

	return out
}

func (p *printer) status(status *engine.Status) error {
	if p.json {
		return p.value(newStatusJSON(status))
	}

	p.line("Instance: %s", status.Instance.Key)
	p.line("Recipe:   %s", status.Instance.Recipe)

	if status.Instance.Source != "" {
		p.line("Source:   %s", status.Instance.Source)
	}

	if status.Instance.Version != "" {
		p.line("Version:  %s", status.Instance.Version)
	}

	if status.Instance.URL != "" {
		p.line("Build:    custom, from %s", status.Instance.URL)
	}

	if status.Build != nil {
		p.line("Build:    %s", status.Build.Summary())
	}

	if status.Unit != "" {
		enabled := "enabled"
		if !status.Enabled {
			enabled = "disabled"
		}

		p.line("Unit:     %s, %s, %s", status.Unit, status.Active, enabled)
	}

	switch {
	case status.Health == nil:
	case status.Health.OK:
		p.line("Health:   healthy at %s", status.Health.URL)
	default:
		p.line("Health:   unhealthy, %s", status.Health.Detail)
	}

	if status.Build != nil {
		p.names("Patches:", status.Build.Patches)
		p.names("Patches left out, for sources the build does not fetch:", status.Build.Skipped)
	}

	p.pairs("Variants:", status.Instance.Variants)
	p.pairs("Inputs:", status.Instance.Inputs)

	return nil
}

// names writes a heading and one line per name, in the order given, and
// nothing when there are no names.
func (p *printer) names(heading string, names []string) {
	if len(names) == 0 {
		return
	}

	p.line("%s", heading)

	for _, name := range names {
		p.line("  %s", name)
	}
}

// pairs writes a heading and one line per value, in name order, and
// nothing when there are no values.
func (p *printer) pairs(heading string, values map[string]string) {
	if len(values) == 0 {
		return
	}

	p.line("%s", heading)

	for _, name := range slices.Sorted(maps.Keys(values)) {
		p.line("  %s = %s", name, values[name])
	}
}

func (p *printer) list(statuses []engine.Status) error {
	if p.json {
		out := make([]statusJSON, 0, len(statuses))
		for _, status := range statuses {
			out = append(out, newStatusJSON(&status))
		}

		return p.value(out)
	}

	table := tabwriter.NewWriter(p.w, 0, 0, 2, ' ', 0)

	fmt.Fprintln(table, "NAME\tOWNER\tRECIPE\tVERSION\tSTATE")

	for _, status := range statuses {
		// An app from a package has no owner, and no version brrito records.
		// One with no unit, such as a runtime that others start, has no
		// state either.
		fmt.Fprintln(table, strings.Join([]string{
			status.Instance.Name,
			cmp.Or(status.Instance.Owner, "-"),
			status.Instance.Recipe,
			cmp.Or(build(status.Instance), "-"),
			cmp.Or(status.Active, "-"),
		}, "\t"))
	}

	if err := table.Flush(); err != nil {
		return errors.Wrap(err, "could not write output")
	}

	return nil
}

// shortDuration writes a duration the way a recipe does, without the zero
// units time.Duration adds: 10m and not 10m0s.
func shortDuration(d time.Duration) string {
	text := d.String()

	if rest, ok := strings.CutSuffix(text, "m0s"); ok {
		text = rest + "m"
	}

	if rest, ok := strings.CutSuffix(text, "h0m"); ok {
		text = rest + "h"
	}

	return text
}
