package resource

import (
	"encoding/json/jsontext"
	"path/filepath"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDir_Apply_Create(t *testing.T) {
	f := newHost(t)
	d := NewDir(f, testConfigDir, 0o700, testOwner)

	change, err := d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	require.NoError(t, d.Apply(t.Context()))

	assertPath(t, f, testConfigDir, 0o700, testOwner)
	// ~/.config was missing. Left to root, it would lock the owner out of
	// their own config.
	assertPath(t, f, testHome+"/.config", 0o755, testOwner)

	change, err = d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// A second apply has nothing to do.
	require.NoError(t, d.Apply(t.Context()))
}

func TestDir_Apply_Update(t *testing.T) {
	f := newHost(t)
	require.NoError(t, f.MkdirAll(testConfigDir, 0o755))

	d := NewDir(f, testConfigDir, 0o700, testOwner)

	change, err := d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action: ActionUpdate,
		Differences: []Difference{
			{Field: "perm", Have: "0755", Want: "0700"},
			{Field: "owner", Have: "0:0", Want: "1000:1000"},
		},
	}, change)

	// What the app keeps in the directory is none of Apply's business.
	database := filepath.Join(testConfigDir, "autobrr.db")
	require.NoError(t, f.WriteFile(database, []byte("data"), 0o600))

	require.NoError(t, d.Apply(t.Context()))

	assertPath(t, f, testConfigDir, 0o700, testOwner)
	assertPath(t, f, database, 0o600, Owner{})
	// A directory above it that was there already is left as it was.
	assertPath(t, f, testHome+"/.config", 0o755, Owner{})
}

func TestDir_Symlink(t *testing.T) {
	f := newHost(t)

	// The owner keeps the config on another disk.
	elsewhere := "/mnt/disk/autobrr"
	require.NoError(t, f.MkdirAll(elsewhere, 0o750))
	require.NoError(t, f.Chown(elsewhere, testOwner.UID, testOwner.GID))
	mkdir(t, f, testHome+"/.config", testOwner)
	link(t, f, elsewhere, testConfigDir, testOwner)

	d := NewDir(f, testConfigDir, 0o700, testOwner)

	change, err := d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, d.Apply(t.Context()))
	require.NoError(t, d.Restore(t.Context(), snapshot))

	assertPath(t, f, elsewhere, 0o750, testOwner)

	info, err := f.Lstat(testConfigDir)
	require.NoError(t, err)
	assert.True(t, info.IsSymlink())
}

// A symlink that takes the path out of what the owner has stops every call
// that would act through it. brrito runs as root, and the place it leads to is
// not the owner's to hand over.
func TestDir_LinkLeadsOut(t *testing.T) {
	f := newHost(t)
	require.NoError(t, f.MkdirAll("/etc/autobrr", 0o755))
	require.NoError(t, f.WriteFile("/etc/autobrr/nginx.conf", []byte("data"), 0o600))
	link(t, f, "/etc", testHome+"/.config", testOwner)

	d := NewDir(f, testConfigDir, 0o700, testOwner)
	wantErr := "could not use " + testConfigDir + ": the symlink " + testHome + "/.config leads out of what user 1000 owns"

	_, err := d.Diff(t.Context())
	require.EqualError(t, err, wantErr)
	assert.EqualError(t, d.Apply(t.Context()), wantErr)

	_, err = d.Snapshot(t.Context())
	assert.EqualError(t, err, wantErr)

	created := jsontext.Value(`{"exists":false}`)
	assert.EqualError(t, d.Restore(t.Context(), created), wantErr)

	updated := jsontext.Value(`{"exists":true,"perm":"0700","owner":{"uid":1000,"gid":1000}}`)
	assert.EqualError(t, d.Restore(t.Context(), updated), wantErr)

	// A purge would have taken the directory in /etc with all in it.
	wantErr = "could not use " + testHome + "/.config: the symlink " + testHome + "/.config leads out of what user 1000 owns"
	assert.EqualError(t, d.Delete(t.Context(), true), wantErr)

	assertPath(t, f, "/etc/autobrr", 0o755, Owner{})
	assert.Equal(t, "data", readFile(t, f, "/etc/autobrr/nginx.conf"))
}

