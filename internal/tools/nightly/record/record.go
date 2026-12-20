// Package record is the result file of one TestRecipe subtest: a recipe from
// one source on one release and architecture. The e2e suite writes one per
// subtest when BRRITO_E2E_RESULTS names a directory, each e2e job of the
// nightly uploads its directory, and the nightly's report job reads them
// all into the status table.
//
// The type lives here, and not in the suite, so that the suite and the
// report agree on the file by the compiler and not by a field name in two
// places.
package record

import (
	"encoding/json/v2"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/recipetest"
	"github.com/autobrr/brrito/pkg/errors"
)

// Schema is the version of the file. A change a reader of an older one
// would misread bumps it.
const Schema = 1

// Results of a record.
const (
	Pass = "pass"
	Fail = "fail"
	// Unsupported is a subtest that skipped because the release cannot
	// take the recipe from the source: the recipe's own [unsupported], or
	// what runs its containers'. Reason says why.
	Unsupported = "unsupported"
)

// Record is how one subtest went.
type Record struct {
	Schema int `json:"schema"`
	// Test is the subtest's name, as TestRecipe/prebuilt/sonarr.
	Test    string `json:"test"`
	Recipe  string `json:"recipe"`
	Source  string `json:"source"`
	Release string `json:"release"`
	Arch    string `json:"arch"`
	// VM reports whether the machine was a virtual machine. The nightly
	// runs the suite in a Debian 13 VM as well, so a cell can have two
	// records.
	VM     bool   `json:"vm,omitzero"`
	Result string `json:"result"`
	Reason string `json:"reason,omitzero"`
	// Step is the step that failed, and Detail why. A failure outside the
	// steps, such as a machine that never launched, has no step.
	Step    string  `json:"step,omitzero"`
	Detail  string  `json:"detail,omitzero"`
	Seconds float64 `json:"seconds"`
	Steps   []Step  `json:"steps,omitzero"`
}

// Step is how one step of the life cycle went.
type Step struct {
	Name    string  `json:"name"`
	Result  string  `json:"result"`
	Detail  string  `json:"detail,omitzero"`
	Seconds float64 `json:"seconds"`
}

// FromResult makes the record of a test that ran its steps. err is what
// Run returned.
func FromResult(rec Record, res recipetest.Result, err error) Record {
	rec.Schema = Schema
	rec.Recipe = res.Recipe
	rec.Source = res.Source
	rec.Release = cmpOr(res.Release, rec.Release)
	rec.Arch = cmpOr(res.Arch, rec.Arch)
	rec.Seconds = seconds(res.Elapsed)
	rec.Result = Pass

	for _, s := range res.Steps {
		rec.Steps = append(rec.Steps, Step{Name: s.Name, Result: string(s.Outcome), Detail: s.Detail, Seconds: seconds(s.Elapsed)})
	}

	switch failed, ok := res.Failed(); {
	case res.Skipped != "":
		rec.Result = Unsupported
		rec.Reason = res.Skipped
	case ok:
		rec.Result = Fail
		rec.Step = failed.Name
		rec.Detail = failed.Detail
	case err != nil:
		// The context ended between steps, or the recipe had no such
		// source.
		rec.Result = Fail
		rec.Detail = err.Error()
	}

	return rec
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

func seconds(d time.Duration) float64 {
	return float64(d.Round(100*time.Millisecond)) / float64(time.Second)
}

// Name is the file a record is written to in its directory. Every field
// that tells two cells apart is in it, so the records of one job, and of
// the jobs of a run once downloaded into one directory, never collide.
func (r Record) Name() string {
	machine := "container"
	if r.VM {
		machine = "vm"
	}

	return strings.Join([]string{r.Release, r.Arch, machine, r.Source, r.Recipe}, "_") + ".json"
}

// Write writes a record into dir, which it makes when it is not there.
func Write(dir string, r Record) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return errors.Wrap(err, "could not make %s", dir)
	}

	data, err := json.Marshal(r)
	if err != nil {
		return errors.Wrap(err, "could not encode the record of %s", r.Test)
	}

	path := filepath.Join(dir, r.Name())
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil { //nolint:gosec // the results are published
		return errors.Wrap(err, "could not write %s", path)
	}

	return nil
}

// ReadAll reads every record under dir, in the order of their paths. A file
// of a schema it does not know is an error, so a report never reads a
// record it would misread. A dir that is not there holds none: a run whose
// e2e jobs all died uploaded nothing, and its table is every cell untested.
func ReadAll(dir string) ([]Record, error) {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	var paths []string

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.IsDir() && strings.HasSuffix(path, ".json") {
			paths = append(paths, path)
		}

		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "could not list the records in %s", dir)
	}

	slices.Sort(paths)

	records := make([]Record, 0, len(paths))

	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, errors.Wrap(err, "could not read %s", path)
		}

		var r Record
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, errors.Wrap(err, "could not decode %s", path)
		}

		if r.Schema != Schema {
			return nil, errors.New("%s is a record of schema %d, and this reads %d", path, r.Schema, Schema)
		}

		records = append(records, r)
	}

	return records, nil
}
