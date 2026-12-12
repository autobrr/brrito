package resource

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testConfig = testConfigDir + "/config.toml"

	testContent = "port = 7474\n"
	// sha256 of testContent.
	testContentSum = "22674d03cc2ee3fab6068df0046cce2a8d0ccd9421597742b9f2401f507473a0"
)

func readFile(t *testing.T, f *host.Fake, name string) string {
	t.Helper()

	data, err := f.ReadFile(name)
	require.NoError(t, err)

	return string(data)
}

func TestFile_Apply_Create(t *testing.T) {
	for _, mode := range []Mode{ModeSeed, ModeManaged, ModeKeep} {
		t.Run(mode.String(), func(t *testing.T) {
			f := newHost(t)
			file := NewFile(f, testConfig, []byte(testContent), mode, 0o600, testOwner)

			change, err := file.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, Change{Action: ActionCreate}, change)

			require.NoError(t, file.Apply(t.Context()))

			assert.Equal(t, testContent, readFile(t, f, testConfig))
			assertPath(t, f, testConfig, 0o600, testOwner)
			// No dir resource came first, so the file made its own way.
			assertPath(t, f, testConfigDir, 0o755, testOwner)
			assertPath(t, f, testHome+"/.config", 0o755, testOwner)

			change, err = file.Diff(t.Context())
			require.NoError(t, err)
			assert.Equal(t, Change{Action: ActionNone}, change)
		})
	}
}

func TestFile_Seed_LeavesWhatIsThere(t *testing.T) {
	f := newHost(t)
	require.NoError(t, f.MkdirAll(testConfigDir, 0o700))
	// The user changed the port, and the app rewrote the file as its own user.
	require.NoError(t, f.WriteFile(testConfig, []byte("port = 9999\n"), 0o644))

	file := NewFile(f, testConfig, []byte(testContent), ModeSeed, 0o600, testOwner)

	change, err := file.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	snapshot, err := file.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":true,"kept":true}`, string(snapshot))

	require.NoError(t, file.Apply(t.Context()))
	require.NoError(t, file.Restore(t.Context(), snapshot))

	assert.Equal(t, "port = 9999\n", readFile(t, f, testConfig))
	assertPath(t, f, testConfig, 0o644, Owner{})
}

// A kept file is managed while its instance lives.
func TestFile_Managed_Drift(t *testing.T) {
	for _, mode := range []Mode{ModeManaged, ModeKeep} {
		t.Run(mode.String(), func(t *testing.T) {
			testDrift(t, mode)
		})
	}
}

func testDrift(t *testing.T, mode Mode) {
	t.Helper()

	f := newHost(t)
	require.NoError(t, f.MkdirAll(testConfigDir, 0o700))
	require.NoError(t, f.WriteFile(testConfig, []byte("port = 9999\n"), 0o644))

	file := NewFile(f, testConfig, []byte(testContent), mode, 0o600, testOwner)

	change, err := file.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action: ActionUpdate,
		Differences: []Difference{
			{Field: "sha256", Have: "d5022f2b122189039a9ac075b6ff3257eb9e2b36d69f2cee4eb03b921c7ef972", Want: testContentSum},
			{Field: "perm", Have: "0644", Want: "0600"},
			{Field: "owner", Have: "0:0", Want: "1000:1000"},
		},
	}, change)

	require.NoError(t, file.Apply(t.Context()))

	assert.Equal(t, testContent, readFile(t, f, testConfig))
	assertPath(t, f, testConfig, 0o600, testOwner)

	change, err = file.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
}

func TestFile_InTheWay(t *testing.T) {
	tests := []struct {
		name    string
		mode    Mode
		prepare func(t *testing.T, f *host.Fake)
		wantErr string
	}{
		{
			name: "directory",
			mode: ModeSeed,
			prepare: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.Mkdir(testConfig, 0o755))
			},
			wantErr: "could not use " + testConfig + " as a file: a directory is in the way",
		},
		{
			name: "symlink_managed",
			mode: ModeManaged,
			prepare: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.Symlink("/etc/autobrr.toml", testConfig))
			},
			wantErr: "could not use " + testConfig + " as a file: a symlink is in the way",
		},
		{
			name: "too_large_managed",
			mode: ModeManaged,
			prepare: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.WriteFile(testConfig, make([]byte, maxFileSize+1), 0o600))
			},
			wantErr: "could not use " + testConfig + " as a file: what is there holds 8388609 bytes, more than the 8388608 brrito keeps a copy of",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHost(t)
			require.NoError(t, f.MkdirAll(testConfigDir, 0o700))
			tt.prepare(t, f)

			file := NewFile(f, testConfig, []byte(testContent), tt.mode, 0o600, testOwner)

			_, err := file.Diff(t.Context())
			require.EqualError(t, err, tt.wantErr)
			assert.EqualError(t, file.Apply(t.Context()), tt.wantErr)
		})
	}
}

