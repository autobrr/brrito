package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/autobrr/brrito/internal/buildinfo"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipe/lint"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

// recipeFiles is the machine as brrito recipe uses it: to find a recipe's
// docs, to rewrite its lock, and for bump to keep a download while cosign
// or gh checks it.
type recipeFiles interface {
	Stat(name string) (host.FileInfo, error)
	Lstat(name string) (host.FileInfo, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	CreateFile(name string, r io.Reader, perm fs.FileMode) error
	RemoveAll(name string) error
	Run(ctx context.Context, cmd host.Command) (host.Result, error)
}

// CommandRecipe is the group of commands for people who write recipes. None
// of them needs root or changes the machine.
func CommandRecipe(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "recipe",
		Short: "Tools for writing recipes",
		// A group that runs nothing prints its help for a command it does
		// not have, and passes. A group that takes no arguments has cobra
		// refuse it as an unknown command, which is bad input.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	command.AddCommand(CommandRecipeList(a))
	command.AddCommand(CommandRecipeLint(a))
	command.AddCommand(CommandRecipeSchema())
	command.AddCommand(CommandRecipeBump(a))
	command.AddCommand(CommandRecipeTest(a))

	return command
}

func CommandRecipeList(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "list",
		Short: "List the recipes brrito can install",
		Long: `List the recipes this brrito can install, each with its description, its
sources and the versions its lock pins. A * marks the source an install
takes when none is named.`,
		Example: "  brrito recipe list\n  brrito recipe list --output=json",
		Args:    cobra.NoArgs,
	}

	var output string

	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, _ []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		c, err := catalog.NewCatalog(a.recipes)
		if err != nil {
			return errors.Wrap(err, "could not load recipes")
		}

		return out.recipes(c.List())
	}

	return command
}

func CommandRecipeLint(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "lint [<name> | <dir>]...",
		Short: "Check recipes",
		Long: `Check recipes of this brrito by name, or recipe directories on disk, or
every recipe of this brrito when given none. A directory is a path with a
slash in it, such as ./recipes/sonarr, and stands in for the recipe of its
name.

An error is what an install would refuse. A warning is a convention of the
catalog, with a code:

  lock-form    the lock is not in its canonical form, which --fix writes
  lock-pins    a source has one version only, so an upgrade has nothing to
               move from
  lock-arch    a download or an image of a version is there for one
               architecture and not the other
  upstream     a recipe with a lock has no upstream.toml, which brrito
               recipe bump reads, or one that does not parse
  health       an app an owner runs has no [health]
  description  the description is over 72 characters or ends in a full
               stop, or the homepage is not https
  hook-size    a hook has more than 50 lines that are not blank or comments
  docs         no docs/<name>.md, for a recipe in a checkout of brrito

The lines of each hook are printed always. --online asks upstream for each
URL and image digest of the newest version of each source, and downloads
nothing: it tells that a URL answers, not that its bytes match the lock.`,
		Example: `  brrito recipe lint
  brrito recipe lint ./recipes/sonarr --fix
  brrito recipe lint --strict ./recipes/*/
  brrito recipe lint sonarr --online --output=json`,
	}

	var opts lintOptions

	addOutputFlag(command, &opts.output)
	command.Flags().BoolVar(&opts.online, "online", false, "ask upstream for each URL and image of the newest version")
	command.Flags().BoolVar(&opts.strict, "strict", false, "fail on a warning, except lock-pins")
	command.Flags().BoolVar(&opts.fix, "fix", false, "rewrite a lock that is not in its canonical form")
	command.Flags().StringSliceVar(&opts.allow, "allow", nil, "a warning --strict lets pass, as a code or <recipe>:<code>")

	command.RunE = func(cmd *cobra.Command, args []string) error {
		return runRecipeLint(cmd, a, args, opts)
	}

	return command
}

type lintOptions struct {
	output string
	online bool
	strict bool
	fix    bool
	allow  []string
}

