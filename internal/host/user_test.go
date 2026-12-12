package host

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// envUserConformance runs the user conformance suite against Local as well.
// The suite makes and removes a real user, so it is for a machine that it
// may change, run as root. The e2e runs it in every distro it launches.
const envUserConformance = "BRRITO_TEST_USERS"

// userMachine is the part of a host that makes users.
type userMachine interface {
	LookupUser(name string) (User, error)
	CreateSystemUser(ctx context.Context, name, home, comment string) error
	DeleteUser(ctx context.Context, name string) error
}

var (
	_ userMachine = (*Local)(nil)
	_ userMachine = (*Fake)(nil)
)

// groupMember is a user every Debian and Ubuntu has, who the suite puts
// into the group of the user it makes.
const groupMember = "nobody"

// joinGroup puts a user into a group, as an admin does with usermod.
func joinGroup(t *testing.T, h userMachine, group, member string) {
	t.Helper()

	switch h := h.(type) {
	case *Fake:
		require.NoError(t, h.JoinGroup(group, member))
	case *Local:
		_, err := h.Run(t.Context(), Command{Name: "/usr/sbin/usermod", Args: []string{"--append", "--groups", group, "--", member}})
		require.NoError(t, err)
	}
}

// deleteGroup removes a group, as an admin does with groupdel.
func deleteGroup(t *testing.T, h userMachine, group string) {
	t.Helper()

	switch h := h.(type) {
	case *Fake:
		require.NoError(t, h.DeleteGroup(group))
	case *Local:
		_, err := h.Run(t.Context(), Command{Name: "/usr/sbin/groupdel", Args: []string{"--", group}})
		require.NoError(t, err)
	}
}

func conformUsers(t *testing.T, fn func(t *testing.T, h userMachine)) {
	t.Helper()

	t.Run("fake", func(t *testing.T) {
		f := NewFake()
		f.AddUser(User{Name: "ze0s", UID: 1000, GID: 1000, Home: "/home/ze0s"})
		// The highest system id is taken, as it is on a machine with one
		// service installed.
		f.AddUser(User{Name: "systemd-network", UID: 999, GID: 999, Home: "/"})
		f.AddUser(User{Name: groupMember, UID: 65534, GID: 65534, Home: "/nonexistent"})

		fn(t, f)
	})

	t.Run("local", func(t *testing.T) {
		if os.Getenv(envUserConformance) == "" {
			t.Skipf("%s is not set: the suite makes a user on the machine", envUserConformance)
		}

		fn(t, NewLocal())
	})
}

func TestConformance_SystemUser(t *testing.T) {
	conformUsers(t, func(t *testing.T, h userMachine) {
		ctx := t.Context()

		const (
			name    = "brrito-test-user"
			home    = "/var/lib/brrito-test-user"
			comment = "made by a test"
		)

		_, err := h.LookupUser(name)
		require.ErrorIs(t, err, ErrUserNotFound)

		err = h.DeleteUser(ctx, name)
		require.ErrorIs(t, err, ErrUserNotFound)
		require.EqualError(t, err, "could not delete user: "+name+": user not found")

		require.NoError(t, h.CreateSystemUser(ctx, name, home, comment))

		// A system user: below the ids of people, with a group of its own,
		// and the home it was given, which no one made.
		got, err := h.LookupUser(name)
		require.NoError(t, err)
		assert.Equal(t, name, got.Name)
		assert.Equal(t, home, got.Home)
		assert.Equal(t, comment, got.Comment)
		assert.Positive(t, got.UID)
		assert.Less(t, got.UID, 1000)
		assert.Positive(t, got.GID)
		assert.Less(t, got.GID, 1000)

		if local, ok := h.(*Local); ok {
			_, err := local.Stat(home)
			require.ErrorIs(t, err, os.ErrNotExist)

			// The user runs a command, and has no shell to log in with.
			res, err := local.Run(ctx, Command{Name: "id", Args: []string{"--name", "--user"}, User: name})
			require.NoError(t, err)
			assert.Equal(t, name+"\n", res.Stdout)

			shell, err := local.Run(ctx, Command{Name: "getent", Args: []string{"passwd", name}})
			require.NoError(t, err)
			assert.Contains(t, shell.Stdout, ":"+comment+":"+home+":/usr/sbin/nologin\n")
		}

		err = h.CreateSystemUser(ctx, name, home, comment)
		require.ErrorIs(t, err, ErrUserExists)
		require.EqualError(t, err, "could not create user: "+name+": user exists")

		require.NoError(t, h.DeleteUser(ctx, name))

		_, err = h.LookupUser(name)
		require.ErrorIs(t, err, ErrUserNotFound)

		// The group went with the user, so the name is free again.
		require.NoError(t, h.CreateSystemUser(ctx, name, home, comment))

		// A group that someone else was put into outlives its user, and is
		// in the way of the next one. That user gets no part of the group.
		joinGroup(t, h, name, groupMember)
		require.NoError(t, h.DeleteUser(ctx, name))

		err = h.CreateSystemUser(ctx, name, home, comment)
		require.ErrorIs(t, err, ErrGroupExists)
		require.NotErrorIs(t, err, ErrUserExists)
		require.EqualError(t, err, "could not create user: "+name+": group exists")

		_, err = h.LookupUser(name)
		require.ErrorIs(t, err, ErrUserNotFound)

		// With the group gone the name is free.
		deleteGroup(t, h, name)

		require.NoError(t, h.CreateSystemUser(ctx, name, home, comment))
		require.NoError(t, h.DeleteUser(ctx, name))
	})
}

