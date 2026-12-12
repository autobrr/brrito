package resource

import (
	"io/fs"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ resource = (*User)(nil)

const (
	testService     = "caddy"
	testServiceHome = "/var/lib/caddy"
)

func TestUser_Apply(t *testing.T) {
	f := host.NewFake()
	u := NewUser(f, f, testService, testServiceHome)

	change, err := u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	require.NoError(t, u.Apply(t.Context()))

	got, err := f.LookupUser(testService)
	require.NoError(t, err)
	assert.Equal(t, host.User{Name: testService, UID: 999, GID: 999, Home: testServiceHome, Comment: "made by brrito"}, got)

	// The home is another resource's to create.
	_, err = f.Stat(testServiceHome)
	require.ErrorIs(t, err, fs.ErrNotExist)

	change, err = u.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, u.Apply(t.Context()))

	attrs, err := u.Attrs()
	require.NoError(t, err)
	assert.JSONEq(t, `{"home":"/var/lib/caddy"}`, string(attrs))
}

// A user that was removed leaves its group behind when someone else was
// put into it. The next user is not put into that group, whose members
// would read what is kept for the user's group alone.
func TestUser_GroupLeftBehind(t *testing.T) {
	f := host.NewFake()
	f.AddUser(host.User{Name: "seedbox", UID: 1000, GID: 1000, Home: "/home/seedbox"})

	u := NewUser(f, f, testService, testServiceHome)
	require.NoError(t, u.Apply(t.Context()))

	require.NoError(t, f.JoinGroup(testService, "seedbox"))
	require.NoError(t, u.Delete(t.Context(), true))

	_, err := f.LookupUser(testService)
	require.ErrorIs(t, err, host.ErrUserNotFound)

	err = NewUser(f, f, testService, testServiceHome).Apply(t.Context())
	require.EqualError(t, err, "could not create user caddy: the machine has a group caddy and no user of that name, and brrito puts the user into no group that others may be in. See who is in it with `getent group caddy`, remove it with `groupdel caddy`, and install again")

	_, err = f.LookupUser(testService)
	require.ErrorIs(t, err, host.ErrUserNotFound)

	require.NoError(t, f.DeleteGroup(testService))
	require.NoError(t, NewUser(f, f, testService, testServiceHome).Apply(t.Context()))
}

func TestUser_Existing(t *testing.T) {
	t.Run("is used as it is", func(t *testing.T) {
		f := host.NewFake()
		f.AddUser(host.User{Name: testService, UID: 120, GID: 130, Home: testServiceHome, Comment: "Caddy web server"})

		u := NewUser(f, f, testService, testServiceHome)

		change, err := u.Diff(t.Context())
		require.NoError(t, err)
		assert.Equal(t, Change{Action: ActionNone}, change)

		require.NoError(t, u.Apply(t.Context()))

		// It is not brrito's, so it outlives a purge.
		assert.True(t, u.Stays(true))
		require.NoError(t, u.Delete(t.Context(), true))

		_, err = f.LookupUser(testService)
		require.NoError(t, err)
	})

	t.Run("with another home is refused", func(t *testing.T) {
		f := host.NewFake()
		f.AddUser(host.User{Name: testService, UID: 1001, GID: 1001, Home: "/home/caddy"})

		u := NewUser(f, f, testService, testServiceHome)

		_, err := u.Diff(t.Context())
		require.EqualError(t, err, "could not use user caddy: its home is /home/caddy, and the app keeps its data in /var/lib/caddy")

		require.Error(t, u.Apply(t.Context()))
	})
}

func TestUser_Delete(t *testing.T) {
	f := host.NewFake()
	require.NoError(t, NewUser(f, f, testService, testServiceHome).Apply(t.Context()))

	// A remove forgets the user, and the next install finds it there.
	u := NewUser(f, f, testService, testServiceHome)

	assert.True(t, u.Stays(false))
	require.NoError(t, u.Delete(t.Context(), false))

	_, err := f.LookupUser(testService)
	require.NoError(t, err, "what the app wrote belongs to the user")

	// It is still the one brrito made, which a purge takes.
	loaded, err := LoadUser(f, f, testService, []byte(`{"home":"/var/lib/caddy"}`))
	require.NoError(t, err)

	assert.False(t, loaded.Stays(true))
	require.NoError(t, loaded.Delete(t.Context(), true))

	_, err = f.LookupUser(testService)
	require.ErrorIs(t, err, host.ErrUserNotFound)

	// A purge that runs again has nothing to do.
	assert.False(t, loaded.Stays(true))
	require.NoError(t, loaded.Delete(t.Context(), true))

	err = loaded.Apply(t.Context())
	require.EqualError(t, err, "could not create user caddy: it is one state keeps, and no recipe asks for it")
}