func runRecipeLint(cmd *cobra.Command, a *app, args []string, opts lintOptions) error {
	out, err := newPrinter(cmd.OutOrStdout(), opts.output)
	if err != nil {
		return err
	}

	allowed, err := parseAllow(opts.allow)
	if err != nil {
		return err
	}

	targets, err := lintTargets(a.recipes, args, opts.fix)
	if err != nil {
		return err
	}

	linter := lint.NewLinter(a.files)
	linter.SetFix(opts.fix)

	if opts.online {
		linter.SetOnline(a.client, "brrito/"+buildinfo.Version)
	}

	results := make([]lintResult, 0, len(targets))

	for _, target := range targets {
		report, err := linter.Lint(cmd.Context(), target.target)
		if err != nil {
			return errors.Wrap(err, "could not lint %s", target.shown)
		}

		results = append(results, lintResult{lintTarget: target, report: report})
	}

	failed, err := out.lint(results, opts.strict, allowed)
	if err != nil {
		return err
	}

	if failed > 0 {
		return errors.New("lint failed")
	}

	return nil
}

// lintTarget is a recipe to lint and how a path in it is shown: by the
// directory as it was given, or by the name of a recipe of the binary.
type lintTarget struct {
	target lint.Target
	shown  string
}

// lintTargets resolves the arguments into recipes, with every directory
// laid over the binary's catalog.
func lintTargets(base fs.FS, args []string, fix bool) ([]lintTarget, error) {
	names, err := catalog.Names(base)
	if err != nil {
		return nil, errors.Wrap(err, "could not load recipes")
	}

	if len(args) == 0 {
		if fix {
			return nil, errors.Invalid("--fix rewrites a recipe on disk: name its directory, such as ./recipes/<name>")
		}

		args = names
	}

	var (
		targets = make([]lintTarget, 0, len(args))
		dirs    = map[string]fs.FS{}
	)

	for _, arg := range args {
		target, err := lintTargetOf(arg, names, fix)
		if err != nil {
			return nil, err
		}

		name := target.target.Name

		if slices.ContainsFunc(targets, func(t lintTarget) bool { return t.target.Name == name }) {
			return nil, errors.Invalid("recipe %s is named twice", name)
		}

		if dir := target.target.Dir; dir != "" {
			dirs[name] = os.DirFS(dir)
		}

		targets = append(targets, target)
	}

	overlay := catalog.Overlay(base, dirs)

	for n := range targets {
		name := targets[n].target.Name

		targets[n].target.FS, err = fs.Sub(overlay, name)
		if err != nil {
			return nil, errors.Wrap(err, "could not open recipe %s", name)
		}
	}

	return targets, nil
}

func lintTargetOf(arg string, names []string, fix bool) (lintTarget, error) {
	if !strings.Contains(arg, "/") && arg != "." && arg != ".." {
		if !slices.Contains(names, arg) {
			return lintTarget{}, errors.Invalid("no recipe named %s: name a directory with a slash, such as ./%s", arg, arg)
		}

		if fix {
			return lintTarget{}, errors.Invalid("--fix rewrites a recipe on disk: name its directory, such as ./recipes/%s", arg)
		}

		return lintTarget{target: lint.Target{Name: arg}, shown: arg}, nil
	}

	dir, err := filepath.Abs(arg)
	if err != nil {
		return lintTarget{}, errors.Wrap(err, "could not find %s", arg)
	}

	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return lintTarget{}, errors.Invalid("%s is not a directory", arg)
	}

	if name := filepath.Base(dir); !fs.ValidPath(name) || name == "." {
		return lintTarget{}, errors.Invalid("%s is no recipe's directory", arg)
	}

	return lintTarget{target: lint.Target{Name: filepath.Base(dir), Dir: dir}, shown: filepath.Clean(arg)}, nil
}

// allowList is --allow: the warnings --strict lets pass, each a warning's
// code, which every recipe may have, or a recipe's name and a code. An
// error is never allowed.
type allowList struct {
	entries []string
	used    map[string]bool
}

