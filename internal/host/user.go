package host

import (
	"context"

	"github.com/autobrr/bale/pkg/errors"
)

// ErrUserExists reports a user name the host already has.
var ErrUserExists = errors.Sentinel("user exists")

// The programs that make and remove a user, where Debian and Ubuntu put
// them: bale may run with a PATH that leaves /usr/sbin out. Both are in the
// passwd package, which every install has.
const (
	useradd = "/usr/sbin/useradd"
	userdel = "/usr/sbin/userdel"
)

// What useradd and userdel exit with, as their man pages have it.
const (
	useraddExists   = 9
	userdelNotFound = 6
)

// noLogin is the shell of a user nobody logs in as.
const noLogin = "/usr/sbin/nologin"

// CreateSystemUser makes a user for a service to run as: a system user with
// a group of its name, no password and no shell to log in with. home is its
// home directory, which is not created, and comment is what the host keeps
// about it. A name that is taken fails with an error that matches
// ErrUserExists.
func (l *Local) CreateSystemUser(ctx context.Context, name, home, comment string) error {
	_, err := l.Run(ctx, Command{
		Name: useradd,
		Args: []string{
			"--system", "--user-group", "--home-dir", home, "--no-create-home",
			"--shell", noLogin, "--comment", comment, "--", name,
		},
		Env: []string{"LC_ALL=C"},
	})
	if err == nil {
		return nil
	}

	if exitErr, ok := errors.AsType[*ExitError](err); ok && exitErr.Result.ExitCode == useraddExists {
		return errors.Wrap(ErrUserExists, "could not create user: %s", name)
	}

	return errors.Wrap(err, "could not create user: %s", name)
}

// DeleteUser removes a user, and the group of its name when no one else is
// in it. Its home directory stays. A name the host does not know fails with
// an error that matches ErrUserNotFound, and a user that still runs a
// process is not removed.
func (l *Local) DeleteUser(ctx context.Context, name string) error {
	_, err := l.Run(ctx, Command{Name: userdel, Args: []string{"--", name}, Env: []string{"LC_ALL=C"}})
	if err == nil {
		return nil
	}

	if exitErr, ok := errors.AsType[*ExitError](err); ok && exitErr.Result.ExitCode == userdelNotFound {
		return errors.Wrap(ErrUserNotFound, "could not delete user: %s", name)
	}

	return errors.Wrap(err, "could not delete user: %s", name)
}