func TestUser_Restore(t *testing.T) {
	t.Run("removes the user it made", func(t *testing.T) {
		f := host.NewFake()
		u := NewUser(f, f, testService, testServiceHome)

		snapshot, err := u.Snapshot(t.Context())
		require.NoError(t, err)
		assert.JSONEq(t, `{"exists":false}`, string(snapshot))

		require.NoError(t, u.Apply(t.Context()))
		require.NoError(t, u.Restore(t.Context(), snapshot))

		_, err = f.LookupUser(testService)
		require.ErrorIs(t, err, host.ErrUserNotFound)

		// An undo that runs again finds the user gone.
		require.NoError(t, u.Restore(t.Context(), snapshot))
	})

	t.Run("keeps the user whose home holds data", func(t *testing.T) {
		f := host.NewFake()
		u := NewUser(f, f, testService, testServiceHome)

		snapshot, err := u.Snapshot(t.Context())
		require.NoError(t, err)

		require.NoError(t, u.Apply(t.Context()))
		// The app started and wrote to its home, so the undo of the home
		// left it.
		require.NoError(t, f.MkdirAll(testServiceHome, 0o750))

		require.NoError(t, u.Restore(t.Context(), snapshot))

		_, err = f.LookupUser(testService)
		require.NoError(t, err)
	})

	t.Run("leaves a user that was there", func(t *testing.T) {
		f := host.NewFake()
		f.AddUser(host.User{Name: testService, UID: 120, GID: 130, Home: testServiceHome, Comment: "made by brrito"})

		u := NewUser(f, f, testService, testServiceHome)

		snapshot, err := u.Snapshot(t.Context())
		require.NoError(t, err)
		assert.JSONEq(t, `{"exists":true}`, string(snapshot))

		require.NoError(t, u.Apply(t.Context()))
		require.NoError(t, u.Restore(t.Context(), snapshot))

		_, err = f.LookupUser(testService)
		require.NoError(t, err)
	})
}

// ownerOf looks a user up the way the engine does for a directory or a file
// of a user it makes.
func ownerOf(f *host.Fake, name string) OwnerLookup {
	return func() (Owner, error) {
		u, err := f.LookupUser(name)
		if err != nil {
			return Owner{}, err
		}

		return Owner{UID: u.UID, GID: u.GID}, nil
	}
}

func TestDir_OwnedLater(t *testing.T) {
	f := host.NewFake()
	require.NoError(t, f.MkdirAll("/var/lib", 0o755))

	d := NewLastingDir(f, testServiceHome, 0o750, Owner{}).OwnedLater(ownerOf(f, testService))

	// A plan is made before the user is.
	change, err := d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	err = d.Apply(t.Context())
	require.EqualError(t, err, "could not create directory /var/lib/caddy: the user it belongs to is not there")

	require.NoError(t, NewUser(f, f, testService, testServiceHome).Apply(t.Context()))
	require.NoError(t, d.Apply(t.Context()))

	assertPath(t, f, testServiceHome, 0o750, Owner{UID: 999, GID: 999})

	// State keeps the numbers the apply found.
	attrs, err := d.Attrs()
	require.NoError(t, err)
	assert.JSONEq(t, `{"perm":"0750","owner":{"uid":999,"gid":999},"lasting":true}`, string(attrs))

	change, err = d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
}

func TestDir_OwnedLater_LeftBehind(t *testing.T) {
	f := host.NewFake()
	// The home of a user that is gone, from an install before.
	require.NoError(t, f.MkdirAll(testServiceHome, 0o750))
	require.NoError(t, f.Chown(testServiceHome, 997, 997))

	d := NewLastingDir(f, testServiceHome, 0o750, Owner{}).OwnedLater(ownerOf(f, testService))

	change, err := d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action:      ActionUpdate,
		Differences: []Difference{{Field: "owner", Have: "997:997", Want: "a user this apply makes"}},
	}, change)

	require.NoError(t, NewUser(f, f, testService, testServiceHome).Apply(t.Context()))
	require.NoError(t, d.Apply(t.Context()))

	assertPath(t, f, testServiceHome, 0o750, Owner{UID: 999, GID: 999})
}

func TestFile_OwnedLater(t *testing.T) {
	f := host.NewFake()
	require.NoError(t, f.MkdirAll("/etc/caddy/brrito", 0o755))

	// Root writes the file, and the group of the user reads it.
	group := func() (Owner, error) {
		owner, err := ownerOf(f, testService)()

		return Owner{GID: owner.GID}, err
	}

	file := NewFile(f, "/etc/caddy/brrito/login", []byte("basic_auth\n"), ModeManaged, 0o640, Owner{}).OwnedLater(group)

	change, err := file.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	err = file.Apply(t.Context())
	require.EqualError(t, err, "could not write file /etc/caddy/brrito/login: the user it belongs to is not there")

	require.NoError(t, NewUser(f, f, testService, testServiceHome).Apply(t.Context()))
	require.NoError(t, file.Apply(t.Context()))

	assertPath(t, f, "/etc/caddy/brrito/login", 0o640, Owner{GID: 999})

	change, err = file.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
}