func parseAllow(entries []string) (*allowList, error) {
	for _, entry := range entries {
		_, code, ok := strings.Cut(entry, ":")
		if !ok {
			code = entry
		}

		if !slices.Contains(lint.Warnings(), code) {
			return nil, errors.Invalid("--allow %s: '%s' is not a warning's code, which are %s", entry, code, strings.Join(lint.Warnings(), ", "))
		}
	}

	return &allowList{entries: entries, used: map[string]bool{}}, nil
}

// allows reports whether a recipe's warning is allowed, and marks the
// entries that allow it as used.
func (l *allowList) allows(recipe, code string) bool {
	allowed := false

	for _, entry := range l.entries {
		if entry == code || entry == recipe+":"+code {
			l.used[entry] = true
			allowed = true
		}
	}

	return allowed
}

// unused returns the entries no warning matched. The list is debt, and an
// entry that outlived its warning would let the next one pass unseen.
func (l *allowList) unused() []string {
	return slices.DeleteFunc(slices.Clone(l.entries), func(entry string) bool { return l.used[entry] })
}

type lintResult struct {
	lintTarget

	report lint.Report
}

// location names a file of a recipe as a person finds it: under the
// directory they named, or under the recipe's name for one of the binary.
func (r lintResult) location(file string) string {
	switch {
	case file == "":
		return r.shown
	case r.target.Dir != "":
		return filepath.Join(r.shown, file)
	default:
		return path.Join(r.shown, file)
	}
}

type lintJSON struct {
	Recipes []lintRecipeJSON `json:"recipes"`
	// UnusedAllow lists the --allow entries no warning matched.
	UnusedAllow []string `json:"unused_allow"`
	Failed      bool     `json:"failed"`
}

type lintRecipeJSON struct {
	Name string `json:"name"`
	// Dir is the directory as it was named, left out for a recipe of the
	// binary.
	Dir      string            `json:"dir,omitzero"`
	Hooks    []lintHookJSON    `json:"hooks"`
	Findings []lintFindingJSON `json:"findings"`
}

type lintHookJSON struct {
	Name   string `json:"name"`
	Script string `json:"script"`
	Lines  int    `json:"lines"`
}

type lintFindingJSON struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	File     string `json:"file,omitzero"`
	Line     int    `json:"line,omitzero"`
	Message  string `json:"message"`
	// Fails is whether the finding fails the run, with --strict and
	// --allow as they were given.
	Fails   bool `json:"fails"`
	Allowed bool `json:"allowed,omitzero"`
	Fixed   bool `json:"fixed,omitzero"`
}

// lintCounts are the findings of a run by kind, for the closing line.
type lintCounts struct {
	failed, errors, warnings, fixed int
}

// lint prints what lint found and returns how many recipes failed.
func (p *printer) lint(results []lintResult, strict bool, allowed *allowList) (int, error) {
	var (
		doc    = lintJSON{Recipes: make([]lintRecipeJSON, 0, len(results))}
		counts lintCounts
	)

	for _, result := range results {
		doc.Recipes = append(doc.Recipes, p.lintRecipe(result, strict, allowed, &counts))
	}

	doc.UnusedAllow = allowed.unused()

	// Under --strict a stale entry fails the run, as the warning it was
	// for would have.
	failed := counts.failed
	if strict && len(doc.UnusedAllow) > 0 {
		failed++
	}

	if p.json {
		doc.Failed = failed > 0

		return failed, p.value(doc)
	}

	for _, entry := range doc.UnusedAllow {
		p.line("--allow %s matched no warning: take it out", entry)
	}

	summary := fmt.Sprintf("%s: %s, %s", plural(len(results), "recipe"), plural(counts.errors, "error"), plural(counts.warnings, "warning"))
	if counts.fixed > 0 {
		summary += fmt.Sprintf(", %d fixed", counts.fixed)
	}

	p.line("%s", summary)

	return failed, nil
}

