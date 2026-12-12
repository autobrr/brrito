package host

import (
	"context"

	"github.com/autobrr/bale/pkg/errors"
)

// highestSystemID is the first id useradd tries for a system user. It takes
// the highest one that is free, going down.
const highestSystemID = 999

// CreateSystemUser makes a system user as Local does: with a group of its
// own, and the highest id below 1000 that no user has.
func (f *Fake) CreateSystemUser(ctx context.Context, name, home, comment string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not create user: %s", name)
	}

	if _, ok := f.users[name]; ok {
		return errors.Wrap(ErrUserExists, "could not create user: %s", name)
	}

	id := highestSystemID

	for taken := true; taken; {
		taken = false

		for _, u := range f.users {
			if u.UID == id || u.GID == id {
				taken = true
				id--

				break
			}
		}
	}

	f.users[name] = User{Name: name, UID: id, GID: id, Home: home, Comment: comment}

	return nil
}

// DeleteUser removes a user. What the user owns keeps its numbers.
func (f *Fake) DeleteUser(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not delete user: %s", name)
	}

	if _, ok := f.users[name]; !ok {
		return errors.Wrap(ErrUserNotFound, "could not delete user: %s", name)
	}

	delete(f.users, name)

	return nil
}
