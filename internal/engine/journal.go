package engine

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	journalSchema = 1
	journalFile   = "journal.json"

	// A snapshot can hold a config file with what the app keeps secret.
	journalMode fs.FileMode = 0o600
	// The owner's unit runs through a link in the same directory.
	instanceDirMode fs.FileMode = 0o755
)

type journalFiles interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
}

// journal is the record of one apply: what the instance and each resource
// were before the apply touched them. An apply that fails walks it backwards
// to put all of it back.
//
// It is on disk before the step it describes runs. A brrito that is killed
// leaves it behind, and the next apply of the instance carries on with it,
// so that even after a crash a rollback returns to the state before the
// first attempt.
type journal struct {
	Schema int `json:"schema"`
	// Before is the instance as state held it, null for a new instance.
	Before *state.Instance `json:"before"`
	Steps  []journalStep   `json:"steps"`
	// DataPending says an undo could not put the data files back. The copy
	// is then still what the app has to start on, whatever starts it.
	DataPending bool `json:"data_pending,omitzero"`

	files journalFiles
	path  string
}

type journalStep struct {
	Kind  string         `json:"kind"`
	ID    string         `json:"id"`
	Attrs jsontext.Value `json:"attrs"`
	// Snapshot is the resource's own account of what it found.
	Snapshot jsontext.Value `json:"snapshot"`
}

// openJournal starts the journal of an apply, or picks up the one an apply
// that was killed left behind.
func openJournal(files journalFiles, path string, before *state.Instance) (*journal, error) {
	data, err := files.ReadFile(path)

	switch {
	case err == nil:
		return readJournal(files, path, data)
	case errors.Is(err, fs.ErrNotExist):
	default:
		return nil, errors.Wrap(err, "could not read journal: %s", path)
	}

	j := &journal{
		Schema: journalSchema,
		Before: before,
		files:  files,
		path:   path,
	}

	if err := files.MkdirAll(filepath.Dir(path), instanceDirMode); err != nil {
		return nil, errors.Wrap(err, "could not start journal: %s", path)
	}

	if err := j.write(); err != nil {
		return nil, err
	}

	return j, nil
}

// readJournal reads the journal of an earlier apply. What that apply found
// is older than what this one sees, and the older account is the one a
// rollback has to return to.
func readJournal(files journalFiles, path string, data []byte) (*journal, error) {
	j := &journal{files: files, path: path}

	if err := json.Unmarshal(data, j); err != nil {
		return nil, errors.Wrap(err, "could not read journal: %s", path)
	}

	if j.Schema != journalSchema {
		return nil, errors.New("could not read journal %s: it has schema %d, and this brrito reads %d", path, j.Schema, journalSchema)
	}

	return j, nil
}

// record keeps what a resource was before its step runs. A resource the
// journal already holds keeps its first snapshot.
func (j *journal) record(kind, id string, attrs, snapshot jsontext.Value) error {
	if j.holds(kind, id) {
		return nil
	}

	j.Steps = append(j.Steps, journalStep{
		Kind:     kind,
		ID:       id,
		Attrs:    attrs,
		Snapshot: snapshot,
	})

	return j.write()
}

// snapshot returns what the journal keeps of a resource.
func (j *journal) snapshot(kind, id string) (jsontext.Value, bool) {
	for _, step := range j.Steps {
		if step.Kind == kind && step.ID == id {
			return step.Snapshot, true
		}
	}

	return nil, false
}

// drop takes a resource out of the journal, whose undo then leaves it alone.
func (j *journal) drop(kind, id string) error {
	j.Steps = slices.DeleteFunc(j.Steps, func(step journalStep) bool {
		return step.Kind == kind && step.ID == id
	})

	return j.write()
}

// pend notes whether the data files still have to go back.
func (j *journal) pend(pending bool) error {
	if j.DataPending == pending {
		return nil
	}

	j.DataPending = pending

	return j.write()
}

// holds reports whether the journal has a resource on record.
func (j *journal) holds(kind, id string) bool {
	return slices.ContainsFunc(j.Steps, func(step journalStep) bool {
		return step.Kind == kind && step.ID == id
	})
}

func (j *journal) write() error {
	data, err := json.Marshal(j, jsontext.WithIndent("  "))
	if err != nil {
		return errors.Wrap(err, "could not encode journal: %s", j.path)
	}

	if err := j.files.WriteFile(j.path, append(data, '\n'), journalMode); err != nil {
		return errors.Wrap(err, "could not write journal: %s", j.path)
	}

	return nil
}

// close removes the journal, once the apply it belongs to is committed or
// fully undone.
func (j *journal) close() error {
	if err := j.files.Remove(j.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove journal: %s", j.path)
	}

	return nil
}