// lintRecipe prints the hooks and the findings of one recipe, and counts
// them.
func (p *printer) lintRecipe(result lintResult, strict bool, allowed *allowList, counts *lintCounts) lintRecipeJSON {
	report := result.report
	entry := lintRecipeJSON{
		Name:     report.Recipe,
		Hooks:    make([]lintHookJSON, 0, len(report.Hooks)),
		Findings: make([]lintFindingJSON, 0, len(report.Findings)),
	}

	if result.target.Dir != "" {
		entry.Dir = result.shown
	}

	// A hook past its size has a warning that says so, in place of the
	// line every hook gets.
	for _, hook := range report.Hooks {
		entry.Hooks = append(entry.Hooks, lintHookJSON{Name: hook.Name, Script: hook.Script, Lines: hook.Lines})

		if !slices.ContainsFunc(report.Findings, func(f lint.Finding) bool { return f.Code == lint.CodeHookSize && f.File == hook.Script }) {
			p.line("%s: hook %s has %s", result.location(hook.Script), hook.Name, plural(hook.Lines, "line"))
		}
	}

	failed := false

	for _, f := range report.Findings {
		isAllowed := f.Severity == lint.SeverityWarning && allowed.allows(report.Recipe, f.Code)
		fails := f.Fails(strict) && !isAllowed
		failed = failed || fails

		switch {
		case f.Fixed:
			counts.fixed++
		case f.Severity == lint.SeverityError:
			counts.errors++
		default:
			counts.warnings++
		}

		entry.Findings = append(entry.Findings, lintFindingJSON{
			Severity: string(f.Severity),
			Code:     f.Code,
			File:     f.File,
			Line:     f.Line,
			Message:  f.Message,
			Fails:    fails,
			Allowed:  isAllowed,
			Fixed:    f.Fixed,
		})

		p.line("%s", findingLine(result, f, isAllowed))
	}

	if failed {
		counts.failed++
	}

	return entry
}

// findingLine writes a finding as a compiler does: where, then what.
func findingLine(result lintResult, f lint.Finding, allowed bool) string {
	where := result.location(f.File)
	if f.Line > 0 {
		where = fmt.Sprintf("%s:%d", where, f.Line)
	}

	what := string(f.Severity)
	if f.Fixed {
		what = "fixed"
	}

	line := fmt.Sprintf("%s: %s %s: %s", where, what, f.Code, f.Message)
	if allowed {
		line += " (allowed)"
	}

	return line
}

func plural(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, noun)
	}

	return fmt.Sprintf("%d %ss", n, noun)
}

// recipeListJSON is the catalog as brrito recipe list prints it, which
// tools read, the builds repo among them. Each version holds its lock entry
// as the lock has it, under the lock's own keys.
type recipeListJSON struct {
	Recipes []recipeJSON `json:"recipes"`
}

type recipeJSON struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Homepage    string            `json:"homepage,omitzero"`
	Provides    []string          `json:"provides"`
	Requires    []string          `json:"requires"`
	Sources     recipeSourcesJSON `json:"sources"`
	Variants    []variantJSON     `json:"variants"`
	// Versions is empty for an app from a package, whose version is the
	// release's.
	Versions []lockVersionJSON `json:"versions"`
}

type recipeSourcesJSON struct {
	// Default is the kind an install takes when none is named.
	Default string   `json:"default"`
	Kinds   []string `json:"kinds"`
	// Builders are those a build may run on, for a recipe with a build.
	Builders []string `json:"builders,omitzero"`
}

type variantJSON struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitzero"`
	Values      []string `json:"values"`
	Default     string   `json:"default"`
}

type lockVersionJSON struct {
	Version  string             `json:"version"`
	Prebuilt []lockArtifactJSON `json:"prebuilt"`
	Image    []lockImageJSON    `json:"image"`
	Build    []lockBuildJSON    `json:"build"`
}

type lockArtifactJSON struct {
	Arch     string            `json:"arch"`
	Variants map[string]string `json:"variants,omitzero"`
	URL      string            `json:"url"`
	SHA256   string            `json:"sha256"`
	Extra    []lockExtraJSON   `json:"extra,omitzero"`
}

type lockExtraJSON struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type lockImageJSON struct {
	Arch     []string          `json:"arch"`
	Variants map[string]string `json:"variants,omitzero"`
	Image    string            `json:"image"`
	Digest   string            `json:"digest"`
}

