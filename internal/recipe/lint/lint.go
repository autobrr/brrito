// Package lint checks a recipe the way brrito recipe lint does. An error is
// what recipe.Parse refuses, so lint adds no second set of rules that could
// disagree with the one an install goes by. A warning is a convention of the
// catalog that Parse has no business refusing, each with a code of its own.
package lint

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipe/upstream"
	"github.com/autobrr/brrito/pkg/errors"
)

type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// The code of each finding.
const (
	// CodeParse is what recipe.Parse refuses, and a recipe whose name is not
	// its directory's, which the catalog refuses.
	CodeParse = "parse"
	// CodeOnline is a URL or an image of the newest version that upstream
	// no longer serves, found by --online.
	CodeOnline = "online"

	CodeLockForm    = "lock-form"
	CodeLockPins    = "lock-pins"
	CodeLockArch    = "lock-arch"
	CodeHealth      = "health"
	CodeDescription = "description"
	CodeHookSize    = "hook-size"
	CodeDocs        = "docs"
	CodeUpstream    = "upstream"
)

// Warnings returns the code of every warning.
func Warnings() []string {
	return []string{CodeLockForm, CodeLockPins, CodeLockArch, CodeUpstream, CodeHealth, CodeDescription, CodeHookSize, CodeDocs}
}

const (
	// maxDescription is what fits on a line of brrito recipe list beside
	// the name.
	maxDescription = 72
	// maxHookLines is where a hook's size becomes a warning. PLAN.md's
	// risk 7: shell run as root is the part that stays hard to test, so
	// its growth has to show.
	maxHookLines = 50
)

const (
	recipeFile = "recipe.toml"
	lockFile   = "versions.lock"
)

// Finding is one thing lint found in a recipe.
type Finding struct {
	Severity Severity
	Code     string
	// File is the path in the recipe, such as versions.lock, and empty for
	// a finding about no one file.
	File string
	// Line counts from 1, and is 0 when the finding is about no one line.
	Line    int
	Message string
	// Fixed is a finding --fix took care of.
	Fixed bool
}

// Fails reports whether the finding fails a run. An error always does. A
// warning does under --strict, except lock-pins: every new recipe has one
// version until its first bump.
func (f Finding) Fails(strict bool) bool {
	switch {
	case f.Fixed:
		return false
	case f.Severity == SeverityError:
		return true
	default:
		return strict && f.Code != CodeLockPins
	}
}

// Hook is the size of a hook's script, which lint reports always.
type Hook struct {
	Name   string
	Script string
	// Lines counts the lines of the script that are neither blank nor only
	// a comment.
	Lines int
}

// Report is what lint found in one recipe.
type Report struct {
	Recipe   string
	Hooks    []Hook
	Findings []Finding
}

// Target is a recipe to lint.
type Target struct {
	// Name is the name of the recipe's directory, which its own name has to
	// be.
	Name string
	FS   fs.FS
	// Dir is where the recipe is on disk, as an absolute path, and empty
	// for one of the binary. The docs check and --fix need it.
	Dir string
}

// files is the machine as lint uses it: to find a recipe's docs, and to
// rewrite its lock.
type files interface {
	Stat(name string) (host.FileInfo, error)
	Lstat(name string) (host.FileInfo, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
}

type Linter struct {
	files  files
	fix    bool
	online *online
}

func NewLinter(files files) *Linter {
	return &Linter{files: files}
}

// SetFix has lint rewrite a lock that is not in its canonical form, of a
// recipe on disk.
func (l *Linter) SetFix(fix bool) {
	l.fix = fix
}

// Lint checks one recipe. The error is lint's own failure, such as a lock
// --fix could not write, and never a finding.
func (l *Linter) Lint(ctx context.Context, target Target) (Report, error) {
	report := Report{Recipe: target.Name}

	r, err := recipe.Parse(target.FS)
	if err != nil {
		report.Findings = append(report.Findings, parseFinding(err))

		return report, nil
	}

	if r.Name != target.Name {
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Code:     CodeParse,
			File:     recipeFile,
			Message:  fmt.Sprintf("its name is '%s', which must match the directory, %s", r.Name, target.Name),
		})

		return report, nil
	}

	report.Hooks = hooks(r)
	report.add(checkDescription(r)...)
	report.add(checkHealth(r)...)
	report.add(checkHookSize(report.Hooks)...)

	docs, err := l.checkDocs(target)
	if err != nil {
		return report, err
	}

	report.add(docs...)

	upstreamFindings, err := checkUpstream(target, r)
	if err != nil {
		return report, err
	}

	report.add(upstreamFindings...)

	if r.Packaged() {
		return report, nil
	}

	form, err := l.checkLockForm(target, r)
	if err != nil {
		return report, err
	}

	report.add(form...)
	report.add(checkLockPins(r)...)
	report.add(checkLockArch(r)...)

	if l.online != nil {
		findings := l.online.check(ctx, r)

		// A stopped run asked nothing, and its failures are not
		// upstream's.
		if err := ctx.Err(); err != nil {
			return report, errors.Wrap(err, "could not ask upstream")
		}

		report.add(findings...)
	}

	return report, nil
}

