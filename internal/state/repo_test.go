package state

import (
	"encoding/json/jsontext"
	"io/fs"
	"syscall"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testDir = "/var/lib/brrito"

var testKey = Key{Owner: "ze0s", Name: "autobrr"}

func newTestInstance() *Instance {
	return &Instance{
		Owner:        "ze0s",
		Name:         "autobrr",
		Recipe:       "autobrr",
		RecipeDigest: "sha256:679bdbd1c65409162a0550a2e9beccd53cbf16a1e37d3453ddd087b3b26c27f6",
		LockOrigin:   "embedded",
		Source:       "prebuilt",
		Version:      "1.60.0",
		Inputs:       map[string]string{"port": "7474", "host": "127.0.0.1"},
		Resources: []Resource{
			{Kind: "dir", ID: "/home/ze0s/.config/autobrr"},
			{Kind: "file", ID: "/home/ze0s/.config/autobrr/config.toml", Attrs: jsontext.Value(`{"mode":"seed","sha256":"abc"}`)},
		},
	}
}

// faultyFiles fails every call on one path with one error, the way a disk
// that goes bad does, or a remove that runs at the same time.
type faultyFiles struct {
	*host.Fake

	path string
	err  error
}

func (f faultyFiles) Stat(name string) (host.FileInfo, error) {
	if name == f.path {
		return host.FileInfo{}, f.err
	}

	return f.Fake.Stat(name)
}

func (f faultyFiles) ReadDir(name string) ([]string, error) {
	if name == f.path {
		return nil, f.err
	}

	return f.Fake.ReadDir(name)
}

func (f faultyFiles) Remove(name string) error {
	if name == f.path {
		return f.err
	}

	return f.Fake.Remove(name)
}

func (f faultyFiles) RemoveAll(name string) error {
	if name == f.path {
		return f.err
	}

	return f.Fake.RemoveAll(name)
}

func TestRepo_Store(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	instance := newTestInstance()
	require.NoError(t, r.Store(instance))
	assert.Equal(t, SchemaVersion, instance.Schema)

	// The file format is a contract with every later brrito, so it is pinned here.
	const want = `{
  "schema": 1,
  "owner": "ze0s",
  "name": "autobrr",
  "recipe": "autobrr",
  "recipe_digest": "sha256:679bdbd1c65409162a0550a2e9beccd53cbf16a1e37d3453ddd087b3b26c27f6",
  "lock_origin": "embedded",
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

	data, err := f.ReadFile("/var/lib/brrito/instances/ze0s/autobrr/state.json")
	require.NoError(t, err)
	//nolint:testifylint // The exact bytes are the point: key order and indentation are pinned too.
	assert.Equal(t, want, string(data))

	info, err := f.Stat("/var/lib/brrito/instances/ze0s/autobrr/state.json")
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode)

	// The unit runs through the instance directory as the owner.
	for _, dir := range []string{"/var/lib/brrito", "/var/lib/brrito/instances", "/var/lib/brrito/instances/ze0s", "/var/lib/brrito/instances/ze0s/autobrr"} {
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
	assert.Equal(t, want.RecipeDigest, got.RecipeDigest)
	assert.Equal(t, want.LockOrigin, got.LockOrigin)
	assert.Equal(t, want.Source, got.Source)
	assert.Equal(t, want.Version, got.Version)
	assert.Equal(t, want.Inputs, got.Inputs)

	require.Len(t, got.Resources, 2)
	assert.Equal(t, Resource{Kind: "dir", ID: "/home/ze0s/.config/autobrr"}, got.Resources[0])
	assert.Equal(t, "file", got.Resources[1].Kind)
	// Attrs come back byte for byte, though the file indents them.
	assert.Equal(t, want.Resources[1].Attrs, got.Resources[1].Attrs)
}

// What a kind hands out is what it gets back. An empty object is still an
// object, and only attrs that were never set read back as none.
func TestRepo_FindByKey_Attrs(t *testing.T) {
	tests := []struct {
		name  string
		attrs jsontext.Value
	}{
		{
			name: "none",
		},
		{
			name:  "object",
			attrs: jsontext.Value(`{"mode":"seed","sha256":"abc"}`),
		},
		{
			name:  "empty_object",
			attrs: jsontext.Value(`{}`),
		},
		{
			name:  "nested",
			attrs: jsontext.Value(`{"paths":["/a b","/c"],"owner":{"uid":1000}}`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			r := NewRepo(f, testDir)

			instance := newTestInstance()
			instance.Resources = []Resource{{Kind: "file", ID: "/etc/autobrr", Attrs: tt.attrs}}
			require.NoError(t, r.Store(instance))

			got, err := r.FindByKey(testKey)
			require.NoError(t, err)
			require.Len(t, got.Resources, 1)
			assert.Equal(t, tt.attrs, got.Resources[0].Attrs)
		})
	}
}

func TestRepo_FindByKey_Errors(t *testing.T) {
	const path = "/var/lib/brrito/instances/ze0s/autobrr/state.json"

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
			wantErr: "schema 2 is newer than this brrito, which reads up to 1",
		},
		{
			// A newer brrito gave a field another shape. That is still a
			// newer file, not a broken one.
			name:    "newer_schema_other_shape",
			key:     testKey,
			content: `{"schema":2,"owner":"ze0s","name":"autobrr","inputs":{"port":7474}}`,
			wantErr: "schema 2 is newer than this brrito, which reads up to 1",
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
				require.NoError(t, f.MkdirAll("/var/lib/brrito/instances/ze0s/autobrr", 0o755))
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

// A field this brrito does not know must not stop it from reading a file that
// claims the same schema version.
func TestRepo_FindByKey_UnknownField(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	require.NoError(t, f.MkdirAll("/var/lib/brrito/instances/ze0s/autobrr", 0o755))
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/ze0s/autobrr/state.json", []byte(`{"schema":1,"owner":"ze0s","name":"autobrr","later":true}`), 0o600))

	got, err := r.FindByKey(testKey)
	require.NoError(t, err)
	assert.Equal(t, testKey, got.Key)
}

// A file from a brrito before the recipe's digest reads as it did, with
// neither the digest nor the lock's origin, and the schema stays 1: an older
// brrito reads a file that has them, as the test above shows of any field it
// does not know.
func TestRepo_FindByKey_NoRecipeDigest(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	require.NoError(t, f.MkdirAll("/var/lib/brrito/instances/ze0s/autobrr", 0o755))
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/ze0s/autobrr/state.json", []byte(`{
  "schema": 1,
  "owner": "ze0s",
  "name": "autobrr",
  "recipe": "autobrr",
  "source": "prebuilt",
  "version": "1.60.0",
  "resources": []
}
`), 0o600))

	got, err := r.FindByKey(testKey)
	require.NoError(t, err)
	assert.Equal(t, &Instance{
		Schema:    1,
		Key:       testKey,
		Recipe:    "autobrr",
		Source:    "prebuilt",
		Version:   "1.60.0",
		Resources: []Resource{},
	}, got)

	require.NoError(t, r.Store(got))

	data, err := f.ReadFile("/var/lib/brrito/instances/ze0s/autobrr/state.json")
	require.NoError(t, err)
	assert.NotContains(t, string(data), "recipe_digest")
	assert.NotContains(t, string(data), "lock_origin")
}

// An instance that cannot be read is not a missing one. A caller that took it
// for missing would install over it.
func TestRepo_FindByKey_Unreadable(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	// A directory where the state file belongs fails the read.
	require.NoError(t, f.MkdirAll("/var/lib/brrito/instances/ze0s/autobrr/state.json", 0o755))

	got, err := r.FindByKey(testKey)
	assert.Nil(t, got)
	require.ErrorContains(t, err, "could not read state of instance: ze0s/autobrr")
	assert.NotErrorIs(t, err, ErrNotFound)
}

func TestRepo_Delete(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	require.NoError(t, r.Store(newTestInstance()))
	require.NoError(t, r.Delete(testKey))

	_, err := r.FindByKey(testKey)
	assert.ErrorIs(t, err, ErrNotFound)

	// The owner's last instance takes the owner's directory with it.
	names, err := f.ReadDir("/var/lib/brrito/instances")
	require.NoError(t, err)
	assert.Empty(t, names)

	assert.ErrorIs(t, r.Delete(testKey), ErrNotFound)
	assert.ErrorContains(t, r.Delete(Key{Owner: "ze0s", Name: "../autobrr"}), "invalid instance name")
}

// An instance with no owner is kept in a directory no owner can have.
func TestRepo_NoOwner(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	key := Key{Name: "nginx"}

	assert.Equal(t, "/var/lib/brrito/instances/@machine/nginx", r.InstanceDir(key))
	assert.Equal(t, "/var/lib/brrito/secrets/@machine/nginx.json", r.SecretsPath(key))

	require.NoError(t, r.Store(&Instance{Key: key, Recipe: "nginx", Source: "package"}))

	data, err := f.ReadFile("/var/lib/brrito/instances/@machine/nginx/state.json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"schema":1,"owner":"","name":"nginx","recipe":"nginx","source":"package","resources":[]}`, string(data))

	got, err := r.FindByKey(key)
	require.NoError(t, err)
	assert.Equal(t, key, got.Key)

	// A user of that name has an instance of their own.
	_, err = r.FindByKey(Key{Owner: "nginx", Name: "nginx"})
	require.ErrorIs(t, err, ErrNotFound)

	keys, err := r.List()
	require.NoError(t, err)
	assert.Equal(t, []Key{key}, keys)

	require.NoError(t, r.Delete(key))

	// The last instance with no owner takes their directory with it.
	names, err := f.ReadDir("/var/lib/brrito/instances")
	require.NoError(t, err)
	assert.Empty(t, names)
}