func TestFile_Seed_SymlinkIsTheUsers(t *testing.T) {
	f := newHost(t)
	require.NoError(t, f.MkdirAll(testConfigDir, 0o700))
	require.NoError(t, f.Symlink("/etc/autobrr.toml", testConfig))

	file := NewFile(f, testConfig, []byte(testContent), ModeSeed, 0o600, testOwner)

	change, err := file.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, file.Apply(t.Context()))

	target, err := f.Readlink(testConfig)
	require.NoError(t, err)
	assert.Equal(t, "/etc/autobrr.toml", target)
}

// A symlink that takes the path out of what the owner has stops every call
// that would act through it, and what it leads to stays as it was.
func TestFile_LinkLeadsOut(t *testing.T) {
	for _, mode := range []Mode{ModeSeed, ModeManaged, ModeKeep} {
		t.Run(mode.String(), func(t *testing.T) {
			f := newHost(t)
			mkdir(t, f, testHome+"/.config", testOwner)
			require.NoError(t, f.MkdirAll("/etc/autobrr", 0o755))
			require.NoError(t, f.WriteFile("/etc/autobrr/config.toml", []byte("root's\n"), 0o600))
			link(t, f, "/etc/autobrr", testConfigDir, testOwner)

			file := NewFile(f, testConfig, []byte(testContent), mode, 0o600, testOwner)
			wantErr := "could not use " + testConfigDir + ": the symlink " + testConfigDir + " leads out of what user 1000 owns"

			_, err := file.Diff(t.Context())
			require.EqualError(t, err, wantErr)
			assert.EqualError(t, file.Apply(t.Context()), wantErr)

			_, err = file.Snapshot(t.Context())
			assert.EqualError(t, err, wantErr)

			created := jsontext.Value(`{"exists":false}`)
			assert.EqualError(t, file.Restore(t.Context(), created), wantErr)

			updated := jsontext.Value(`{"exists":true,"content":"cG9ydCA9IDk5OTkK","perm":"0640","owner":{"uid":1000,"gid":1000}}`)
			assert.EqualError(t, file.Restore(t.Context(), updated), wantErr)

			assert.EqualError(t, file.Delete(t.Context(), true), wantErr)

			assert.Equal(t, "root's\n", readFile(t, f, "/etc/autobrr/config.toml"))
			assertPath(t, f, "/etc/autobrr/config.toml", 0o600, Owner{})
		})
	}
}

// Config that the owner keeps on another disk is theirs all the same.
func TestFile_ThroughOwnLink(t *testing.T) {
	f := newHost(t)
	mkdir(t, f, testHome+"/.config", testOwner)
	mkdir(t, f, "/mnt/disk/autobrr", testOwner)
	link(t, f, "/mnt/disk/autobrr", testConfigDir, testOwner)

	file := NewFile(f, testConfig, []byte(testContent), ModeManaged, 0o600, testOwner)
	require.NoError(t, file.Apply(t.Context()))

	assert.Equal(t, testContent, readFile(t, f, "/mnt/disk/autobrr/config.toml"))
	assertPath(t, f, "/mnt/disk/autobrr/config.toml", 0o600, testOwner)

	require.NoError(t, file.Delete(t.Context(), false))
	assertMissing(t, f, "/mnt/disk/autobrr/config.toml")
}

func TestFile_Snapshot_TooLarge(t *testing.T) {
	f := newHost(t)
	require.NoError(t, f.MkdirAll(testConfigDir, 0o700))
	require.NoError(t, f.WriteFile(testConfig, make([]byte, maxFileSize+1), 0o600))

	// The journal would have to hold all of it.
	for _, mode := range []Mode{ModeManaged, ModeKeep} {
		file := NewFile(f, testConfig, []byte(testContent), mode, 0o600, testOwner)

		_, err := file.Snapshot(t.Context())
		require.EqualError(t, err, "could not keep a copy of file "+testConfig+": it holds 8388609 bytes, more than the 8388608 brrito keeps", mode)
	}

	// A seeded file is never written over, so no copy of it is kept.
	file := NewFile(f, testConfig, []byte(testContent), ModeSeed, 0o600, testOwner)

	snapshot, err := file.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":true,"kept":true}`, string(snapshot))
}

func TestFile_Delete(t *testing.T) {
	tests := []struct {
		name     string
		mode     Mode
		purge    bool
		wantKept bool
	}{
		{name: "seed", mode: ModeSeed, wantKept: true},
		{name: "seed_purge", mode: ModeSeed, purge: true},
		{name: "managed", mode: ModeManaged},
		{name: "managed_purge", mode: ModeManaged, purge: true},
		{name: "keep", mode: ModeKeep, wantKept: true},
		{name: "keep_purge", mode: ModeKeep, purge: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHost(t)
			file := NewFile(f, testConfig, []byte(testContent), tt.mode, 0o600, testOwner)
			require.NoError(t, file.Apply(t.Context()))

			require.NoError(t, file.Delete(t.Context(), tt.purge))

			if tt.wantKept {
				assert.Equal(t, testContent, readFile(t, f, testConfig))

				return
			}

			assertMissing(t, f, testConfig)
			// The directory is not the file's to remove.
			assertPath(t, f, testConfigDir, 0o755, testOwner)

			// Nothing there is nothing to do.
			require.NoError(t, file.Delete(t.Context(), tt.purge))
		})
	}
}

