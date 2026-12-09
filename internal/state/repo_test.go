package state

import (
	"encoding/json/jsontext"
	"io/fs"
	"testing"

	"github.com/autobrr/bale/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testDir = "/var/lib/bale"

var testKey = Key{Owner: "ze0s", Name: "autobrr"}

func newTestInstance() *Instance {
	return &Instance{
		Owner:   "ze0s",
		Name:    "autobrr",
		Recipe:  "autobrr",
		Source:  "prebuilt",
		Version: "1.60.0",
		Inputs:  map[string]string{"port": "7474", "host": "127.0.0.1"},
		Resources: []Resource{
			{Kind: "dir", ID: "/home/ze0s/.config/autobrr"},
			{Kind: "file", ID: "/home/ze0s/.config/autobrr/config.toml", Attrs: jsontext.Value(`{"mode":"seed","sha256":"abc"}`)},
		},
	}
}

func TestRepo_Store(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	instance := newTestInstance()
	require.NoError(t, r.Store(instance))
	assert.Equal(t, SchemaVersion, instance.Schema)

	// The file format is a contract with every later bale, so it is pinned here.
	const want = `{
  "schema": 1,
  "owner": "ze0s",
  "name": "autobrr",
  "recipe": "autobrr",
  "source": "prebuilt",
  "version": "1.60.0",
  "inputs": {
    "host": "127.0.0.1",
    "port": "7474"
  },
  "resources": [
    {
      "kind": "dir",
      "id": "/home/ze0s/.config/autobrr"
    },
    {
      "kind": "file",
      "id": "/home/ze0s/.config/autobrr/config.toml",
      "attrs": {
        "mode": "seed",
        "sha256": "abc"
      }
    }
  ]
}
`

	data, err := f.ReadFile("/var/lib/bale/instances/ze0s/autobrr/state.json")
	require.NoError(t, err)
	//nolint:testifylint // The exact bytes are the point: key order and indentation are pinned too.
	assert.Equal(t, want, string(data))

	info, err := f.Stat("/var/lib/bale/instances/ze0s/autobrr/state.json")
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode)

	// The unit runs through the instance directory as the owner.
	for _, dir := range []string{"/var/lib/bale", "/var/lib/bale/instances", "/var/lib/bale/instances/ze0s", "/var/lib/bale/instances/ze0s/autobrr"} {
		info, err := f.Stat(dir)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o755), info.Mode.Perm(), dir)
	}
}

func TestRepo_Store_InvalidKey(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	instance := newTestInstance()
	instance.Name = "../autobrr"

	assert.ErrorContains(t, r.Store(instance), "invalid instance name")

	_, err := f.Stat(testDir)
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

func TestRepo_FindByKey(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	want := newTestInstance()
	require.NoError(t, r.Store(want))

	got, err := r.FindByKey(testKey)
	require.NoError(t, err)
	assert.Equal(t, want.Key, got.Key)
	assert.Equal(t, want.Recipe, got.Recipe)
	assert.Equal(t, want.Source, got.Source)
	assert.Equal(t, want.Version, got.Version)
	assert.Equal(t, want.Inputs, got.Inputs)

	require.Len(t, got.Resources, 2)
	assert.Equal(t, Resource{Kind: "dir", ID: "/home/ze0s/.config/autobrr"}, got.Resources[0])
	assert.Equal(t, "file", got.Resources[1].Kind)
	assert.JSONEq(t, `{"mode":"seed","sha256":"abc"}`, string(got.Resources[1].Attrs))
}

func TestRepo_FindByKey_Errors(t *testing.T) {
	const path = "/var/lib/bale/instances/ze0s/autobrr/state.json"

	tests := []struct {
		name    string
		key     Key
		content string
		wantErr string
		wantIs  error
	}{
		{
			name:    "not_found",
			key:     testKey,
			wantErr: "could not find instance: ze0s/autobrr",
			wantIs:  ErrNotFound,
		},
		{
			name:    "invalid_key",
			key:     Key{Owner: "ze0s", Name: "../autobrr"},
			wantErr: "invalid instance name",
		},
		{
			name:    "not_json",
			key:     testKey,
			content: "schema = 1",
			wantErr: "could not parse state of instance: ze0s/autobrr",
		},
		{
			name:    "no_schema",
			key:     testKey,
			content: `{"owner":"ze0s","name":"autobrr"}`,
			wantErr: "no schema version",
		},
		{
			name:    "newer_schema",
			key:     testKey,
			content: `{"schema":2,"owner":"ze0s","name":"autobrr"}`,
			wantErr: "schema 2 is newer than this bale, which reads up to 1",
		},
		{
			name:    "other_instance",
			key:     testKey,
			content: `{"schema":1,"owner":"ze0s","name":"qui"}`,
			wantErr: "the file belongs to instance ze0s/qui",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			r := NewRepo(f, testDir)

			if tt.content != "" {
				require.NoError(t, f.MkdirAll("/var/lib/bale/instances/ze0s/autobrr", 0o755))
				require.NoError(t, f.WriteFile(path, []byte(tt.content), 0o600))
			}

			got, err := r.FindByKey(tt.key)
			assert.Nil(t, got)
			assert.ErrorContains(t, err, tt.wantErr)

			if tt.wantIs != nil {
				assert.ErrorIs(t, err, tt.wantIs)
			}
		})
	}
}