func (r *Report) add(findings ...Finding) {
	r.Findings = append(r.Findings, findings...)
}

// parseFinding is the error Parse returned, at the file and the line the
// TOML decoder gave.
func parseFinding(err error) Finding {
	finding := Finding{Severity: SeverityError, Code: CodeParse, Message: err.Error()}

	if file, ok := errors.AsType[*recipe.FileError](err); ok {
		finding.File = file.File
		finding.Line = file.Line
	}

	return finding
}

func checkDescription(r *recipe.Recipe) []Finding {
	var findings []Finding

	warn := func(format string, args ...any) {
		findings = append(findings, Finding{
			Severity: SeverityWarning,
			Code:     CodeDescription,
			File:     recipeFile,
			Message:  fmt.Sprintf(format, args...),
		})
	}

	// Parse refuses an empty description, so none is missing here.
	if n := utf8.RuneCountInString(r.Description); n > maxDescription {
		warn("description has %d characters, past %d", n, maxDescription)
	}

	if strings.HasSuffix(r.Description, ".") {
		warn("description ends in a full stop")
	}

	switch {
	case r.Homepage == "":
		warn("no homepage")
	case !strings.HasPrefix(r.Homepage, "https://"):
		warn("homepage '%s' is not https", r.Homepage)
	}

	return findings
}

// checkHealth wants a health check of an app an owner runs. A machine's app
// that has none, such as a proxy whose unit is the package's, is left be.
func checkHealth(r *recipe.Recipe) []Finding {
	if r.Machine() || r.Health != nil {
		return nil
	}

	return []Finding{{
		Severity: SeverityWarning,
		Code:     CodeHealth,
		File:     recipeFile,
		Message:  "no [health], so an install cannot tell an app that runs from one that crashes",
	}}
}

func hooks(r *recipe.Recipe) []Hook {
	each := r.Hooks.Each()
	sizes := make([]Hook, 0, len(each))

	for _, name := range slices.Sorted(maps.Keys(each)) {
		script := each[name].Script
		sizes = append(sizes, Hook{Name: name, Script: script, Lines: codeLines(r.Scripts[script])})
	}

	return sizes
}

// codeLines counts the lines of a script that are neither blank nor only a
// comment, so a hook that explains itself is not held against it.
func codeLines(script string) int {
	n := 0

	for line := range strings.Lines(script) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			n++
		}
	}

	return n
}

func checkHookSize(hooks []Hook) []Finding {
	var findings []Finding

	for _, hook := range hooks {
		if hook.Lines <= maxHookLines {
			continue
		}

		findings = append(findings, Finding{
			Severity: SeverityWarning,
			Code:     CodeHookSize,
			File:     hook.Script,
			Message:  fmt.Sprintf("hook %s has %d lines, past %d", hook.Name, hook.Lines, maxHookLines),
		})
	}

	return findings
}

// checkUpstream wants an upstream.toml that parses beside a lock, which the
// bump bot reads to keep the lock current, and none beside a recipe whose
// app comes as a package and has no version to follow.
func checkUpstream(target Target, r *recipe.Recipe) ([]Finding, error) {
	_, err := fs.Stat(target.FS, upstream.File)

	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return nil, errors.Wrap(err, "could not read %s of %s", upstream.File, target.Name)
	case r.Packaged() && err == nil:
		return []Finding{{
			Severity: SeverityWarning,
			Code:     CodeUpstream,
			File:     upstream.File,
			Message:  "the app comes as a package of the release, so there is no version to follow: remove the file",
		}}, nil
	case r.Packaged():
		return nil, nil
	case err != nil:
		return []Finding{{
			Severity: SeverityWarning,
			Code:     CodeUpstream,
			Message:  fmt.Sprintf("no %s, so the bot cannot bump the lock", upstream.File),
		}}, nil
	}

	if _, err := upstream.Parse(target.FS, r); err != nil {
		finding := Finding{Severity: SeverityWarning, Code: CodeUpstream, File: upstream.File, Message: err.Error()}

		if file, ok := errors.AsType[*recipe.FileError](err); ok {
			finding.Line = file.Line
		}

		return []Finding{finding}, nil
	}

	return nil, nil
}

// checkDocs wants docs/<name>.md of a recipe in a checkout of brrito: a
// directory recipes/<name> beside a directory docs. A recipe elsewhere has
// nowhere its docs would go.
func (l *Linter) checkDocs(target Target) ([]Finding, error) {
	if target.Dir == "" {
		return nil, nil
	}

	recipes := filepath.Dir(filepath.Clean(target.Dir))
	if filepath.Base(recipes) != "recipes" {
		return nil, nil
	}

	docs := filepath.Join(filepath.Dir(recipes), "docs")

	info, err := l.files.Stat(docs)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil, nil
	}

	if err != nil {
		return nil, errors.Wrap(err, "could not look for docs of %s", target.Name)
	}

	_, err = l.files.Stat(filepath.Join(docs, target.Name+".md"))

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return []Finding{{
			Severity: SeverityWarning,
			Code:     CodeDocs,
			Message:  fmt.Sprintf("no docs/%s.md", target.Name),
		}}, nil
	case err != nil:
		return nil, errors.Wrap(err, "could not look for docs of %s", target.Name)
	}

	return nil, nil
}