func TestFake_CreateSystemUser(t *testing.T) {
	f := NewFake()
	f.AddUser(User{Name: "a", UID: 999, GID: 33, Home: "/"})
	f.AddUser(User{Name: "b", UID: 1000, GID: 998, Home: "/"})

	require.NoError(t, f.CreateSystemUser(t.Context(), "caddy", "/var/lib/caddy", "brrito"))

	got, err := f.LookupUser("caddy")
	require.NoError(t, err)
	assert.Equal(t, User{Name: "caddy", UID: 997, GID: 997, Home: "/var/lib/caddy", Comment: "brrito"}, got)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, f.CreateSystemUser(ctx, "other", "/var/lib/other", "brrito"), context.Canceled)
	require.ErrorIs(t, f.DeleteUser(ctx, "caddy"), context.Canceled)
}

func TestFake_Groups(t *testing.T) {
	f := NewFake()
	f.AddUser(User{Name: "seedbox", UID: 1000, GID: 1000, Home: "/home/seedbox"})

	require.NoError(t, f.CreateSystemUser(t.Context(), "caddy", "/var/lib/caddy", "brrito"))

	require.ErrorIs(t, f.JoinGroup("caddy", "nobody"), ErrUserNotFound)
	require.ErrorContains(t, f.JoinGroup("www-data", "seedbox"), "no such group")
	require.ErrorContains(t, f.DeleteGroup("caddy"), "it is a user's own")

	require.NoError(t, f.JoinGroup("caddy", "seedbox"))
	require.NoError(t, f.JoinGroup("caddy", "seedbox"))
	require.NoError(t, f.DeleteUser(t.Context(), "caddy"))

	// The group that stayed keeps its id, and the next user gets another.
	require.NoError(t, f.CreateSystemUser(t.Context(), "other", "/var/lib/other", "brrito"))

	other, err := f.LookupUser("other")
	require.NoError(t, err)
	assert.Equal(t, 998, other.UID)

	// A member that is deleted leaves the group, which then goes with its
	// own user.
	require.NoError(t, f.JoinGroup("other", "seedbox"))
	require.NoError(t, f.DeleteUser(t.Context(), "seedbox"))
	require.NoError(t, f.DeleteUser(t.Context(), "other"))
	require.NoError(t, f.CreateSystemUser(t.Context(), "other", "/var/lib/other", "brrito"))

	require.ErrorIs(t, f.CreateSystemUser(t.Context(), "caddy", "/var/lib/caddy", "brrito"), ErrGroupExists)
	require.NoError(t, f.DeleteGroup("caddy"))
	require.NoError(t, f.CreateSystemUser(t.Context(), "caddy", "/var/lib/caddy", "brrito"))
}
