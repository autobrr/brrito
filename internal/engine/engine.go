// Package engine turns what a user asks for into what a machine holds. It
// resolves a recipe and its inputs into an instance, builds the resources
// the instance needs, and compares them with the machine. The result is a
// plan: every resource, and what has to happen to it.
//
// An apply takes the steps of a plan in order and then waits for the app to
// answer. It keeps a journal of what each step found, and when a step fails
// or the app never answers it puts all of that back.
package engine

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"io/fs"
	"runtime"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
)

// machine is the host as the engine uses it. The engine hands it to every
// resource kind, so it lists what they all need next to the engine's own
// four calls.
//
//nolint:interfacebloat // It is the sum of what the resource kinds call.
type machine interface {
	LookupUser(name string) (host.User, error)
	CreateSystemUser(ctx context.Context, name, home, comment string) error
	DeleteUser(ctx context.Context, name string) error
	PortFree(ctx context.Context, port int) (bool, error)
	HTTPStatus(ctx context.Context, url string) (int, error)
	DialSocket(ctx context.Context, name string) error
	Run(ctx context.Context, cmd host.Command) (host.Result, error)

	Stat(name string) (host.FileInfo, error)
	Lstat(name string) (host.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	Open(name string) (io.ReadCloser, error)
	OpenRegular(name string) (io.ReadCloser, host.FileInfo, error)
	ReadDir(name string) ([]string, error)
	Sync(name string) error
	WriteFile(name string, data []byte, perm fs.FileMode) error
	CreateFile(name string, r io.Reader, perm fs.FileMode) error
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
	ReloadUnit(ctx context.Context, name string) error
	ResetFailedUnit(ctx context.Context, name string) error

	ImageExists(ctx context.Context, reference string) (bool, error)
	PullImage(ctx context.Context, reference string) error
	ImageSize(ctx context.Context, reference string) (int64, error)
	ImageTags(ctx context.Context, reference string) ([]string, error)
	ImageInUse(ctx context.Context, reference string) (bool, error)
	RemoveImage(ctx context.Context, reference string) (bool, error)
	QuadletCheck(ctx context.Context, name string, content []byte) (string, error)
	QuadletErrors(ctx context.Context) ([]string, error)
	Packages(ctx context.Context, names []string) ([]host.Package, error)
	UpdatePackageLists(ctx context.Context) error
	InstallPackages(ctx context.Context, names []string) error
	MarkPackagesAuto(ctx context.Context, names []string) error
}

type recipeFinder interface {
	FindByName(name string) (*recipe.Recipe, error)
	List() []*recipe.Recipe
}

type stateRepo interface {
	InstanceDir(key state.Key) string
	SecretsPath(key state.Key) string
	FindByKey(key state.Key) (*state.Instance, error)
	List() ([]state.Key, error)
	Dirs() ([]state.Key, error)

	Lock() (func() error, error)
	Store(instance *state.Instance) error
	Delete(key state.Key) error
}

type artifactStore interface {
	Dir(a store.Artifact) string
	Add(ctx context.Context, a store.Artifact) (string, error)
	Sweep(ctx context.Context, keep func(dir string) bool, dryRun bool) (store.Sweep, error)
	OnRetry(listener func(store.Retry))
}

// managed is what the engine asks of a resource, whatever its kind.
type managed interface {
	Kind() string
	ID() string
	Attrs() (jsontext.Value, error)
	Diff(ctx context.Context) (resource.Change, error)
	Apply(ctx context.Context) error
	Stays(purge bool) bool
	Delete(ctx context.Context, purge bool) error
	Snapshot(ctx context.Context) (jsontext.Value, error)
	Restore(ctx context.Context, snapshot jsontext.Value) error
}

type Engine struct {
	host    machine
	recipes recipeFinder
	state   stateRepo
	store   artifactStore
	// arch picks the artifact. brrito runs on the machine it installs on, so
	// it is the architecture brrito itself was built for.
	arch string
	// healthTimeout is how long an app gets to answer after its unit started
	// when its recipe names no timeout, and healthInterval the time between
	// two checks.
	healthTimeout  time.Duration
	healthInterval time.Duration
	listener       func(Event)
	// issuer asks a certificate authority for a proxy's certificate, and
	// brrito is the path of the program the renewal timer runs. A proxy with
	// a domain needs both.
	issuer certificateIssuer
	brrito string
	// builder compiles an instance from a build, and patchesDir holds a
	// directory of the user's patches per instance.
	builder    compiler
	patchesDir string
	// pulls fetches an instance's image, and ledger is the record of what
	// brrito pulled, for an engine that keeps one.
	pulls  pulls
	ledger imageLedger
}

func NewEngine(h machine, catalog recipeFinder, repo stateRepo, artifacts artifactStore) *Engine {
	e := &Engine{
		host:    h,
		recipes: catalog,
		state:   repo,
		store:   artifacts,
		pulls:   h,
		arch:    runtime.GOARCH,

		patchesDir:     DefaultPatchesDir,
		healthTimeout:  defaultHealthTimeout,
		healthInterval: defaultHealthInterval,
		listener:       func(Event) {},
	}

	// The store downloads for the builder too, so a build's sources are
	// reported here as well.
	artifacts.OnRetry(func(r store.Retry) {
		e.listener(Event{Type: EventRetry, URL: r.URL, Attempt: r.Attempt, Delay: r.Delay, Err: r.Err})
	})

	return e
}

// SetHealthInterval sets the time between two checks of an app the engine
// started. An app counts as up once a second check finds the same run of its
// unit, so an apply of an app with a health check waits at least this long.
// Tests shorten it.
func (e *Engine) SetHealthInterval(interval time.Duration) {
	e.healthInterval = interval
}
