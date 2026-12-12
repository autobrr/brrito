package cli

import (
	"context"

	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

type doctorJSON struct {
	planJSON

	Health *healthJSON `json:"health_check,omitzero"`
	OK     bool        `json:"ok"`
	// Error says why the instance could not be checked.
	Error string `json:"error,omitzero"`
}

func CommandDoctor(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "doctor [name]",
		Short: "Check installed apps and change nothing",
		Long: `Check installed apps and change nothing.

Doctor compares what brrito installed with what is on the machine, and asks
each app whether it is up. It checks one app, or all of them when none is
named, and fails when it finds a problem. Repair fixes what doctor reports.`,
		Example: "  brrito doctor\n  brrito doctor autobrr --output=json",
		Args:    cobra.MaximumNArgs(1),
	}

	var output string

	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, args []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		e, err := a.engine()
		if err != nil {
			return err
		}

		keys, err := doctorKeys(cmd.Context(), e, args)
		if err != nil {
			return err
		}

		return examineAll(cmd.Context(), e, out, keys)
	}

	return command
}

// examineAll checks every instance, and fails when one of them has a problem.
// An instance that cannot be checked, such as one whose recipe this brrito no
// longer has, counts as one with a problem, and the others are still checked.
// An apply that runs stops the whole check, since it holds every instance.
func examineAll(ctx context.Context, e engineService, out *printer, keys []state.Key) error {
	var (
		reports = make([]doctorJSON, 0, len(keys))
		unwell  int
	)

	for _, key := range keys {
		report, err := examine(ctx, e, out, key)
		if errors.Is(err, host.ErrLocked) {
			return err
		}

		if err != nil {
			report = unchecked(out, key, err)
		}

		if !report.OK {
			unwell++
		}

		reports = append(reports, report)
	}

	if out.json {
		if err := out.value(reports); err != nil {
			return err
		}
	}

	if unwell > 0 {
		return errors.New("found problems with %d of %d instances", unwell, len(keys))
	}

	return nil
}

// doctorKeys returns the instance that was named, or all of them.
func doctorKeys(ctx context.Context, e engineService, args []string) ([]state.Key, error) {
	if len(args) == 1 {
		key, err := e.Find(args[0])
		if err != nil {
			return nil, err
		}

		return []state.Key{key}, nil
	}

	statuses, err := e.List(ctx)
	if err != nil {
		return nil, err
	}

	keys := make([]state.Key, 0, len(statuses))
	for _, status := range statuses {
		keys = append(keys, status.Instance.Key)
	}

	return keys, nil
}

// examine checks one instance and writes what it finds as text.
func examine(ctx context.Context, e engineService, out *printer, key state.Key) (doctorJSON, error) {
	plan, err := e.Doctor(ctx, key)
	if err != nil {
		return doctorJSON{}, err
	}

	status, err := e.Status(ctx, key)
	if err != nil {
		return doctorJSON{}, err
	}

	report := doctorJSON{
		planJSON: newPlanJSON(plan),
		Health:   newStatusJSON(status).Health,
	}

	unhealthy := status.Health != nil && !status.Health.OK
	report.OK = !plan.Changes() && !unhealthy

	if report.OK {
		out.line("%s: ok", key)

		return report, nil
	}

	out.line("%s: needs repair", key)
	out.problems(plan)

	if unhealthy {
		out.line("  unhealthy, %s", status.Health.Detail)
	}

	return report, nil
}

// unchecked reports an instance that could not be checked.
func unchecked(out *printer, key state.Key, err error) doctorJSON {
	out.line("%s: could not check, %s", key, err)

	return doctorJSON{
		Owner: key.Owner,
		Name:  key.Name,
		Steps: []stepJSON{},
		Error: err.Error(),
	}
}

// problems writes the steps of a plan as what is wrong on the machine, which
// is how a plan reads to someone who asked for a check and not for a change.
func (p *printer) problems(plan *engine.Plan) {
	for _, step := range plan.Steps {
		var problem string

		switch step.Action {
		case engine.ActionCreate:
			problem = "missing"
		case engine.ActionUpdate:
			problem = "changed"
		case engine.ActionDelete, engine.ActionKeep:
			problem = "no longer needed"
		case engine.ActionRun:
			problem = "still to run"
		case engine.ActionNone:
			continue
		}

		p.line("  %s %s is %s", step.Kind, step.ID, problem)

		for _, difference := range step.Differences {
			p.line("    %s: %s, and should be %s", difference.Field, difference.Have, difference.Want)
		}
	}
}