type lockBuildJSON struct {
	Variants map[string]string     `json:"variants,omitzero"`
	Source   []lockBuildSourceJSON `json:"source"`
}

type lockBuildSourceJSON struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Builder string `json:"builder,omitzero"`
	Arch    string `json:"arch,omitzero"`
}

func (p *printer) recipes(list []*recipe.Recipe) error {
	if p.json {
		doc := recipeListJSON{Recipes: make([]recipeJSON, 0, len(list))}
		for _, r := range list {
			doc.Recipes = append(doc.Recipes, newRecipeJSON(r))
		}

		return p.value(doc)
	}

	table := tabwriter.NewWriter(p.w, 0, 0, 2, ' ', 0)

	fmt.Fprintln(table, "NAME\tVERSIONS\tSOURCES\tDESCRIPTION")

	for _, r := range list {
		versions := make([]string, 0, len(r.Lock.Versions))
		for _, v := range r.Lock.Versions {
			versions = append(versions, v.Version)
		}

		sources := make([]string, 0, len(r.Source.Kinds()))
		for _, kind := range r.Source.Kinds() {
			if kind == r.Source.Default {
				kind += "*"
			}

			sources = append(sources, kind)
		}

		fmt.Fprintln(table, strings.Join([]string{
			r.Name,
			cmp.Or(strings.Join(versions, ", "), "-"),
			strings.Join(sources, ", "),
			r.Description,
		}, "\t"))
	}

	if err := table.Flush(); err != nil {
		return errors.Wrap(err, "could not write output")
	}

	return nil
}

func newRecipeJSON(r *recipe.Recipe) recipeJSON {
	out := recipeJSON{
		Name:        r.Name,
		Description: r.Description,
		Homepage:    r.Homepage,
		Provides:    slices.Clone(r.Provides),
		Requires:    slices.Clone(r.Requires),
		Sources: recipeSourcesJSON{
			Default: r.Source.Default,
			Kinds:   r.Source.Kinds(),
		},
		Variants: make([]variantJSON, 0, len(r.Variants)),
		Versions: make([]lockVersionJSON, 0, len(r.Lock.Versions)),
	}

	if r.Source.Build != nil {
		out.Sources.Builders = slices.Clone(r.Source.Build.Builders)
	}

	for _, name := range slices.Sorted(maps.Keys(r.Variants)) {
		v := r.Variants[name]
		out.Variants = append(out.Variants, variantJSON{Name: name, Description: v.Description, Values: v.Values, Default: v.Default})
	}

	for _, v := range r.Lock.Versions {
		out.Versions = append(out.Versions, newLockVersionJSON(v))
	}

	return out
}

func newLockVersionJSON(v recipe.LockVersion) lockVersionJSON {
	out := lockVersionJSON{
		Version:  v.Version,
		Prebuilt: make([]lockArtifactJSON, 0, len(v.Prebuilt)),
		Image:    make([]lockImageJSON, 0, len(v.Images)),
		Build:    make([]lockBuildJSON, 0, len(v.Builds)),
	}

	for _, a := range v.Prebuilt {
		artifact := lockArtifactJSON{Arch: a.Arch, Variants: a.Variants, URL: a.URL, SHA256: a.SHA256}

		for _, extra := range a.Extra {
			artifact.Extra = append(artifact.Extra, lockExtraJSON{Name: extra.Name, URL: extra.URL, SHA256: extra.SHA256})
		}

		out.Prebuilt = append(out.Prebuilt, artifact)
	}

	for _, i := range v.Images {
		out.Image = append(out.Image, lockImageJSON{Arch: i.Arch, Variants: i.Variants, Image: i.Image, Digest: i.Digest})
	}

	for _, b := range v.Builds {
		build := lockBuildJSON{Variants: b.Variants, Source: make([]lockBuildSourceJSON, 0, len(b.Sources))}

		for _, s := range b.Sources {
			build.Source = append(build.Source, lockBuildSourceJSON{Name: s.Name, URL: s.URL, SHA256: s.SHA256, Builder: s.Builder, Arch: s.Arch})
		}

		out.Build = append(out.Build, build)
	}

	return out
}