// A field this bale does not know must not stop it from reading a file that
// claims the same schema version.
func TestRepo_FindByKey_UnknownField(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	require.NoError(t, f.MkdirAll("/var/lib/bale/instances/ze0s/autobrr", 0o755))
	require.NoError(t, f.WriteFile("/var/lib/bale/instances/ze0s/autobrr/state.json", []byte(`{"schema":1,"owner":"ze0s","name":"autobrr","later":true}`), 0o600))

	got, err := r.FindByKey(testKey)
	require.NoError(t, err)
	assert.Equal(t, testKey, got.Key)
}

func TestRepo_Delete(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	require.NoError(t, r.Store(newTestInstance()))
	require.NoError(t, r.Delete(testKey))

	_, err := r.FindByKey(testKey)
	assert.ErrorIs(t, err, ErrNotFound)

	// The owner's last instance takes the owner's directory with it.
	names, err := f.ReadDir("/var/lib/bale/instances")
	require.NoError(t, err)
	assert.Empty(t, names)

	assert.ErrorIs(t, r.Delete(testKey), ErrNotFound)
	assert.ErrorContains(t, r.Delete(Key{Owner: "ze0s", Name: "../autobrr"}), "invalid instance name")
}

func TestRepo_Delete_TakesWhatIsLeft(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	other := newTestInstance()
	other.Name = "qui"

	require.NoError(t, r.Store(newTestInstance()))
	require.NoError(t, r.Store(other))

	// What a bale leaves when it is killed while it writes the state file.
	require.NoError(t, f.WriteFile("/var/lib/bale/instances/ze0s/autobrr/.state.json.tmp-1", nil, 0o600))

	require.NoError(t, r.Delete(testKey))

	// The owner still has an instance, so the owner's directory stays.
	names, err := f.ReadDir("/var/lib/bale/instances/ze0s")
	require.NoError(t, err)
	assert.Equal(t, []string{"qui"}, names)

	require.NoError(t, r.Delete(other.Key))

	names, err = f.ReadDir("/var/lib/bale/instances")
	require.NoError(t, err)
	assert.Empty(t, names)
}

func TestRepo_List(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	// Nothing was ever stored.
	keys, err := r.List()
	require.NoError(t, err)
	assert.Empty(t, keys)

	for _, key := range []Key{
		{Owner: "ze0s", Name: "qui"},
		{Owner: "alice", Name: "sonarr"},
		{Owner: "ze0s", Name: "autobrr"},
	} {
		require.NoError(t, r.Store(&Instance{Key: key, Recipe: key.Name}))
	}

	// A directory without a state file is not an instance.
	require.NoError(t, f.MkdirAll("/var/lib/bale/instances/ze0s/half-removed", 0o755))

	keys, err = r.List()
	require.NoError(t, err)
	assert.Equal(t, []Key{
		{Owner: "alice", Name: "sonarr"},
		{Owner: "ze0s", Name: "autobrr"},
		{Owner: "ze0s", Name: "qui"},
	}, keys)
}

func TestRepo_Lock(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	// The state directory does not exist before the first lock.
	unlock, err := r.Lock()
	require.NoError(t, err)

	_, err = r.Lock()
	assert.ErrorIs(t, err, host.ErrLocked)

	require.NoError(t, unlock())

	unlock, err = r.Lock()
	require.NoError(t, err)
	require.NoError(t, unlock())

	// The lock file is not mistaken for an instance.
	keys, err := r.List()
	require.NoError(t, err)
	assert.Empty(t, keys)
}
