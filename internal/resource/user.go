package resource

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const KindUser = "user"

// madeByBrrito is the comment of a user that brrito made. It is how a purge
// tells such a user from one that was on the machine before, and it holds
// through a remove that keeps the user, which state does not.
const madeByBrrito = "made by brrito"

type users interface {
	LookupUser(name string) (host.User, error)
	CreateSystemUser(ctx context.Context, name, home, comment string) error
	DeleteUser(ctx context.Context, name string) error
}

type userFiles interface {
	Lstat(name string) (host.FileInfo, error)
}

// User is the system user an app with no owner runs as. It has no password
// and no shell to log in with.
//
// A user of that name that is on the machine already is used as it is, as
// long as its home is the one the app keeps its data in. brrito removes only a
// user it made, and only on a purge: what the app wrote stays after a
// remove, and belongs to the user by number.
type User struct {
	Name string `json:"-"`
	// Home is the user's home directory. Another resource creates it.
	Home string `json:"home"`

	// recorded marks a user built from state, which an apply never makes.
	recorded bool
	users    users
	files    userFiles
}

func NewUser(users users, files userFiles, name, home string) *User {
	return &User{Name: name, Home: home, users: users, files: files}
}

// LoadUser builds a user from what state keeps of it.
func LoadUser(users users, files userFiles, id string, attrs jsontext.Value) (*User, error) {
	u := &User{Name: id, recorded: true, users: users, files: files}

	if err := json.Unmarshal(attrs, u); err != nil {
		return nil, errors.Wrap(err, "could not read user from state: %s", id)
	}

	return u, nil
}

func (u *User) Kind() string {
	return KindUser
}

func (u *User) ID() string {
	return u.Name
}

func (u *User) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(u)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode user: %s", u.Name)
	}

	return attrs, nil
}

// find looks the user up, and reports whether it is there.
func (u *User) find() (host.User, bool, error) {
	found, err := u.users.LookupUser(u.Name)
	if errors.Is(err, host.ErrUserNotFound) {
		return host.User{}, false, nil
	}

	if err != nil {
		return host.User{}, false, errors.Wrap(err, "could not check user: %s", u.Name)
	}

	return found, true, nil
}

func (u *User) Diff(_ context.Context) (Change, error) {
	found, ok, err := u.find()
	if err != nil {
		return Change{}, err
	}

	if !ok {
		return Change{Action: ActionCreate}, nil
	}

	// The app finds its data through the home of the user it runs as. brrito
	// moves no user's home, which may be a person's.
	if found.Home != u.Home {
		return Change{}, errors.New("could not use user %s: its home is %s, and the app keeps its data in %s", u.Name, found.Home, u.Home)
	}

	return Change{Action: ActionNone}, nil
}

func (u *User) Apply(ctx context.Context) error {
	if u.recorded {
		return errors.New("could not create user %s: it is one state keeps, and no recipe asks for it", u.Name)
	}

	change, err := u.Diff(ctx)
	if err != nil {
		return err
	}

	if change.Action != ActionCreate {
		return nil
	}

	err = u.users.CreateSystemUser(ctx, u.Name, u.Home, madeByBrrito)

	// A user that was removed leaves its group behind when others were put
	// into it. The new user is not put into that group: whoever is in it
	// would read what the app keeps for the user's group alone, such as
	// the hash of a proxy's login.
	if errors.Is(err, host.ErrGroupExists) {
		return errors.New("could not create user %s: the machine has a group %s and no user of that name, and brrito puts the user into no group that others may be in. See who is in it with `getent group %s`, remove it with `groupdel %s`, and install again", u.Name, u.Name, u.Name, u.Name)
	}

	if err != nil {
		return errors.Wrap(err, "could not create user: %s", u.Name)
	}

	return nil
}

// Stays reports whether Delete leaves the user, which it does unless it is
// a purge of a user that brrito made. A user it cannot look up stays too, and
// Delete says why.
func (u *User) Stays(purge bool) bool {
	if !purge {
		return true
	}

	found, ok, err := u.find()

	return err == nil && ok && found.Comment != madeByBrrito
}

// Delete removes a user that brrito made, on a purge. The unit that ran as
// the user is gone by then, so nothing runs as it.
func (u *User) Delete(ctx context.Context, purge bool) error {
	if !purge {
		return nil
	}

	found, ok, err := u.find()
	if err != nil {
		return err
	}

	if !ok || found.Comment != madeByBrrito {
		return nil
	}

	return u.remove(ctx)
}

func (u *User) remove(ctx context.Context) error {
	if err := u.users.DeleteUser(ctx, u.Name); err != nil && !errors.Is(err, host.ErrUserNotFound) {
		return errors.Wrap(err, "could not remove user: %s", u.Name)
	}

	return nil
}

type userSnapshot struct {
	Exists bool `json:"exists"`
}

func (u *User) Snapshot(_ context.Context) (jsontext.Value, error) {
	_, ok, err := u.find()
	if err != nil {
		return nil, err
	}

	data, err := json.Marshal(userSnapshot{Exists: ok})
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of user: %s", u.Name)
	}

	return data, nil
}

// Restore removes a user that Apply made, unless its home is still there.
// The home outlives a failed apply once the app wrote to it, and what is in
// it belongs to the user by number: another user made later may get another
// number, and could not read it. The user that stays is found by the next
// install, and goes with a purge.
func (u *User) Restore(ctx context.Context, data jsontext.Value) error {
	var snapshot userSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of user: %s", u.Name)
	}

	if snapshot.Exists {
		return nil
	}

	found, ok, err := u.find()
	if err != nil {
		return err
	}

	if !ok || found.Comment != madeByBrrito {
		return nil
	}

	if _, err := u.files.Lstat(u.Home); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not check home of user: %s", u.Name)
	}

	return u.remove(ctx)
}
