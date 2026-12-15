package cli

import (
	"context"
	"io/fs"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	desiredPath = "/etc/brrito/brrito.toml"
	desiredLock = stateDir + "/desired.lock"
)

// desiredRepo is what the commands ask of the file that lists the instances
// a machine should have.
type desiredRepo interface {
	Path() string
	Lock() (func() error, error)
	Read() (*desired.File, error)
	ReadFrom(path string) (*desired.File, error)
	Write(f *desired.File) error
}

// lockDesired takes the lock on the file, which a command holds from reading
// it until its apply ends. A dry run writes nothing, so it takes none, and
// leaves a machine brrito never ran on as it was.
func (a *app) lockDesired(dryRun bool) (func(), error) {
	if dryRun {
		return func() {}, nil
	}

	unlock, err := a.desired.Lock()
	if err != nil {
		return nil, err
	}

	// The kernel drops the lock with the process, so a failed unlock costs
	// nothing.
	return func() { _ = unlock() }, nil
}

// desiredFile returns the file, or when there is none yet the one state
// makes. made says the file came from state and is not on disk.
func (a *app) desiredFile(ctx context.Context, e engineService) (*desired.File, bool, error) {
	f, err := a.desired.Read()
	if err == nil {
		return f, false, checkRecipes(e, f, a.desired.Path())
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return nil, false, err
	}

	statuses, err := e.List(ctx)
	if err != nil {
		return nil, false, err
	}

	instances := make([]state.Instance, 0, len(statuses))
	recipes := make(map[string]*recipe.Recipe, len(statuses))

	for _, status := range statuses {
		instances = append(instances, status.Instance)

		// A recipe this brrito no longer ships leaves the entry all it has.
		if r, err := e.Recipe(status.Instance.Recipe); err == nil {
			recipes[r.Name] = r
		}
	}

	return desired.FromState(instances, recipes), true, nil
}

// checkRecipes refuses a file with an entry its recipe cannot have, such as
// one that lacks an owner, or names one for an app that is installed once for
// the machine. path is what the error calls the file.
func checkRecipes(e engineService, f *desired.File, path string) error {
	if err := f.CheckRecipes(e.Recipe); err != nil {
		return errors.Wrap(err, "invalid %s", path)
	}

	return nil
}

// request is what the engine gets for an entry. The file holds no secret, so
// those come from the command.
func request(entry desired.Instance, secrets, secretEnv map[string]string) engine.Request {
	return engine.Request{
		Recipe:    entry.Recipe,
		Owner:     entry.Owner,
		Name:      entry.Key().Name,
		Source:    entry.Source,
		Version:   entry.Version,
		Set:       entry.Set,
		URL:       entry.URL,
		SHA256:    entry.SHA256,
		Secrets:   secrets,
		SecretEnv: secretEnv,
	}
}

// asked is the entry the flags of brrito install stand for.
func asked(req engine.Request) desired.Instance {
	return desired.Instance{
		Recipe:  req.Recipe,
		Owner:   req.Owner,
		Name:    req.Name,
		Source:  req.Source,
		Version: req.Version,
		URL:     req.URL,
		SHA256:  req.SHA256,
		Set:     req.Set,
	}
}

// restoreDesired puts the file back after a command that failed and left
// the instance as it found it: an install that rolled back, which is any
// error but an *engine.HookError, or a remove that comes back as an
// *engine.UntouchedError.
func (a *app) restoreDesired(err error, before *desired.File) error {
	if restoreErr := a.desired.Write(before); restoreErr != nil {
		return errors.Join(err, errors.Wrap(restoreErr, "could not put back %s", a.desired.Path()))
	}

	return err
}