func TestFile_Restore_Created(t *testing.T) {
	f := newHost(t)
	file := NewFile(f, testConfig, []byte(testContent), ModeSeed, 0o600, testOwner)

	snapshot, err := file.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":false,"missing":["/home/ze0s/.config","/home/ze0s/.config/autobrr"]}`, string(snapshot))

	require.NoError(t, file.Apply(t.Context()))
	require.NoError(t, file.Restore(t.Context(), snapshot))

	assertMissing(t, f, testHome+"/.config")
	assertPath(t, f, testHome, 0o755, testOwner)
}

func TestFile_Restore_Updated(t *testing.T) {
	for _, mode := range []Mode{ModeManaged, ModeKeep} {
		t.Run(mode.String(), func(t *testing.T) {
			testRestoreUpdated(t, mode)
		})
	}
}

func testRestoreUpdated(t *testing.T, mode Mode) {
	t.Helper()

	f := newHost(t)
	require.NoError(t, f.MkdirAll(testConfigDir, 0o700))
	require.NoError(t, f.WriteFile(testConfig, []byte("port = 9999\n"), 0o640))
	require.NoError(t, f.Chown(testConfig, 33, 33))

	file := NewFile(f, testConfig, []byte(testContent), mode, 0o600, testOwner)

	snapshot, err := file.Snapshot(t.Context())
	require.NoError(t, err)
	// The content travels as base64, which is how JSON carries bytes.
	assert.JSONEq(t, `{"exists":true,"content":"cG9ydCA9IDk5OTkK","perm":"0640","owner":{"uid":33,"gid":33}}`, string(snapshot))

	require.NoError(t, file.Apply(t.Context()))
	assert.Equal(t, testContent, readFile(t, f, testConfig))

	require.NoError(t, file.Restore(t.Context(), snapshot))

	assert.Equal(t, "port = 9999\n", readFile(t, f, testConfig))
	assertPath(t, f, testConfig, 0o640, Owner{UID: 33, GID: 33})
}

func TestFile_State(t *testing.T) {
	f := newHost(t)
	file := NewFile(f, testConfig, []byte(testContent), ModeSeed, 0o600, testOwner)

	assert.Equal(t, "file", file.Kind())
	assert.Equal(t, testConfig, file.ID())

	attrs, err := file.Attrs()
	require.NoError(t, err)
	// State files hold this, so the shape is a contract with every later brrito.
	assert.JSONEq(t, `{"mode":"seed","perm":"0600","owner":{"uid":1000,"gid":1000},"sha256":"`+testContentSum+`"}`, string(attrs))

	loaded, err := LoadFile(f, file.ID(), attrs)
	require.NoError(t, err)
	assert.Equal(t, file.SHA256, loaded.SHA256)
	assert.Equal(t, file.Mode, loaded.Mode)
	assert.Equal(t, file.Perm, loaded.Perm)
	assert.Equal(t, file.Owner, loaded.Owner)

	// State keeps the hash and not the content, so a loaded file can be
	// removed and never written.
	assert.EqualError(t, loaded.Apply(t.Context()), "could not write file "+testConfig+": state keeps its hash and not its content")

	require.NoError(t, file.Apply(t.Context()))
	require.NoError(t, loaded.Delete(t.Context(), true))
	assertMissing(t, f, testConfig)

	_, err = LoadFile(f, file.ID(), []byte(`{"perm":"rwx"}`))
	assert.ErrorContains(t, err, "could not read file from state: "+testConfig)

	kept, err := LoadFile(f, file.ID(), []byte(`{"mode":"keep","perm":"0600","owner":{"uid":0,"gid":0},"sha256":"`+testContentSum+`"}`))
	require.NoError(t, err)
	assert.Equal(t, ModeKeep, kept.Mode)
	assert.True(t, kept.Stays(false))
	assert.False(t, kept.Stays(true))
}

// Delete takes a managed file on a plain remove and keeps a seeded one. A
// mode from a later brrito could mean either, so the file is not loaded.
func TestFile_Load_UnknownMode(t *testing.T) {
	tests := []struct {
		name    string
		attrs   string
		wantErr string
	}{
		{
			name:    "later_mode",
			attrs:   `{"mode":"template","perm":"0600","owner":{"uid":1000,"gid":1000},"sha256":"` + testContentSum + `"}`,
			wantErr: "state holds file " + testConfig + " in mode 'template', which this brrito does not know",
		},
		{
			name:    "no_mode",
			attrs:   `{"perm":"0600"}`,
			wantErr: "state holds file " + testConfig + " in mode '', which this brrito does not know",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadFile(newHost(t), testConfig, jsontext.Value(tt.attrs))
			assert.EqualError(t, err, tt.wantErr)
		})
	}
}
