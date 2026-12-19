// Package recipetest takes one recipe through its life on a machine of its
// own: installed with what it requires and from its previous pin, upgraded
// to the newest, routed behind a proxy, restarted, repaired, applied again
// with nothing to change, and removed without a trace. It drives the brrito
// on the machine over the unattended path, as a user's script would.
//
// Two callers share the steps: brrito recipe test, which launches the
// machine and renders what it hears, and TestRecipe in the e2e suite.
package recipetest

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
)

// The steps, in the order they run. Each builds on the ones before it, so
// the first that fails ends the test.
const (
	// StepMachine readies the machine: online, trusted certificates, the
	// owner, and for an image what runs containers.
	StepMachine = "machine"
	// StepInstall installs what the recipe requires, then the recipe from
	// its previous pin when the lock has one.
	StepInstall = "install"
	// StepUpgrade moves the app to the newest pin with brrito upgrade.
	StepUpgrade = "upgrade"
	// StepRoute installs nginx after the app and asks for its route.
	StepRoute = "route"
	// StepRestart restarts the app with brrito restart.
	StepRestart = "restart"
	// StepRepair deletes the unit file and has brrito repair put it back.
	StepRepair = "repair"
	// StepIdempotent applies brrito.toml again, which changes nothing.
	StepIdempotent = "idempotent"
	// StepRemove removes the app, then purges a second install of it.
	StepRemove = "remove"
)

// Steps returns the names of the steps in the order they run.
func Steps() []string {
	return []string{StepMachine, StepInstall, StepUpgrade, StepRoute, StepRestart, StepRepair, StepIdempotent, StepRemove}
}

// Outcome is how a step ended.
type Outcome string

const (
	Passed  Outcome = "passed"
	Failed  Outcome = "failed"
	Skipped Outcome = "skipped"
)

// StepResult is how one step went. Detail says what the step found when it
// passed, why it failed, or why it did not apply to the recipe.
type StepResult struct {
	Name    string
	Outcome Outcome
	Detail  string
	Elapsed time.Duration
}

// Result is how a test went. Skipped is set, and Steps ends at the machine
// step, when the machine cannot take the recipe at all, such as a release
// the recipe refuses.
type Result struct {
	Recipe  string
	Source  string
	Release string
	Arch    string
	Skipped string
	Steps   []StepResult
	Elapsed time.Duration
}

// Failed returns the step that failed, if one did.
func (r Result) Failed() (StepResult, bool) {
	i := slices.IndexFunc(r.Steps, func(s StepResult) bool { return s.Outcome == Failed })
	if i < 0 {
		return StepResult{}, false
	}

	return r.Steps[i], true
}

// Reporter hears how a test goes, step by step.
type Reporter interface {
	// StepStarted is called as a step begins.
	StepStarted(name string)
	// StepEnded is called once a step has passed, failed or been skipped.
	StepEnded(result StepResult)
}

// machine is the throwaway machine the test runs on, which an
// *incus.Instance is. A command that exits non-zero returns its Result
// with an error.
type machine interface {
	Exec(ctx context.Context, command ...string) (incus.Result, error)
}

// recipeCatalog is the set of recipes the brrito on the machine has, from
// which the test takes what the recipe requires.
type recipeCatalog interface {
	List() []*recipe.Recipe
}

// Options are what a test may be told beyond the recipe.
type Options struct {
	// Source is the kind of source the recipe is installed from. Empty is
	// the recipe's default.
	Source string
	// Owner is the user an app that has one is installed for. The machine
	// step makes the user when it is not there.
	Owner string
	// Brrito is the command line that runs brrito on the machine, ahead of
	// each command's arguments. Empty is brrito alone. A recipe from a
	// directory puts the hidden flag that lays it over the catalog here.
	Brrito []string
}

// DefaultOwner is the owner of an app when Options names none.
const DefaultOwner = "seedbox"

// Test is one recipe's test on one machine. It is used once.
type Test struct {
	recipe  *recipe.Recipe
	catalog recipeCatalog
	machine machine
	source  string
	owner   string
	brrito  []string

	// Learned on the way, by the steps before the one that reads it.
	release, arch, ownerHome string
	newest, previous         string
	// proxy is the instance that serves routes, once there is one.
	proxy string
	// before lists the machine's paths ahead of the recipe's install, and
	// proxyPaths the ones the proxy's install added.
	before, proxyPaths []string

	// routeWait is how long the route step waits for the app behind the
	// proxy.
	routeWait time.Duration
}

