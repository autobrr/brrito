// Command nightly builds the nightly's status table. It reads the result
// files TestRecipe wrote in each e2e job of the run, makes one cell of each
// recipe, source, release and architecture, says whose a failure was, and
// works out each recipe's quality level from the runs before. It runs with
// go run, from the nightly workflow's report job:
//
//	go run ./internal/tools/nightly -results <dir> -out <dir> -run <id> -commit <sha>
//
// Into -out, a checkout of the status branch, it writes status.json, the
// run under runs/, keeping the newest 30, and README.md with the table
// rendered. With -issue it writes the body of the issue a red night opens
// or updates. It writes red and title to $GITHUB_OUTPUT when the variable
// is set, and the table to $GITHUB_STEP_SUMMARY.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/tools/nightly/record"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"
)

// keepRuns is how many runs runs/ keeps.
const keepRuns = 30

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "nightly:", err)
		os.Exit(1)
	}
}

type options struct {
	results, out, issue, jobs string
	run                       int64
	url, repoURL, commit      string
	date                      string
}

func run(args []string, stdout io.Writer) error {
	opts, err := parse(args)
	if err != nil {
		return err
	}

	c, err := catalog.NewCatalog(recipes.FS)
	if err != nil {
		return errors.Wrap(err, "could not load the catalog")
	}

	records, err := record.ReadAll(opts.results)
	if err != nil {
		return errors.Wrap(err, "could not read the result files")
	}

	failedJobs, err := readJobs(opts.jobs)
	if err != nil {
		return err
	}

	s := status{
		Schema: statusSchema, Run: opts.run, URL: opts.url, Commit: opts.commit, Date: opts.date,
		Recipes: rows(c), Cells: cells(c, records), FailedJobs: failedJobs,
	}

	// What the branch and the issue show is the newest run, which is this
	// one but on a re-run of an older run's failed jobs.
	history, err := withHistory(opts.out, s)
	if err != nil {
		return err
	}

	s = history[0]

	table := readme(s, history)

	if err := writeAll(opts, s, history, table); err != nil {
		return err
	}

	n := countCells(s.Cells)
	if _, err := fmt.Fprintf(stdout, "%d records: %d cells passed, %d failed (%d upstream, %d brrito), %d not run, %d unsupported; %d jobs failed\n",
		len(records), n.pass, n.fail, n.upstream, n.brrito, n.untested, n.unsupported, len(failedJobs)); err != nil {
		return errors.Wrap(err, "could not write the summary")
	}

	if err := appendTo(os.Getenv("GITHUB_STEP_SUMMARY"), table); err != nil {
		return err
	}

	return appendTo(os.Getenv("GITHUB_OUTPUT"), fmt.Sprintf("red=%t\ntitle=%s\n", red(s), issueTitle))
}

func parse(args []string) (options, error) {
	var opts options

	flags := flag.NewFlagSet("nightly", flag.ContinueOnError)
	flags.StringVar(&opts.results, "results", "", "the directory of the run's result files, searched to any depth")
	flags.StringVar(&opts.out, "out", "", "the checkout of the status branch to write into")
	flags.StringVar(&opts.issue, "issue", "", "where to write the body of the issue of a red night")
	flags.StringVar(&opts.jobs, "jobs", "", "the run's jobs, one JSON object of name and conclusion a line, as gh api prints them")
	flags.Int64Var(&opts.run, "run", 0, "the id of the workflow run")
	flags.StringVar(&opts.url, "url", "", "the link to the workflow run")
	flags.StringVar(&opts.repoURL, "repo-url", "https://github.com/autobrr/brrito", "the link to the repository")
	flags.StringVar(&opts.commit, "commit", "", "the commit the run tested")
	flags.StringVar(&opts.date, "date", time.Now().UTC().Format(time.DateOnly), "the day of the run, in UTC")

	if err := flags.Parse(args); err != nil {
		return options{}, errors.Wrap(err, "could not read the arguments")
	}

	if opts.results == "" || opts.out == "" || opts.run == 0 || opts.commit == "" {
		return options{}, errors.New("-results, -out, -run and -commit are required")
	}

	if _, err := time.Parse(time.DateOnly, opts.date); err != nil {
		return options{}, errors.Wrap(err, "-date is not a day")
	}

	return opts, nil
}

// withHistory adds the run to the runs on the status branch, works out
// each recipe's level from them in each run from this one on, and returns
// them newest first.
func withHistory(out string, s status) ([]status, error) {
	history, err := readRuns(filepath.Join(out, "runs"))
	if err != nil {
		return nil, err
	}

	history = addRun(history, s)

	at := slices.IndexFunc(history, func(r status) bool { return r.Run == s.Run })
	if at < 0 {
		return nil, errors.New("run %d is older than the %d runs the status branch keeps", s.Run, keepRuns)
	}

	for i := at; i >= 0; i-- {
		run := history[i]
		run.Recipes = slices.Clone(run.Recipes)

		for j, row := range run.Recipes {
			if row.Missing == "" {
				run.Recipes[j].Level = level(row.Name, row.Default, history[i:])
			}
		}

		history[i] = run
	}

	return history, nil
}

