package cli

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"os"
	"time"

	"github.com/autobrr/brrito/internal/acme"
	builder "github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/buildinfo"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/images"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"
)

const (
	stateDir = "/var/lib/brrito"
	storeDir = "/opt/brrito/store"
	cacheDir = stateDir + "/cache"
	// A build compiles in one directory, which the next build clears, and
	// leaves a log per build.
	buildDir    = cacheDir + "/build"
	buildLogDir = stateDir + "/builds"
	// The record of the images brrito pulled, which brrito gc goes by.
	imageLedger = stateDir + "/images.json"

	// A download may take as long as it needs. A server that accepts the
	// connection and then says nothing may not.
	downloadHeaderTimeout = 30 * time.Second
	// A URL lint --online asks for answers in this time, or is reported.
	lintTimeout = 30 * time.Second
)

// engineService is what the commands ask of the engine, a method or two
// each.
//
//nolint:interfacebloat // It is the sum of what every command calls.
type engineService interface {
	OnEvent(listener func(engine.Event))

	Plan(ctx context.Context, req engine.Request) (*engine.Plan, error)
	Install(ctx context.Context, req engine.Request) (*engine.Plan, error)
	Repair(ctx context.Context, key state.Key) (*engine.Plan, error)
	Doctor(ctx context.Context, key state.Key) (*engine.Plan, error)
	Renew(ctx context.Context) ([]*engine.Plan, error)
	Export(ctx context.Context, req engine.ExportRequest) (*engine.Export, error)
	Restart(ctx context.Context, key state.Key) error
	Remove(ctx context.Context, key state.Key, purge bool) error
	CheckRemove(key state.Key, gone []state.Key) error
	Secrets(key state.Key) (map[string]string, error)
	GC(ctx context.Context, dryRun bool) (*engine.GC, error)
	Reclaimable(ctx context.Context) (int64, error)

	Find(name string) (state.Key, error)
	Recipe(name string) (*recipe.Recipe, error)
	Recipes() []*recipe.Recipe
	List(ctx context.Context) ([]engine.Status, error)
	Status(ctx context.Context, key state.Key) (*engine.Status, error)
	Logs(ctx context.Context, key state.Key, lines int) (string, error)
}

// app is what the commands share.
type app struct {
	// engine builds the engine when a command first needs it. A command
	// that needs none, such as version, then runs as any user.
	engine func() (engineService, error)
	// desired is brrito.toml. A command that reads it builds the engine
	// first, which checks for root.
	desired desiredRepo
	// sudoUser is who ran brrito through sudo, empty when nobody did.
	sudoUser string
	// environ is the environment brrito runs in, which can give secrets.
	environ []string
	// machine answers what brrito init asks of the machine itself.
	machine machine
	// terminal reports whether a command has a terminal to ask on.
	terminal func(in io.Reader, out io.Writer) bool
	// recipes is the catalog's tree, which brrito recipe reads.
	recipes fs.FS
	// files is what brrito recipe lint reads and writes on disk.
	files recipeFiles
	// client asks upstream for what a lock pins, for lint --online.
	client *http.Client
	// recipeDirs are the recipe directories the hidden --recipe-dir lays
	// over the catalog, for the brrito that brrito recipe test pushes into
	// its machine. Nothing else loads a recipe from outside the binary.
	recipeDirs []string
	// launch starts the throwaway machine of brrito recipe test.
	launch func(ctx context.Context, opts incus.LaunchOptions) (testMachine, error)
	// executable is the path of this brrito, which brrito recipe test
	// pushes into its machine.
	executable func() (string, error)
}

// machine is the host as brrito init uses it: for the owner its form checks,
// and the address it names the apps at.
type machine interface {
	LookupUser(name string) (host.User, error)
	Address(ctx context.Context) (string, error)
}

func newApp() *app {
	local := host.NewLocal()

	a := &app{
		desired:    desired.NewRepo(local, desiredPath, desiredLock),
		sudoUser:   os.Getenv("SUDO_USER"),
		environ:    os.Environ(),
		machine:    local,
		terminal:   isTerminal,
		recipes:    recipes.FS,
		files:      local,
		client:     &http.Client{Timeout: lintTimeout},
		launch:     launchIncus,
		executable: os.Executable,
	}

	// The catalog is the binary's, with what --recipe-dir lays over it once
	// the flags are read.
	a.engine = func() (engineService, error) {
		return newEngine(a.recipes)
	}

	return a
}

// launchIncus launches a machine of brrito recipe test on Incus.
func launchIncus(ctx context.Context, opts incus.LaunchOptions) (testMachine, error) {
	client := incus.NewClient()

	instance, err := client.Launch(ctx, opts)
	if err != nil {
		// incus goes on with a launch it was stopped in, so the caller gets
		// the instance to delete.
		return client.Instance(opts.Name), err
	}

	return instance, nil
}

// newEngine builds the engine for the machine brrito runs on, with the
// recipes of fsys.
func newEngine(fsys fs.FS) (engineService, error) {
	if os.Geteuid() != 0 {
		return nil, errors.Invalid("brrito manages system services and has to run as root, so run it with sudo")
	}

	recipeCatalog, err := catalog.NewCatalog(fsys)
	if err != nil {
		return nil, errors.Wrap(err, "could not load recipes")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // The default transport is an *http.Transport.
	transport.ResponseHeaderTimeout = downloadHeaderTimeout

	local := host.NewLocal()
	artifacts := store.NewStore(local, &http.Client{Transport: transport}, storeDir, cacheDir)

	ledger := images.NewLedger(local, imageLedger)

	// A build pulls its builder image, which is brrito's as an instance's
	// image is.
	compiler := builder.NewBuilder(local, artifacts, buildDir, buildLogDir)
	compiler.SetImages(images.NewPuller(local, ledger))

	e := engine.NewEngine(local, recipeCatalog, state.NewRepo(local, stateDir), artifacts)
	e.SetBuilder(compiler, engine.DefaultPatchesDir)
	e.SetImages(ledger)

	// The timer that renews a certificate runs this brrito, from where it is.
	self, err := os.Executable()
	if err != nil {
		return nil, errors.Wrap(err, "could not find the path of brrito")
	}

	e.SetCertificates(acme.NewClient(local, nil, proxy.ChallengeFile, "brrito/"+buildinfo.Version), self)

	return e, nil
}