func TestDir_Delete_Symlink(t *testing.T) {
	f := newHost(t)
	mkdir(t, f, testHome+"/.config", testOwner)
	require.NoError(t, f.MkdirAll("/etc/nginx", 0o755))
	require.NoError(t, f.WriteFile("/etc/nginx/nginx.conf", []byte("data"), 0o600))
	link(t, f, "/etc/nginx", testConfigDir, testOwner)

	d := NewDir(f, testConfigDir, 0o700, testOwner)

	// The link goes as a link, wherever it leads, and takes nothing along.
	require.NoError(t, d.Delete(t.Context(), true))

	assertMissing(t, f, testConfigDir)
	assert.Equal(t, "data", readFile(t, f, "/etc/nginx/nginx.conf"))
}

func TestDir_InTheWay(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, f *host.Fake)
		wantErr string
	}{
		{
			name: "file",
			prepare: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.WriteFile(testConfigDir, nil, 0o644))
			},
			wantErr: "could not use " + testConfigDir + " as a directory: a file is in the way",
		},
		{
			name: "symlink_to_file",
			prepare: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.WriteFile("/etc-file", nil, 0o644))
				require.NoError(t, f.Symlink("/etc-file", testConfigDir))
			},
			wantErr: "could not use " + testConfigDir + " as a directory: it is a symlink that leads to none",
		},
		{
			name: "symlink_to_nothing",
			prepare: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.Symlink("/nowhere", testConfigDir))
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + testConfigDir + " leads nowhere",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHost(t)
			require.NoError(t, f.MkdirAll(testHome+"/.config", 0o755))
			tt.prepare(t, f)

			d := NewDir(f, testConfigDir, 0o700, testOwner)

			_, err := d.Diff(t.Context())
			require.EqualError(t, err, tt.wantErr)
			assert.EqualError(t, d.Apply(t.Context()), tt.wantErr)
		})
	}
}

func TestDir_Delete(t *testing.T) {
	f := newHost(t)
	d := NewDir(f, testConfigDir, 0o700, testOwner)

	require.NoError(t, d.Apply(t.Context()))
	require.NoError(t, f.WriteFile(filepath.Join(testConfigDir, "autobrr.db"), []byte("data"), 0o600))

	// Removing an instance keeps what the app wrote.
	require.NoError(t, d.Delete(t.Context(), false))
	assertPath(t, f, filepath.Join(testConfigDir, "autobrr.db"), 0o600, Owner{})

	require.NoError(t, d.Delete(t.Context(), true))
	assertMissing(t, f, testConfigDir)
	// Other apps keep their config next to it.
	assertPath(t, f, testHome+"/.config", 0o755, testOwner)

	// Nothing there is nothing to do.
	require.NoError(t, d.Delete(t.Context(), true))
}

func TestDir_Restore_Created(t *testing.T) {
	f := newHost(t)
	d := NewDir(f, testConfigDir, 0o700, testOwner)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":false,"missing":["/home/ze0s/.config"]}`, string(snapshot))

	require.NoError(t, d.Apply(t.Context()))
	// The app started and wrote its database before the apply failed.
	require.NoError(t, f.WriteFile(filepath.Join(testConfigDir, "autobrr.db"), []byte("data"), 0o600))

	require.NoError(t, d.Restore(t.Context(), snapshot))

	assertMissing(t, f, testHome+"/.config")
	assertPath(t, f, testHome, 0o755, testOwner)
}

