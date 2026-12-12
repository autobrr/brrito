package engine

import (
	"encoding/json/jsontext"
	"syscall"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJournal(t *testing.T) {
	f := host.NewFake()

	j, err := openJournal(f, demoJournal, nil)
	require.NoError(t, err)

	// It is on disk before any step, where only root reads it.
	info, err := f.Stat(demoJournal)
	require.NoError(t, err)
	assert.Equal(t, journalMode, info.Mode.Perm())

	require.NoError(t, j.record("file", "/a", jsontext.Value(`{"mode":"managed"}`), jsontext.Value(`{"exists":false}`)))
	require.NoError(t, j.record("unit", "a.service", jsontext.Value(`{"sha256":"00"}`), jsontext.Value(`{"exists":false}`)))

	// A second look at a resource sees what the apply itself made of it,
	// which is nothing to return to.
	require.NoError(t, j.record("file", "/a", jsontext.Value(`{"mode":"managed"}`), jsontext.Value(`{"exists":true}`)))

	data, err := f.ReadFile(demoJournal)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"schema": 1,
		"before": null,
		"steps": [
			{"kind": "file", "id": "/a", "attrs": {"mode": "managed"}, "snapshot": {"exists": false}},
			{"kind": "unit", "id": "a.service", "attrs": {"sha256": "00"}, "snapshot": {"exists": false}}
		]
	}`, string(data))

	require.NoError(t, j.close())

	_, err = f.Stat(demoJournal)
	require.ErrorIs(t, err, syscall.ENOENT)

	// Nothing is left to close after a remove took the journal.
	require.NoError(t, j.close())
}

func TestJournal_LeftBehind(t *testing.T) {
	tests := []struct {
		name   string
		before *state.Instance
		// wantVersion is the version of the instance a rollback returns to,
		// empty when there was none.
		wantVersion string
	}{
		{name: "new_instance"},
		{name: "recorded_instance", before: recordedDemo(), wantVersion: "1.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()

			first, err := openJournal(f, demoJournal, tt.before)
			require.NoError(t, err)
			require.NoError(t, first.record("file", "/a", jsontext.Value(`{"mode":"managed"}`), jsontext.Value(`{"exists":false}`)))

			// The apply was killed. The next one finds the instance as the
			// first left it, which is not where a rollback has to end.
			halfway := recordedDemo()
			halfway.Version = "2.0.0"

			second, err := openJournal(f, demoJournal, halfway)
			require.NoError(t, err)

			if tt.wantVersion == "" {
				assert.Nil(t, second.Before)
			} else {
				require.NotNil(t, second.Before)
				assert.Equal(t, tt.wantVersion, second.Before.Version)
			}

			require.Len(t, second.Steps, 1)
			assert.Equal(t, "/a", second.Steps[0].ID)

			// It carries on in the same file.
			require.NoError(t, second.record("file", "/b", jsontext.Value(`{"mode":"seed"}`), jsontext.Value(`{"exists":false}`)))

			third, err := openJournal(f, demoJournal, nil)
			require.NoError(t, err)
			assert.Len(t, third.Steps, 2)
		})
	}
}

// unreadableFiles is a machine on which one file is there and cannot be read.
type unreadableFiles struct {
	*host.Fake

	path string
}

func (u *unreadableFiles) ReadFile(name string) ([]byte, error) {
	if name == u.path {
		return nil, errors.Wrap(syscall.EACCES, "could not read: %s", name)
	}

	return u.Fake.ReadFile(name)
}

// A journal that is there and cannot be read is not taken for no journal. A
// new one would write over what the undo has to go by.
func TestJournal_CannotRead(t *testing.T) {
	f := host.NewFake()

	first, err := openJournal(f, demoJournal, recordedDemo())
	require.NoError(t, err)
	require.NoError(t, first.record("file", "/a", jsontext.Value(`{"mode":"managed"}`), jsontext.Value(`{"exists":false}`)))

	before, err := f.ReadFile(demoJournal)
	require.NoError(t, err)

	_, err = openJournal(&unreadableFiles{Fake: f, path: demoJournal}, demoJournal, nil)
	require.ErrorIs(t, err, syscall.EACCES)

	after, err := f.ReadFile(demoJournal)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestJournal_Unreadable(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name:    "cut_off",
			content: `{"schema": 1, "steps": [`,
			wantErr: "could not read journal: " + demoJournal,
		},
		{
			name:    "newer_schema",
			content: `{"schema": 2, "before": null, "steps": []}`,
			wantErr: "could not read journal " + demoJournal + ": it has schema 2, and this brrito reads 1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			require.NoError(t, f.MkdirAll(demoDir, 0o755))
			require.NoError(t, f.WriteFile(demoJournal, []byte(tt.content), 0o600))

			_, err := openJournal(f, demoJournal, nil)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