// New returns a test of r from source, on m, with c the catalog of the
// brrito on m.
func New(r *recipe.Recipe, c recipeCatalog, m machine, opts Options) *Test {
	source := opts.Source
	if source == "" {
		source = r.Source.Default
	}

	owner := opts.Owner
	if owner == "" {
		owner = DefaultOwner
	}

	brrito := opts.Brrito
	if len(brrito) == 0 {
		brrito = []string{"brrito"}
	}

	return &Test{
		recipe: r, catalog: c, machine: m, source: source, owner: owner, brrito: slices.Clone(brrito),
		routeWait: routeTimeout,
	}
}

// step is one step of the test. run returns what it found, or an error
// that skip made to say the step does not apply.
type step struct {
	name string
	run  func(ctx context.Context) (string, error)
}

// skipError says that a step does not apply to the recipe, or that the
// machine cannot take the recipe at all.
type skipError struct {
	reason string
}

func (e *skipError) Error() string {
	return e.reason
}

func skip(format string, args ...any) error {
	return &skipError{reason: errors.New(format, args...).Error()}
}

// Run takes the recipe through every step and tells r as it goes. It
// returns an error when a step failed, or the context ended.
func (t *Test) Run(ctx context.Context, r Reporter) (Result, error) {
	started := time.Now()
	result := Result{Recipe: t.recipe.Name, Source: t.source}

	if !slices.Contains(t.recipe.Source.Kinds(), t.source) {
		return result, errors.Invalid("recipe %s has no %s source, only %s", t.recipe.Name, t.source, strings.Join(t.recipe.Source.Kinds(), ", "))
	}

	steps := []step{
		{StepMachine, t.prepare},
		{StepInstall, t.install},
		{StepUpgrade, t.upgrade},
		{StepRoute, t.route},
		{StepRestart, t.restart},
		{StepRepair, t.repair},
		{StepIdempotent, t.idempotent},
		{StepRemove, t.remove},
	}

	for _, s := range steps {
		r.StepStarted(s.name)

		begun := time.Now()
		detail, err := s.run(ctx)

		res := StepResult{Name: s.name, Outcome: Passed, Detail: detail, Elapsed: time.Since(begun)}

		skipped, isSkip := errors.AsType[*skipError](err)

		switch {
		case isSkip:
			res.Outcome = Skipped
			res.Detail = skipped.reason
		case err != nil:
			res.Outcome = Failed
			res.Detail = err.Error()
		}

		result.Steps = append(result.Steps, res)
		result.Release, result.Arch = t.release, t.arch
		r.StepEnded(res)

		switch {
		case isSkip && s.name == StepMachine:
			// The machine cannot take the recipe, and no step after it
			// can run.
			result.Skipped = skipped.reason
			result.Elapsed = time.Since(started)

			return result, nil
		case err != nil && !isSkip:
			result.Elapsed = time.Since(started)

			return result, errors.Wrap(err, "recipe %s failed its %s step", t.recipe.Name, s.name)
		}
	}

	result.Elapsed = time.Since(started)

	return result, nil
}

// Installs returns the recipes a test of r from source installs: r, what r
// requires, the proxy its route goes behind, and for an image, or a build
// that may run in a container, what runs containers. A caller that checks what a test may install, as the e2e
// suite does, lists these.
func Installs(r *recipe.Recipe, c recipeCatalog, source string) []string {
	names := []string{r.Name}

	// A build may run in a container, whose runtime the test installs.
	builder := ""
	if source == recipe.SourceBuild && slices.Contains(r.Source.Build.Builders, recipe.BuilderContainer) {
		builder = recipe.BuilderContainer
	}

	for _, capability := range r.RequiresWith(source, builder) {
		if p := provider(c, capability); p != nil && !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
		}
	}

	if routed(r) && !slices.Contains(r.Requires, recipe.CapabilityProxy) && !slices.Contains(names, routeProxy) {
		names = append(names, routeProxy)
	}

	return names
}

// About returns the recipes a test of r is about: r, and what provides what
// r requires, whose change can break r. The proxy of the route and what
// runs containers are the test's tools, which tests of their own cover.
func About(r *recipe.Recipe, c recipeCatalog) []string {
	names := []string{r.Name}

	for _, capability := range r.Requires {
		if p := provider(c, capability); p != nil && !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
		}
	}

	return names
}

// routeProxy is the proxy the route step installs when nothing the recipe
// requires is one.
const routeProxy = "nginx"

// routed reports whether the route step applies: the recipe has a route,
// and is not itself what serves routes.
func routed(r *recipe.Recipe) bool {
	return r.Route != nil && r.Proxy == nil
}

// provider returns the first recipe of the catalog, by name, that provides
// a capability.
func provider(c recipeCatalog, capability string) *recipe.Recipe {
	for _, r := range c.List() {
		if slices.Contains(r.Provides, capability) {
			return r
		}
	}

	return nil
}
