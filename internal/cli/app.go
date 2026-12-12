package cli

import (
	"context"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/autobrr/bale/internal/acme"
	"github.com/autobrr/bale/internal/buildinfo"
	"github.com/autobrr/bale/internal/catalog"
	"github.com/autobrr/bale/internal/desired"
	"github.com/autobrr/bale/internal/engine"
	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/internal/proxy"
	"github.com/autobrr/bale/internal/recipe"
	"github.com/autobrr/bale/internal/roots"
	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/internal/store"
	"github.com/autobrr/bale/pkg/errors"
	"github.com/autobrr/bale/recipes"
)

const (
	stateDir = "/var/lib/bale"
	storeDir = "/opt/bale/store"
	cacheDir = stateDir + "/cache"

	// A download may take as long as it needs. A server that accepts the
	// connection and then says nothing may not.
	downloadHeaderTimeout = 30 * time.Second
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
	Remove(ctx context.Context, key state.Key, purge bool) error
	CheckRemove(key state.Key, gone []state.Key) error
	Secrets(key state.Key) (map[string]string, error)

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
	// desired is bale.toml. A command that reads it builds the engine
	// first, which checks for root.
	desired desiredRepo
	// sudoUser is who ran bale through sudo, empty when nobody did.
	sudoUser string
	// environ is the environment bale runs in, which can give secrets.
	environ []string
	// machine answers what bale init asks of the machine itself.
	machine machine
	// terminal reports whether a command has a terminal to ask on.
	terminal func(in io.Reader, out io.Writer) bool
}

// machine is the host as bale init uses it: for the owner its form checks,
// and the address it names the apps at.
type machine interface {
	LookupUser(name string) (host.User, error)
	Address(ctx context.Context) (string, error)
}

func newApp() *app {
	local := host.NewLocal()

	return &app{
		engine:   newEngine,
		desired:  desired.NewRepo(local, desiredPath, desiredLock),
		sudoUser: os.Getenv("SUDO_USER"),
		environ:  os.Environ(),
		machine:  local,
		terminal: isTerminal,
	}
}

// newEngine builds the engine for the machine bale runs on.
func newEngine() (engineService, error) {
	if os.Geteuid() != 0 {
		return nil, errors.Invalid("bale manages system services and has to run as root, so run it with sudo")
	}

	recipeCatalog, err := catalog.NewCatalog(recipes.FS)
	if err != nil {
		return nil, errors.Wrap(err, "could not load recipes")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // The default transport is an *http.Transport.
	transport.ResponseHeaderTimeout = downloadHeaderTimeout

	local := host.NewLocal()

	// An apply can install the CA certificates a download is checked
	// against, which Go would not see for the rest of the run.
	trusted := func(base *http.Transport) http.RoundTripper {
		return roots.NewTransport(base, local, os.Getenv)
	}

	artifacts := store.NewStore(local, &http.Client{Transport: trusted(transport)}, storeDir, cacheDir)

	e := engine.NewEngine(local, recipeCatalog, state.NewRepo(local, stateDir), artifacts)

	// The timer that renews a certificate runs this bale, from where it is.
	self, err := os.Executable()
	if err != nil {
		return nil, errors.Wrap(err, "could not find the path of bale")
	}

	e.SetCertificates(acme.NewClient(local, trusted, proxy.ChallengeFile, "bale/"+buildinfo.Version), self)

	return e, nil
}