func TestRepo_Delete_TakesWhatIsLeft(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	other := newTestInstance()
	other.Name = "qui"

	require.NoError(t, r.Store(newTestInstance()))
	require.NoError(t, r.Store(other))

	// What a brrito leaves when it is killed while it writes the state file.
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/ze0s/autobrr/.state.json.tmp-1", nil, 0o600))

	require.NoError(t, r.Delete(testKey))

	// The owner still has an instance, so the owner's directory stays.
	names, err := f.ReadDir("/var/lib/brrito/instances/ze0s")
	require.NoError(t, err)
	assert.Equal(t, []string{"qui"}, names)

	require.NoError(t, r.Delete(other.Key))

	names, err = f.ReadDir("/var/lib/brrito/instances")
	require.NoError(t, err)
	assert.Empty(t, names)
}

// Secrets lie outside the instance directory, since a remove without a
// purge keeps them. The owner's directory for them goes with the last file
// in it.
func TestRepo_Delete_Secrets(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	other := newTestInstance()
	other.Name = "qui"

	assert.Equal(t, "/var/lib/brrito/secrets/ze0s/autobrr.json", r.SecretsPath(testKey))
	assert.Equal(t, "/var/lib/brrito/secrets/ze0s/qui.json", r.SecretsPath(other.Key))

	require.NoError(t, r.Store(newTestInstance()))
	require.NoError(t, r.Store(other))
	require.NoError(t, f.MkdirAll("/var/lib/brrito/secrets/ze0s", 0o755))
	require.NoError(t, f.WriteFile(r.SecretsPath(other.Key), []byte("{}"), 0o600))

	// An instance that kept its secrets leaves them, and its owner's
	// directory with them.
	require.NoError(t, r.Delete(other.Key))

	names, err := f.ReadDir("/var/lib/brrito/secrets/ze0s")
	require.NoError(t, err)
	assert.Equal(t, []string{"qui.json"}, names)

	require.NoError(t, f.Remove(r.SecretsPath(other.Key)))
	require.NoError(t, r.Delete(testKey))

	names, err = f.ReadDir("/var/lib/brrito/secrets")
	require.NoError(t, err)
	assert.Empty(t, names)
}