// A lasting directory holds what outlives the apply that made it, so an
// undo takes it only while it is empty.
func TestDir_Restore_Lasting(t *testing.T) {
	f := newHost(t)
	d := NewLastingDir(f, "/var/lib/brrito/acme", 0o700, Owner{})

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, d.Apply(t.Context()))
	require.NoError(t, d.Restore(t.Context(), snapshot))
	assertMissing(t, f, "/var/lib/brrito/acme")
	assertMissing(t, f, "/var/lib/brrito")

	require.NoError(t, d.Apply(t.Context()))
	require.NoError(t, f.WriteFile("/var/lib/brrito/acme/account.json", []byte("{}\n"), 0o600))
	require.NoError(t, d.Restore(t.Context(), snapshot))
	assert.Equal(t, "{}\n", readFile(t, f, "/var/lib/brrito/acme/account.json"))

	// State says so, for the undo of an apply that was cut off.
	attrs, err := d.Attrs()
	require.NoError(t, err)
	assert.Contains(t, string(attrs), `"lasting":true`)

	loaded, err := LoadDir(f, "/var/lib/brrito/acme", attrs)
	require.NoError(t, err)
	require.NoError(t, loaded.Restore(t.Context(), snapshot))
	assert.Equal(t, "{}\n", readFile(t, f, "/var/lib/brrito/acme/account.json"))

	// A purge still takes all of it.
	require.NoError(t, loaded.Delete(t.Context(), true))
	assertMissing(t, f, "/var/lib/brrito/acme")

	plain, err := NewDir(f, "/var/lib/brrito/acme", 0o700, Owner{}).Attrs()
	require.NoError(t, err)
	assert.NotContains(t, string(plain), "lasting")
}

func TestDir_Restore_AlreadyGone(t *testing.T) {
	f := newHost(t)
	d := NewDir(f, testConfigDir, 0o700, testOwner)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, d.Apply(t.Context()))
	// Someone cleaned up by hand before the undo got to it.
	require.NoError(t, f.RemoveAll(testHome+"/.config"))

	require.NoError(t, d.Restore(t.Context(), snapshot))

	assertMissing(t, f, testHome+"/.config")
}

func TestDir_Restore_KeepsSharedParent(t *testing.T) {
	f := newHost(t)
	d := NewDir(f, testConfigDir, 0o700, testOwner)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, d.Apply(t.Context()))
	// Something else moved into ~/.config since.
	require.NoError(t, f.Mkdir(testHome+"/.config/qui", 0o700))

	require.NoError(t, d.Restore(t.Context(), snapshot))

	assertMissing(t, f, testConfigDir)
	assertPath(t, f, testHome+"/.config/qui", 0o700, Owner{})
}

func TestDir_Restore_Updated(t *testing.T) {
	f := newHost(t)
	require.NoError(t, f.MkdirAll(testConfigDir, 0o755))
	require.NoError(t, f.Chown(testConfigDir, 33, 33))
	require.NoError(t, f.WriteFile(filepath.Join(testConfigDir, "autobrr.db"), []byte("data"), 0o600))

	d := NewDir(f, testConfigDir, 0o700, testOwner)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":true,"perm":"0755","owner":{"uid":33,"gid":33}}`, string(snapshot))

	require.NoError(t, d.Apply(t.Context()))
	assertPath(t, f, testConfigDir, 0o700, testOwner)

	require.NoError(t, d.Restore(t.Context(), snapshot))

	assertPath(t, f, testConfigDir, 0o755, Owner{UID: 33, GID: 33})
	// It was there before the apply, so what is in it stays.
	assertPath(t, f, filepath.Join(testConfigDir, "autobrr.db"), 0o600, Owner{})
}

func TestDir_State(t *testing.T) {
	f := newHost(t)
	d := NewDir(f, testConfigDir, 0o700, testOwner)

	assert.Equal(t, "dir", d.Kind())
	assert.Equal(t, testConfigDir, d.ID())

	attrs, err := d.Attrs()
	require.NoError(t, err)
	// State files hold this, so the shape is a contract with every later brrito.
	assert.JSONEq(t, `{"perm":"0700","owner":{"uid":1000,"gid":1000}}`, string(attrs))

	loaded, err := LoadDir(f, d.ID(), attrs)
	require.NoError(t, err)
	assert.Equal(t, d, loaded)

	_, err = LoadDir(f, d.ID(), []byte(`{"perm":"rwx"}`))
	assert.ErrorContains(t, err, "could not read directory from state: "+testConfigDir)
}