// writeAll writes the status branch's files, and the issue's body.
func writeAll(opts options, s status, history []status, table string) error {
	if err := writeStatus(opts.out, s, history, opts.run); err != nil {
		return err
	}

	if err := os.WriteFile(filepath.Join(opts.out, "README.md"), []byte(table), 0o644); err != nil { //nolint:gosec // the branch is public
		return errors.Wrap(err, "could not write README.md")
	}

	if opts.issue == "" {
		return nil
	}

	if err := os.WriteFile(opts.issue, []byte(issue(s, opts.repoURL)), 0o644); err != nil { //nolint:gosec // the issue is public
		return errors.Wrap(err, "could not write %s", opts.issue)
	}

	return nil
}

// readJobs returns the names of the jobs that failed, were cancelled or
// timed out. A job still running, as the report job itself is, has no
// conclusion yet.
func readJobs(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.Wrap(err, "could not read %s", path)
	}

	var failed []string

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var j struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		}

		if err := json.Unmarshal([]byte(line), &j); err != nil {
			return nil, errors.Wrap(err, "could not decode a job in %s", path)
		}

		switch j.Conclusion {
		case "failure", "cancelled", "timed_out":
			failed = append(failed, j.Name)
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, errors.Wrap(err, "could not read %s", path)
	}

	slices.Sort(failed)

	return failed, nil
}

// readRuns reads the runs under dir, newest first. A missing dir is a
// status branch with no run yet.
func readRuns(dir string) ([]status, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, errors.Wrap(err, "could not list %s", dir)
	}

	var runs []status

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}

		path := filepath.Join(dir, e.Name())

		data, err := os.ReadFile(path)
		if err != nil {
			return nil, errors.Wrap(err, "could not read %s", path)
		}

		var s status
		if err := json.Unmarshal(data, &s); err != nil {
			return nil, errors.Wrap(err, "could not decode %s", path)
		}

		// A run of another schema says nothing this can read. It ages out
		// of the 30.
		if s.Schema != statusSchema {
			continue
		}

		runs = append(runs, s)
	}

	sortRuns(runs)

	return runs, nil
}

// addRun adds a run to the history, in place of an earlier report of the
// same run, which a re-run of its failed jobs gives, and keeps the newest
// keepRuns.
func addRun(history []status, s status) []status {
	history = slices.DeleteFunc(slices.Clone(history), func(r status) bool { return r.Run == s.Run })
	history = append(history, s)
	sortRuns(history)

	if len(history) > keepRuns {
		history = history[:keepRuns]
	}

	return history
}

// sortRuns orders runs newest first, by id, which GitHub gives out in
// order. The date is the day the run started, but a report made on a
// later day, as a re-run makes, must not move a run ahead of newer ones.
func sortRuns(runs []status) {
	slices.SortFunc(runs, func(a, b status) int {
		return cmp.Compare(b.Run, a.Run)
	})
}

func runFile(s status) string {
	return fmt.Sprintf("%s-%d.json", s.Date, s.Run)
}

// writeStatus writes status.json and runs/, which holds the history and
// nothing else.
func writeStatus(out string, s status, history []status, reported int64) error {
	data, err := encode(s)
	if err != nil {
		return err
	}

	if err := os.WriteFile(filepath.Join(out, "status.json"), data, 0o644); err != nil { //nolint:gosec // the branch is public
		return errors.Wrap(err, "could not write status.json")
	}

	dir := filepath.Join(out, "runs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return errors.Wrap(err, "could not make %s", dir)
	}

	keep := map[string]bool{}

	// The reported run, and the newer ones, whose levels it may change.
	// Files of older runs stay as they are.
	newer := true

	for _, run := range history {
		keep[runFile(run)] = true

		if !newer {
			continue
		}

		newer = run.Run != reported

		runData, err := encode(run)
		if err != nil {
			return err
		}

		if err := os.WriteFile(filepath.Join(dir, runFile(run)), runData, 0o644); err != nil { //nolint:gosec // the branch is public
			return errors.Wrap(err, "could not write %s", runFile(run))
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return errors.Wrap(err, "could not list %s", dir)
	}

	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}

		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return errors.Wrap(err, "could not remove %s", e.Name())
		}
	}

	return nil
}

// encode writes a status indented, so that the branch's history shows a
// night's change cell by cell.
func encode(s status) ([]byte, error) {
	data, err := json.Marshal(s, jsontext.WithIndent("  "))
	if err != nil {
		return nil, errors.Wrap(err, "could not encode the status of run %d", s.Run)
	}

	return append(data, '\n'), nil
}

// appendTo appends to a file GitHub Actions named, and does nothing when it
// named none.
func appendTo(path, content string) error {
	if path == "" {
		return nil
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // the path is GitHub Actions' own
	if err != nil {
		return errors.Wrap(err, "could not open %s", path)
	}

	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()

		return errors.Wrap(err, "could not write %s", path)
	}

	if err := f.Close(); err != nil {
		return errors.Wrap(err, "could not close %s", path)
	}

	return nil
}