func TestRepo_Delete_Faults(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		wantErr string
	}{
		{
			name:    "state_file",
			path:    "/var/lib/brrito/instances/ze0s/autobrr/state.json",
			wantErr: "could not delete state of instance: ze0s/autobrr",
		},
		{
			name:    "instance_directory",
			path:    "/var/lib/brrito/instances/ze0s/autobrr",
			wantErr: "could not delete directory of instance: ze0s/autobrr",
		},
		{
			name:    "owner_directory",
			path:    "/var/lib/brrito/instances/ze0s",
			wantErr: "could not delete directory of owner: ze0s",
		},
		{
			name:    "secrets_directory",
			path:    "/var/lib/brrito/secrets/ze0s",
			wantErr: "could not delete secrets directory of owner: ze0s",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			require.NoError(t, NewRepo(f, testDir).Store(newTestInstance()))

			r := NewRepo(faultyFiles{Fake: f, path: tt.path, err: syscall.EIO}, testDir)

			err := r.Delete(testKey)
			require.ErrorContains(t, err, tt.wantErr)
			require.ErrorIs(t, err, syscall.EIO)
			assert.NotErrorIs(t, err, ErrNotFound)
		})
	}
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
		{Name: "nginx"},
		// Its directory sorts ahead of the one for no owner.
		{Owner: "0day", Name: "radarr"},
		{Name: "caddy"},
	} {
		require.NoError(t, r.Store(&Instance{Key: key, Recipe: key.Name}))
	}

	// None of these is an instance: a directory without a state file, a file
	// where an owner or an instance would be, and a directory that holds a
	// state file under a name no key has.
	require.NoError(t, f.MkdirAll("/var/lib/brrito/instances/ze0s/half-removed", 0o755))
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/README", nil, 0o600))
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/ze0s/notes", nil, 0o600))
	require.NoError(t, f.MkdirAll("/var/lib/brrito/instances/ze0s/autobrr.bak", 0o755))
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/ze0s/autobrr.bak/state.json", []byte(`{"schema":1,"owner":"ze0s","name":"autobrr"}`), 0o600))

	keys, err = r.List()
	require.NoError(t, err)
	assert.Equal(t, []Key{
		{Name: "caddy"},
		{Name: "nginx"},
		{Owner: "0day", Name: "radarr"},
		{Owner: "alice", Name: "sonarr"},
		{Owner: "ze0s", Name: "autobrr"},
		{Owner: "ze0s", Name: "qui"},
	}, keys)
}