// checkLockForm compares the lock with its canonical form, and with --fix
// writes that form over a lock on disk.
func (l *Linter) checkLockForm(target Target, r *recipe.Recipe) ([]Finding, error) {
	have, err := fs.ReadFile(target.FS, lockFile)
	if err != nil {
		return nil, errors.Wrap(err, "could not read %s of %s", lockFile, target.Name)
	}

	want := r.Lock.Format(r.Variants)
	if bytes.Equal(have, want) {
		return nil, nil
	}

	finding := Finding{
		Severity: SeverityWarning,
		Code:     CodeLockForm,
		File:     lockFile,
		Line:     firstDifference(have, want),
		Message:  "not in its canonical form: brrito recipe lint --fix on the recipe's directory rewrites it",
	}

	if !l.fix || target.Dir == "" {
		return []Finding{finding}, nil
	}

	name := filepath.Join(target.Dir, lockFile)

	info, err := l.files.Lstat(name)
	if err != nil {
		return nil, errors.Wrap(err, "could not fix %s", name)
	}

	// The write goes to a new file renamed over the lock, which would put
	// a file in place of the link and leave what it points to as it was.
	if info.IsSymlink() {
		finding.Message = "not in its canonical form, and a symlink, which --fix leaves alone: rewrite the file it points to"

		return []Finding{finding}, nil
	}

	if err := l.files.WriteFile(name, want, info.Mode.Perm()); err != nil {
		return nil, errors.Wrap(err, "could not fix %s", name)
	}

	finding.Fixed = true
	finding.Message = "rewritten in its canonical form"

	return []Finding{finding}, nil
}

// firstDifference returns the first line on which two files differ,
// counted from 1.
func firstDifference(a, b []byte) int {
	left, right := bytes.SplitAfter(a, []byte("\n")), bytes.SplitAfter(b, []byte("\n"))

	for n := range min(len(left), len(right)) {
		if !bytes.Equal(left[n], right[n]) {
			return n + 1
		}
	}

	return min(len(left), len(right)) + 1
}

// checkLockPins warns of a kind of source the lock holds one version of.
// The upgrade test needs two to move between.
func checkLockPins(r *recipe.Recipe) []Finding {
	var findings []Finding

	for _, kind := range r.Source.Kinds() {
		var versions []string

		for _, v := range r.Lock.Versions {
			if hasKind(v, kind) {
				versions = append(versions, v.Version)
			}
		}

		if len(versions) != 1 {
			continue
		}

		findings = append(findings, Finding{
			Severity: SeverityWarning,
			Code:     CodeLockPins,
			File:     lockFile,
			Message:  fmt.Sprintf("%s has one version, %s, so an upgrade has nothing to move from", kind, versions[0]),
		})
	}

	return findings
}

func hasKind(v recipe.LockVersion, kind string) bool {
	switch kind {
	case recipe.SourcePrebuilt:
		return len(v.Prebuilt) > 0
	case recipe.SourceImage:
		return len(v.Images) > 0
	case recipe.SourceBuild:
		return len(v.Builds) > 0
	default:
		return false
	}
}

// checkLockArch warns of a download or an image of a version that one
// architecture has and the other lacks. A build is of both by its
// validation.
func checkLockArch(r *recipe.Recipe) []Finding {
	var findings []Finding

	for _, v := range r.Lock.Versions {
		prebuilt := map[string][]string{}
		for _, a := range v.Prebuilt {
			label := recipe.FormatVariants(a.Variants)
			prebuilt[label] = append(prebuilt[label], a.Arch)
		}

		images := map[string][]string{}
		for _, i := range v.Images {
			label := recipe.FormatVariants(i.Variants)
			images[label] = append(images[label], i.Arch...)
		}

		for _, group := range []struct {
			kind  string
			archs map[string][]string
		}{{recipe.SourcePrebuilt, prebuilt}, {recipe.SourceImage, images}} {
			for _, label := range slices.Sorted(maps.Keys(group.archs)) {
				for _, arch := range missingArchs(group.archs[label]) {
					what := strings.TrimSpace(group.kind + " " + label)
					findings = append(findings, Finding{
						Severity: SeverityWarning,
						Code:     CodeLockArch,
						File:     lockFile,
						Message:  fmt.Sprintf("version %s has a %s for %s and none for %s", v.Version, what, strings.Join(group.archs[label], ", "), arch),
					})
				}
			}
		}
	}

	return findings
}

// architectures are those brrito installs on, as the lock names them.
var architectures = []string{"amd64", "arm64"}

func missingArchs(have []string) []string {
	return slices.DeleteFunc(slices.Clone(architectures), func(arch string) bool { return slices.Contains(have, arch) })
}
