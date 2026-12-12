package host

import (
	"context"
	"slices"

	"github.com/autobrr/brrito/pkg/errors"
)

// highestSystemID is the first id useradd tries for a system user. It takes
// the highest one that is free, going down.
const highestSystemID = 999

// JoinGroup puts a user into the group of another user's name, as
// `usermod --append --groups` does. The group then outlives its user.
func (f *Fake) JoinGroup(group, member string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if _, ok := f.users[member]; !ok {
		return errors.Wrap(ErrUserNotFound, "could not add user to group %s: %s", group, member)
	}

	if _, left := f.groups[group]; !left {
		if _, ok := f.users[group]; !ok {
			return errors.New("could not add user %s to group: %s: no such group", member, group)
		}
	}

	if !slices.Contains(f.members[group], member) {
		f.members[group] = append(f.members[group], member)
	}

	return nil
}

// DeleteGroup removes a group that its user left behind, as groupdel does.
func (f *Fake) DeleteGroup(name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if _, ok := f.groups[name]; !ok {
		return errors.New("could not delete group: %s: no such group, or it is a user's own", name)
	}

	delete(f.groups, name)
	delete(f.members, name)

	return nil
}

// CreateSystemUser makes a system user as Local does: with a group of its
// own, and the highest id below 1000 that no user and no group has. A group
// of the user's name that an earlier user left behind is in the way.
func (f *Fake) CreateSystemUser(ctx context.Context, name, home, comment string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not create user: %s", name)
	}

	if _, ok := f.users[name]; ok {
		return errors.Wrap(ErrUserExists, "could not create user: %s", name)
	}

	if _, ok := f.groups[name]; ok {
		return errors.Wrap(ErrGroupExists, "could not create user: %s", name)
	}

	id := highestSystemID

	for f.idTaken(id) {
		id--
	}

	f.users[name] = User{Name: name, UID: id, GID: id, Home: home, Comment: comment}

	return nil
}

// idTaken reports whether a user, or a group that outlived its user, has
// the id.
func (f *Fake) idTaken(id int) bool {
	for _, u := range f.users {
		if u.UID == id || u.GID == id {
			return true
		}
	}

	for _, gid := range f.groups {
		if gid == id {
			return true
		}
	}

	return false
}

// DeleteUser removes a user, and the group of its name unless others are in
// it, as userdel does. What the user owns keeps its numbers.
func (f *Fake) DeleteUser(ctx context.Context, name string) error {
	f.m.Lock()
	defer f.m.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not delete user: %s", name)
	}

	u, ok := f.users[name]
	if !ok {
		return errors.Wrap(ErrUserNotFound, "could not delete user: %s", name)
	}

	delete(f.users, name)

	// The user leaves every group it was put into.
	for group, members := range f.members {
		f.members[group] = slices.DeleteFunc(members, func(member string) bool { return member == name })
	}

	if len(f.members[name]) > 0 {
		f.groups[name] = u.GID
	} else {
		delete(f.members, name)
	}

	return nil
}