// List takes no lock. What a remove takes away while it reads is skipped, and
// what cannot be read is an error: an instance that is left out reads as one
// that is not there.
// Dirs lists every directory an instance can have, with or without state:
// an apply writes its journal there before it stores the instance.
func TestRepo_Dirs(t *testing.T) {
	f := host.NewFake()
	r := NewRepo(f, testDir)

	keys, err := r.Dirs()
	require.NoError(t, err)
	assert.Empty(t, keys)

	require.NoError(t, r.Store(&Instance{Owner: "ze0s", Name: "autobrr", Recipe: "autobrr"}))
	require.NoError(t, r.Store(&Instance{Name: "nginx", Recipe: "nginx"}))

	require.NoError(t, f.MkdirAll("/var/lib/brrito/instances/ze0s/half-installed", 0o755))
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/ze0s/half-installed/journal.json", nil, 0o600))

	// A file is no directory of an instance, and a name no key has is none.
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/README", nil, 0o600))
	require.NoError(t, f.WriteFile("/var/lib/brrito/instances/ze0s/notes", nil, 0o600))
	require.NoError(t, f.MkdirAll("/var/lib/brrito/instances/ze0s/autobrr.bak", 0o755))

	keys, err = r.Dirs()
	require.NoError(t, err)
	assert.Equal(t, []Key{
		{Name: "nginx"},
		{Owner: "ze0s", Name: "autobrr"},
		{Owner: "ze0s", Name: "half-installed"},
	}, keys)

	listed, err := r.List()
	require.NoError(t, err)
	assert.Equal(t, []Key{{Name: "nginx"}, {Owner: "ze0s", Name: "autobrr"}}, listed)
}

func TestRepo_List_Faults(t *testing.T) {
	const (
		instances = "/var/lib/brrito/instances"
		owner     = instances + "/ze0s"
		statePath = owner + "/autobrr/state.json"
	)

	sonarr := Key{Owner: "alice", Name: "sonarr"}
	qui := Key{Owner: "ze0s", Name: "qui"}

	tests := []struct {
		name    string
		path    string
		err     error
		want    []Key
		wantErr string
	}{
		{
			name: "owner_removed_meanwhile",
			path: owner,
			err:  fs.ErrNotExist,
			want: []Key{sonarr},
		},
		{
			name: "instance_removed_meanwhile",
			path: statePath,
			err:  fs.ErrNotExist,
			want: []Key{sonarr, qui},
		},
		{
			name:    "instances_unreadable",
			path:    instances,
			err:     syscall.EIO,
			wantErr: "could not list instances",
		},
		{
			name:    "owner_unreadable",
			path:    owner,
			err:     syscall.EIO,
			wantErr: "could not list instances of owner: ze0s",
		},
		{
			name:    "instance_unreadable",
			path:    statePath,
			err:     syscall.EIO,
			wantErr: "could not list instance: ze0s/autobrr",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()

			for _, key := range []Key{testKey, qui, sonarr} {
				require.NoError(t, NewRepo(f, testDir).Store(&Instance{Key: key, Recipe: key.Name}))
			}

			r := NewRepo(faultyFiles{Fake: f, path: tt.path, err: tt.err}, testDir)

			keys, err := r.List()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.ErrorIs(t, err, tt.err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, keys)
		})
	}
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
