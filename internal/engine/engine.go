// Package engine turns what a user asks for into what a machine holds. It
// resolves a recipe and its inputs into an instance, builds the resources
// the instance needs, and compares them with the machine. The result is a
// plan: every resource, and what has to happen to it.
package engine

import (
	"context"
	"io/fs"
	"runtime"

	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/internal/recipe"
	"github.com/autobrr/bale/internal/resource"
	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/internal/store"
)

// machine is the host as the engine uses it. The engine hands it to every
// resource kind, so it lists what they all need next to the engine's own
// two calls.
//
//nolint:interfacebloat // It is the sum of what four resource kinds call.
type machine interface {
	LookupUser(name string) (host.User, error)
	PortFree(ctx context.Context, port int) (bool, error)

	Stat(name string) (host.FileInfo, error)
	Lstat(name string) (host.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Chmod(name string, perm fs.FileMode) error
	Chown(name string, uid, gid int) error
	Remove(name string) error
	RemoveAll(name string) error
	Rename(oldname, newname string) error
	Symlink(target, name string) error
	Readlink(name string) (string, error)

	UnitState(ctx context.Context, name string) (host.UnitState, error)
	ReloadUnits(ctx context.Context) error
	EnableUnit(ctx context.Context, name string) error
	DisableUnit(ctx context.Context, name string) error
	StartUnit(ctx context.Context, name string) error
	StopUnit(ctx context.Context, name string) error
	RestartUnit(ctx context.Context, name string) error
	ResetFailedUnit(ctx context.Context, name string) error
}

type recipeFinder interface {
	FindByName(name string) (*recipe.Recipe, error)
}

type stateRepo interface {
	InstanceDir(key state.Key) string
	FindByKey(key state.Key) (*state.Instance, error)
	List() ([]state.Key, error)
}

type artifactStore interface {
	Dir(a store.Artifact) string
	Add(ctx context.Context, a store.Artifact) (string, error)
}

// managed is what the engine asks of a resource, whatever its kind.
type managed interface {
	Kind() string
	ID() string
	Diff(ctx context.Context) (resource.Change, error)
}

type Engine struct {
	host    machine
	recipes recipeFinder
	state   stateRepo
	store   artifactStore
	// arch picks the artifact. bale runs on the machine it installs on, so
	// it is the architecture bale itself was built for.
	arch string
}

func NewEngine(h machine, catalog recipeFinder, repo stateRepo, artifacts artifactStore) *Engine {
	return &Engine{
		host:    h,
		recipes: catalog,
		state:   repo,
		store:   artifacts,
		arch:    runtime.GOARCH,
	}
}
