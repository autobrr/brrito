package resource

import (
	"context"
	"encoding/json/jsontext"
	"io/fs"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testHome      = "/home/ze0s"
	testConfigDir = testHome + "/.config/autobrr"
)

var testOwner = Owner{UID: 1000, GID: 1000}

// resource lists what every kind answers. The engine declares the interface
// it needs. This copy holds the kinds to one shape until it does.
type resource interface {
	Kind() string
	ID() string
	Attrs() (jsontext.Value, error)
	Diff(ctx context.Context) (Change, error)
	Apply(ctx context.Context) error
	Stays(purge bool) bool
	Delete(ctx context.Context, purge bool) error
	Snapshot(ctx context.Context) (jsontext.Value, error)
	Restore(ctx context.Context, snapshot jsontext.Value) error
}

var (
	_ resource = (*Dir)(nil)
	_ resource = (*File)(nil)
	_ resource = (*Artifact)(nil)
	_ resource = (*Data)(nil)
)

// newHost returns a machine with the owner's home on it, as a real one has
// before brrito installs anything for them.
func newHost(t *testing.T) *host.Fake {
	t.Helper()

	f := host.NewFake()
	require.NoError(t, f.MkdirAll(testHome, 0o755))
	require.NoError(t, f.Chown(testHome, testOwner.UID, testOwner.GID))

	return f
}

// assertPath checks the mode and the owner of what is at name.
func assertPath(t *testing.T, f *host.Fake, name string, perm fs.FileMode, owner Owner) {
	t.Helper()

	info, err := f.Stat(name)
	require.NoError(t, err)
	assert.Equal(t, perm, info.Mode.Perm(), "mode of %s", name)
	have := Owner{UID: info.UID, GID: info.GID}
	assert.Equal(t, owner, have, "owner of %s", name)
}

func assertMissing(t *testing.T, f *host.Fake, name string) {
	t.Helper()

	_, err := f.Lstat(name)
	assert.ErrorIs(t, err, fs.ErrNotExist, name)
}

// mkdir makes a directory that belongs to owner. Those above it are root's.
func mkdir(t *testing.T, f *host.Fake, name string, owner Owner) {
	t.Helper()

	require.NoError(t, f.MkdirAll(name, 0o755))
	require.NoError(t, f.Chown(name, owner.UID, owner.GID))
}

// link makes a symlink that belongs to owner, as one they made does.
func link(t *testing.T, f *host.Fake, target, name string, owner Owner) {
	t.Helper()

	require.NoError(t, f.Symlink(target, name))
	require.NoError(t, f.Chown(name, owner.UID, owner.GID))
}

func TestCheckLinks(t *testing.T) {
	var (
		root   = Owner{}
		other  = Owner{UID: 2000, GID: 2000}
		config = testHome + "/.config"
	)

	tests := []struct {
		name    string
		path    string
		prepare func(t *testing.T, f *host.Fake)
		wantErr string
	}{
		{
			name:    "nothing_there_yet",
			path:    testConfigDir,
			prepare: func(*testing.T, *host.Fake) {},
		},
		{
			name: "no_link",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, testConfigDir, root)
			},
		},
		{
			// The owner keeps their config on another disk.
			name: "own_link_to_own_directory",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, "/mnt/disk/config", testOwner)
				link(t, f, "/mnt/disk/config", config, testOwner)
			},
		},
		{
			name: "own_link_to_roots_directory",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, "/etc", root)
				link(t, f, "/etc", config, testOwner)
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + config + " leads out of what user 1000 owns",
		},
		{
			name: "own_link_to_another_users_directory",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, "/home/other/.config", other)
				link(t, f, "/home/other/.config", config, testOwner)
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + config + " leads out of what user 1000 owns",
		},
		{
			name: "another_users_link_to_their_directory",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, "/home/other/.config", other)
				link(t, f, "/home/other/.config", config, other)
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + config + " leads out of what user 1000 owns",
		},
		{
			// A user can hard link a symlink of root's into their home, so
			// who owns the link says too little.
			name: "roots_link_in_the_owners_directory",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, "/etc", root)
				link(t, f, "/etc", config, root)
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + config + " leads out of what user 1000 owns",
		},
		{
			// A directory of root's that others may write to, such as /tmp,
			// holds links that root never made.
			name: "own_link_in_roots_directory",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, config, root)
				mkdir(t, f, "/etc/nginx", root)
				link(t, f, "/etc/nginx", testConfigDir, testOwner)
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + testConfigDir + " leads out of what user 1000 owns",
		},
		{
			// The admin keeps the homes on another disk.
			name: "roots_link_in_roots_directory",
			path: "/srv/ze0s/.config/autobrr",
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, "/data/srv/ze0s", testOwner)
				link(t, f, "/data/srv", "/srv", root)
			},
		},
		{
			// What a link leads to is the directory the next name is in.
			name: "roots_link_right_below_a_link",
			path: "/srv/.config/autobrr",
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, "/etc", root)
				mkdir(t, f, "/data/ze0s", testOwner)
				link(t, f, "/data/ze0s", "/srv", root)
				link(t, f, "/etc", "/data/ze0s/.config", root)
			},
			wantErr: "could not use /srv/.config/autobrr: the symlink /srv/.config leads out of what user 1000 owns",
		},
		{
			name: "the_path_itself",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				mkdir(t, f, config, testOwner)
				mkdir(t, f, "/etc/nginx", root)
				link(t, f, "/etc/nginx", testConfigDir, testOwner)
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + testConfigDir + " leads out of what user 1000 owns",
		},
		{
			name: "link_to_nothing",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				link(t, f, "/nowhere", config, testOwner)
			},
			wantErr: "could not use " + testConfigDir + ": the symlink " + config + " leads nowhere",
		},
		{
			name: "file_on_the_way",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				require.NoError(t, f.WriteFile(config, nil, 0o644))
			},
			wantErr: "could not check the way to: " + testConfigDir + ": could not stat: " + testConfigDir + ": not a directory",
		},
		{
			name: "link_in_a_loop",
			path: testConfigDir,
			prepare: func(t *testing.T, f *host.Fake) {
				link(t, f, testHome+"/loop", config, testOwner)
				link(t, f, config, testHome+"/loop", testOwner)
			},
			wantErr: "could not follow symlink: " + config + ": could not stat: " + config + ": too many levels of symbolic links",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHost(t)
			tt.prepare(t, f)

			err := checkLinks(f, tt.path, testOwner)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)

				return
			}

			assert.NoError(t, err)
		})
	}
}

func TestPerm(t *testing.T) {
	text, err := Perm(0o640).MarshalText()
	require.NoError(t, err)
	assert.Equal(t, "0640", string(text))

	var p Perm
	require.NoError(t, p.UnmarshalText([]byte("0700")))
	assert.Equal(t, Perm(0o700), p)

	for _, bad := range []string{"", "rwx", "0888", "1777", "-1"} {
		assert.Error(t, p.UnmarshalText([]byte(bad)), bad)
	}
}

func TestMissingParents(t *testing.T) {
	f := newHost(t)

	missing, err := missingParents(f, testConfig)
	require.NoError(t, err)
	assert.Equal(t, []string{testHome + "/.config", testConfigDir}, missing)

	// A file where a directory has to be is not a directory to create.
	require.NoError(t, f.WriteFile(testHome+"/.config", nil, 0o644))

	_, err = missingParents(f, testConfig)
	assert.EqualError(t, err, "could not check the directories above: "+testConfig+": could not stat: "+testConfigDir+": not a directory")
}
