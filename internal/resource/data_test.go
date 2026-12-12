package resource

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"io/fs"
	"syscall"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testDataDir = "/var/lib/brrito/instances/ze0s/autobrr/data"
	testDB      = testConfigDir + "/autobrr.db"
	testWAL     = testConfigDir + "/autobrr.db-wal"
)

// newData returns the data of an instance whose app made a database.
func newData(t *testing.T) (*Data, *host.Fake) {
	t.Helper()

	f := newHost(t)
	require.NoError(t, f.MkdirAll(testConfigDir, 0o700))
	require.NoError(t, f.Chown(testHome+"/.config", testOwner.UID, testOwner.GID))
	require.NoError(t, f.Chown(testConfigDir, testOwner.UID, testOwner.GID))
	require.NoError(t, f.WriteFile(testDB, []byte("schema 1"), 0o640))
	require.NoError(t, f.Chown(testDB, testOwner.UID, 1001))

	return NewData(f, testDataDir, []string{testDB, testWAL}, testOwner), f
}

func content(t *testing.T, f *host.Fake, name string) string {
	t.Helper()

	data, err := f.ReadFile(name)
	require.NoError(t, err)

	return string(data)
}

func TestData_SnapshotRestore(t *testing.T) {
	d, f := newData(t)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"files":[
		{"path":"`+testDB+`","exists":true,"perm":"0640","owner":{"uid":1000,"gid":1001}},
		{"path":"`+testWAL+`","exists":false}
	]}`, string(snapshot))

	// The copies are root's alone: a database holds what the app keeps
	// secret.
	assertPath(t, f, testDataDir, 0o700, Owner{})
	assertPath(t, f, testDataDir+"/0", 0o600, Owner{})
	assert.Equal(t, "schema 1", content(t, f, testDataDir+"/0"))

	// The new version migrates the database and leaves its journal.
	require.NoError(t, f.WriteFile(testDB, []byte("schema 2"), 0o600))
	require.NoError(t, f.WriteFile(testWAL, []byte("pages"), 0o600))

	// What state would keep of it leads to the same restore.
	attrs, err := d.Attrs()
	require.NoError(t, err)

	loaded, err := LoadData(f, d.ID(), attrs)
	require.NoError(t, err)
	require.NoError(t, loaded.Restore(t.Context(), snapshot))

	assert.Equal(t, "schema 1", content(t, f, testDB))
	assertPath(t, f, testDB, 0o640, Owner{UID: 1000, GID: 1001})

	for _, gone := range []string{testWAL, testDB + restoreSuffix} {
		_, err = f.Lstat(gone)
		require.ErrorIs(t, err, syscall.ENOENT, gone)
	}

	// The copies stay for an undo that has to run again, and put the same
	// back a second time. Dropping them is the engine's to ask.
	require.NoError(t, f.WriteFile(testDB, []byte("schema 3"), 0o600))
	require.NoError(t, loaded.Restore(t.Context(), snapshot))
	assert.Equal(t, "schema 1", content(t, f, testDB))

	require.NoError(t, loaded.Delete(t.Context(), false))

	_, err = f.Stat(testDataDir)
	require.ErrorIs(t, err, syscall.ENOENT)
}

// failingCreate is a machine with no room for one file.
type failingCreate struct {
	*host.Fake

	path string
}

func (h *failingCreate) CreateFile(name string, r io.Reader, perm fs.FileMode) error {
	if name == h.path {
		return syscall.ENOSPC
	}

	return h.Fake.CreateFile(name, r, perm)
}

// A restore that fails for one file changes none: an old database next to a
// new journal of it is a broken one.
func TestData_Restore_AllOrNothing(t *testing.T) {
	d, f := newData(t)

	notes := testConfigDir + "/notes.db"
	require.NoError(t, f.WriteFile(notes, []byte("notes 1"), 0o600))
	require.NoError(t, f.Chown(notes, testOwner.UID, testOwner.GID))

	d.Files = []string{testDB, testWAL, notes}

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, f.WriteFile(testDB, []byte("schema 2"), 0o600))
	require.NoError(t, f.WriteFile(testWAL, []byte("pages"), 0o600))
	require.NoError(t, f.WriteFile(notes, []byte("notes 2"), 0o600))

	d.files = &failingCreate{Fake: f, path: notes + restoreSuffix}

	err = d.Restore(t.Context(), snapshot)
	require.ErrorIs(t, err, syscall.ENOSPC)
	require.ErrorContains(t, err, "could not put back "+notes)

	assert.Equal(t, "schema 2", content(t, f, testDB))
	assert.Equal(t, "pages", content(t, f, testWAL))
	assert.Equal(t, "notes 2", content(t, f, notes))

	_, err = f.Lstat(testDB + restoreSuffix)
	require.ErrorIs(t, err, syscall.ENOENT, "the file that was staged is taken away again")

	// With room again, the same restore goes through.
	d.files = f
	require.NoError(t, d.Restore(t.Context(), snapshot))
	assert.Equal(t, "schema 1", content(t, f, testDB))
	assert.Equal(t, "notes 1", content(t, f, notes))
}

// stuckRename is a machine on which one file cannot be renamed into place.
type stuckRename struct {
	*host.Fake

	path string
}

func (h *stuckRename) Rename(oldname, newname string) error {
	if newname == h.path {
		return errors.Wrap(syscall.EPERM, "could not rename: %s", oldname)
	}

	return h.Fake.Rename(oldname, newname)
}

// A file that cannot be put in place is no reason to leave the others, and
// the restore says so, for its caller to run it again. It leaves no file of
// its own behind.
func TestData_Restore_PlaceFails(t *testing.T) {
	d, f := newData(t)

	notes := testConfigDir + "/notes.db"
	require.NoError(t, f.WriteFile(notes, []byte("notes 1"), 0o600))
	require.NoError(t, f.Chown(notes, testOwner.UID, testOwner.GID))

	d.Files = []string{testDB, testWAL, notes}

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, f.WriteFile(testDB, []byte("schema 2"), 0o600))
	require.NoError(t, f.WriteFile(testWAL, []byte("pages"), 0o600))
	require.NoError(t, f.WriteFile(notes, []byte("notes 2"), 0o600))

	d.files = &stuckRename{Fake: f, path: testDB}

	err = d.Restore(t.Context(), snapshot)
	require.ErrorIs(t, err, syscall.EPERM)
	require.ErrorContains(t, err, "could not put back "+testDB)

	assert.Equal(t, "schema 2", content(t, f, testDB))
	assert.Equal(t, "notes 1", content(t, f, notes))

	_, err = f.Lstat(testWAL)
	require.ErrorIs(t, err, syscall.ENOENT, "the journal the newer version made is gone")

	for _, name := range d.Files {
		_, err = f.Lstat(name + restoreSuffix)
		require.ErrorIs(t, err, syscall.ENOENT, name)
	}

	d.files = f
	require.NoError(t, d.Restore(t.Context(), snapshot))
	assert.Equal(t, "schema 1", content(t, f, testDB))
}

// A link the owner put on the way since the copy is not followed out of
// their home, where root would write a database over a file of its own.
func TestData_Restore_LinkOnTheWay(t *testing.T) {
	d, f := newData(t)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, f.MkdirAll("/etc", 0o755))
	require.NoError(t, f.WriteFile("/etc/autobrr.db"+restoreSuffix, []byte("root's"), 0o600))
	require.NoError(t, f.RemoveAll(testConfigDir))
	require.NoError(t, f.Symlink("/etc", testConfigDir))

	err = d.Restore(t.Context(), snapshot)
	require.EqualError(t, err, "could not use "+testConfigDir+": the symlink "+testConfigDir+" leads out of what user 1000 owns")

	_, err = f.Stat("/etc/autobrr.db")
	require.ErrorIs(t, err, syscall.ENOENT)

	// Nor does the restore that gave up take a file away through it.
	assert.Equal(t, "root's", content(t, f, "/etc/autobrr.db"+restoreSuffix))
}

// A file the app deleted since comes back, and a second snapshot starts over
// on what the first one left.
func TestData_Restore_DeletedFile(t *testing.T) {
	d, f := newData(t)

	// A copy an apply that was killed left, of a file the recipe no longer
	// names.
	require.NoError(t, f.MkdirAll(testDataDir, 0o700))
	require.NoError(t, f.WriteFile(testDataDir+"/7", []byte("stale"), 0o600))

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	_, err = f.Stat(testDataDir + "/7")
	require.ErrorIs(t, err, syscall.ENOENT)

	require.NoError(t, f.Remove(testDB))
	// An undo that was cut off left half a file.
	require.NoError(t, f.WriteFile(testDB+restoreSuffix, []byte("sch"), 0o600))

	require.NoError(t, d.Restore(t.Context(), snapshot))
	assert.Equal(t, "schema 1", content(t, f, testDB))
}

// A symlink put at the file's path after the copy is replaced and not
// written through.
func TestData_Restore_ReplacesSymlink(t *testing.T) {
	d, f := newData(t)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, f.MkdirAll("/etc", 0o755))
	require.NoError(t, f.WriteFile("/etc/passwd", []byte("root"), 0o644))
	require.NoError(t, f.Remove(testDB))
	require.NoError(t, f.Symlink("/etc/passwd", testDB))

	require.NoError(t, d.Restore(t.Context(), snapshot))

	info, err := f.Lstat(testDB)
	require.NoError(t, err)
	assert.True(t, info.Mode.IsRegular())
	assert.Equal(t, "root", content(t, f, "/etc/passwd"))
}

func TestData_Snapshot_Refuses(t *testing.T) {
	tests := []struct {
		name    string
		spoil   func(t *testing.T, f *host.Fake)
		wantErr string
	}{
		{
			name: "symlink",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()

				require.NoError(t, f.Symlink(testDB, testWAL))
			},
			wantErr: "could not keep a copy of " + testWAL + ": it is no file",
		},
		{
			name: "directory",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()

				require.NoError(t, f.Mkdir(testWAL, 0o755))
			},
			wantErr: "could not keep a copy of " + testWAL + ": it is no file",
		},
		{
			// A hard link to a file of root's, where the kernel allows one,
			// is a file in the owner's directory that they cannot read.
			name: "file_of_another_user",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()

				require.NoError(t, f.WriteFile(testWAL, []byte("root:hash"), 0o600))
			},
			wantErr: "could not keep a copy of " + testWAL + ": it belongs to user 0 and not to 1000",
		},
		{
			name: "link_on_the_way",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()

				require.NoError(t, f.MkdirAll("/etc", 0o755))
				require.NoError(t, f.RemoveAll(testConfigDir))
				require.NoError(t, f.Symlink("/etc", testConfigDir))
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + testConfigDir + " leads out of what user 1000 owns",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, f := newData(t)

			tt.spoil(t, f)

			_, err := d.Snapshot(t.Context())
			require.EqualError(t, err, tt.wantErr)

			// The first file was copied by then, and no half a copy stays.
			_, err = f.Stat(testDataDir)
			require.ErrorIs(t, err, syscall.ENOENT)
		})
	}
}

// cancelingOpen is a machine on which the apply is canceled while a file is
// read.
type cancelingOpen struct {
	*host.Fake

	cancel func()
}

func (h *cancelingOpen) OpenRegular(name string) (io.ReadCloser, host.FileInfo, error) {
	stream, info, err := h.Fake.OpenRegular(name)

	h.cancel()

	return stream, info, err
}

// A copy stops in the middle of a file when the apply is canceled.
func TestData_Snapshot_CanceledMidCopy(t *testing.T) {
	d, f := newData(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	d.files = &cancelingOpen{Fake: f, cancel: cancel}

	_, err := d.Snapshot(ctx)
	require.ErrorIs(t, err, context.Canceled)

	_, err = f.Stat(testDataDir)
	require.ErrorIs(t, err, syscall.ENOENT)
}

func TestData_Snapshot_Canceled(t *testing.T) {
	d, f := newData(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := d.Snapshot(ctx)
	require.ErrorIs(t, err, context.Canceled)

	_, err = f.Stat(testDataDir)
	require.ErrorIs(t, err, syscall.ENOENT)
}

// A restore whose copy is gone fails and leaves the app's file as it is.
func TestData_Restore_CopyGone(t *testing.T) {
	d, f := newData(t)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, f.WriteFile(testDB, []byte("schema 2"), 0o600))
	require.NoError(t, f.RemoveAll(testDataDir))

	err = d.Restore(t.Context(), snapshot)
	require.ErrorContains(t, err, "could not put back "+testDB)
	assert.Equal(t, "schema 2", content(t, f, testDB))

	err = d.Restore(t.Context(), jsontext.Value("{"))
	require.ErrorContains(t, err, "could not read snapshot of the data")
}

func TestData_NoPartOfAnInstance(t *testing.T) {
	d, f := newData(t)

	change, err := d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
	require.NoError(t, d.Apply(t.Context()))
	assert.False(t, d.Stays(false))
	assert.Equal(t, KindData, d.Kind())

	_, err = d.Snapshot(t.Context())
	require.NoError(t, err)

	// Delete takes the copies and leaves the app's files.
	require.NoError(t, d.Delete(t.Context(), true))

	_, err = f.Stat(testDataDir)
	require.ErrorIs(t, err, syscall.ENOENT)
	assert.Equal(t, "schema 1", content(t, f, testDB))

	_, err = LoadData(f, testDataDir, jsontext.Value("{"))
	require.ErrorContains(t, err, "could not read data from the journal")
}
