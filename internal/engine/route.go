package engine

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

// What a proxy reads of brrito's is root's, and nothing in it is a secret but
// the logins, which root and the user the proxy runs as alone read.
const (
	proxyDirPerm    resource.Perm = 0o755
	proxyFilePerm   resource.Perm = 0o644
	proxyLoginsPerm resource.Perm = 0o640
)

// proxyProvider is a kind of proxy, as [proxy] type names it. It writes the
// files of brrito's part of the proxy's config and names where each goes, and
// the engine makes resources of them.
type proxyProvider interface {
	// Check is the command that has the proxy read its whole config. It
	// exits with an error, and says why, for a config that would not load.
	// bin is the directory of the programs brrito downloaded for the proxy,
	// which one that comes as a package has no use for.
	Check(bin string) host.Command
	// Refusal picks what is wrong with the config out of what Check
	// printed as it failed.
	Refusal(output string) string
	// User is the user the proxy runs as, whose group reads the logins.
	User() string
	// Dirs are the directories of brrito's part of the config, in the order
	// they are made.
	Dirs() []string
	// Logins is the login in front of the routes: a user, and the bcrypt
	// hash of its password.
	Logins(user, hash string) (proxy.File, error)
	// Server takes the requests on port 80 and reads the routes, and
	// ServerPath is where it goes. A proxy that state records it of serves
	// routes. A proxy that gets its own certificate serves https from it
	// too, for the site it is told of.
	ServerPath() string
	Server(site proxy.Site) (proxy.File, error)
	// RoutePath is where the route of an instance goes, and Route the route.
	RoutePath(instance string) string
	Route(route proxy.Route) (proxy.File, error)
}

// sited is a proxy whose package turns on a site of its own, which claims
// the requests brrito's server takes.
type sited interface {
	// DefaultSite is the link of that site, and where brrito keeps the link
	// while the site is off.
	DefaultSite() (link, parked string)
}

// certified is a proxy that serves https with a certificate brrito gets and
// renews for it. One that is not gets its own.
type certified interface {
	// TLSServer takes the requests on port 443 with a certificate and its
	// key, and Redirect has port 80 send its requests there.
	TLSServer(certificate, key string) proxy.File
	Redirect(domain string) (proxy.File, error)
}

// provider returns the kind of proxy a recipe is. A recipe that parses names
// a kind this brrito knows.
func provider(r *recipe.Recipe) (proxyProvider, error) {
	if r.Proxy == nil {
		return nil, errors.New("recipe %s is no proxy", r.Name)
	}

	switch r.Proxy.Type {
	case recipe.ProxyNginx:
		return proxy.Nginx{}, nil
	case recipe.ProxyCaddy:
		return proxy.Caddy{}, nil
	default:
		return nil, errors.New("recipe %s is a proxy of type '%s', which this brrito does not know", r.Name, r.Proxy.Type)
	}
}

// serving is a proxy of the machine: its kind, the unit it runs as, and how
// it checks its config.
type serving struct {
	proxyProvider

	unit  string
	check resource.ProxyCheck
}

// serving returns the proxy a recipe is, as the machine runs it. A proxy
// is the machine's, so its instance has the recipe's name and no owner.
func (e *Engine) serving(r *recipe.Recipe) (serving, error) {
	p, err := provider(r)
	if err != nil {
		return serving{}, err
	}

	key := state.Key{Name: r.Name}

	unit := unitName(key)
	if r.Service != nil && r.Service.Unit != "" {
		unit = r.Service.Unit
	}

	return serving{
		proxyProvider: p,
		unit:          unit,
		check: resource.ProxyCheck{
			Command: p.Check(filepath.Join(e.link(key), "bin")),
			Refusal: p.Refusal,
		},
	}, nil
}

// proxyCheck returns how the proxy that runs as a unit checks its config,
// for a resource that state records with its unit alone. A unit that no
// proxy of the catalog runs as has no check, and what state records of it
// goes untested.
func (e *Engine) proxyCheck(unit string) resource.ProxyCheck {
	for _, r := range e.recipes.List() {
		if r.Proxy == nil || r.Service == nil {
			continue
		}

		if s, err := e.serving(r); err == nil && s.unit == unit {
			return s.check
		}
	}

	return resource.ProxyCheck{}
}

// checkOneProxy refuses a proxy on a machine that has another. Both take
// ports 80 and 443, and an app has one base URL. An instance the request
// names as leaving does not count, and neither does the instance's own
// earlier apply.
//
// A dry run of several instances names the proxy it planned ahead of this
// one, which counts as if it were installed: the apply would refuse the
// second, so the dry run does too.
func (e *Engine) checkOneProxy(r *recipe.Recipe, key state.Key, recorded *state.Instance, req Request) error {
	if r.Proxy == nil || recorded != nil {
		return nil
	}

	others, err := e.others(key)
	if err != nil {
		return err
	}

	for _, other := range others {
		if other.recipe.Proxy == nil || slices.Contains(req.Leaving, other.key) {
			continue
		}

		return secondProxyError(other.key, r)
	}

	if req.Proxy != "" && req.Proxy != r.Name {
		return secondProxyError(state.Key{Name: req.Proxy}, r)
	}

	return nil
}

// secondProxyError refuses a proxy for the one at key, and says what lets
// it in.
func secondProxyError(key state.Key, r *recipe.Recipe) error {
	return errors.Invalid("%s is the proxy of this machine, and a machine has one: remove %s before %s is installed, and brrito apply then routes the apps through %s", key, key, r.Name, r.Name)
}

// proxyFor returns the recipe of the proxy that serves an instance's route,
// or nil when the machine has none. An app with a route installs either
// way, and gets its route on the apply that finds a proxy.
//
// A proxy the request names as leaving serves nothing. The request can also
// name the proxy as provided, in a dry run that plans one ahead of the
// instance: the catalog then says which it is.
func (e *Engine) proxyFor(key state.Key, req Request) (*recipe.Recipe, error) {
	others, err := e.others(key)
	if err != nil {
		return nil, err
	}

	for _, other := range others {
		if slices.Contains(req.Leaving, other.key) {
			continue
		}

		if other.serves() && other.meets(recipe.CapabilityProxy, key.Owner) {
			return other.recipe, nil
		}
	}

	if !slices.Contains(req.Provided, recipe.CapabilityProxy) {
		return nil, nil //nolint:nilnil // No proxy is an answer: the app runs without a route.
	}

	for _, r := range e.recipes.List() {
		if r.Proxy != nil && (req.Proxy == "" || req.Proxy == r.Name) {
			return r, nil
		}
	}

	return nil, nil //nolint:nilnil // As above.
}

// serves reports whether the instance is a proxy that reads routes. One
// that an earlier brrito installed has its package and no server of brrito's
// until its next apply, and a route written before that is read by nothing.
func (i installed) serves() bool {
	p, err := provider(i.recipe)

	return err == nil && records(i.resources, resource.KindProxyFile, p.ServerPath())
}

// routed reports whether state records a route of the instance in the
// config of a proxy, which takes the route with it when it leaves.
func (i installed) routed(p proxyProvider) bool {
	return i.recipe.Route != nil && records(i.resources, resource.KindProxyFile, p.RoutePath(i.key.Name))
}

func records(resources []state.Resource, kind, id string) bool {
	return slices.ContainsFunc(resources, func(r state.Resource) bool { return r.Kind == kind && r.ID == id })
}

// unroute takes away the routes a proxy serves, ahead of its remove. Each
// app is applied as state holds it, with the proxy named as leaving: it is
// told that it has no base URL, and its route goes while the proxy is still
// there to drop it. Left for later, the apps would answer under a path that
// nothing serves.
//
// A proxy is the machine's, so every route on it is this proxy's. An app
// whose apply was cut off is taken as routed, since state may be ahead of
// what the app runs on.
//
// A hook that fails leaves its apply standing, route gone, so the remove
// goes on. Those come back as hooks, and err is what stopped the remove.
func (e *Engine) unroute(ctx context.Context, key state.Key, recipeName string) (hooks []error, err error) {
	r, err := e.recipes.FindByName(recipeName)
	if err != nil || r.Proxy == nil {
		// A recipe that left the catalog says nothing of what it served.
		return nil, nil //nolint:nilerr // As above.
	}

	leaving, err := provider(r)
	if err != nil {
		return nil, err
	}

	others, err := e.others(key)
	if err != nil {
		return nil, err
	}

	var done []string

	for _, other := range others {
		routed, err := e.routed(other, leaving)
		if err != nil {
			return hooks, err
		}

		if !routed {
			continue
		}

		req, err := e.request(other.key)
		if err != nil {
			return hooks, err
		}

		req.Leaving = []state.Key{key}

		_, err = e.install(ctx, req)

		if _, ok := errors.AsType[*HookError](err); ok {
			hooks = append(hooks, err)
		} else if err != nil {
			return hooks, unrouteError(ctx, err, other.key, done)
		}

		done = append(done, other.key.String())
	}

	return hooks, nil
}

// routed reports whether a proxy that leaves has a route of the instance to
// take away first.
func (e *Engine) routed(other installed, leaving proxyProvider) (bool, error) {
	if other.recipe.Route == nil {
		return false, nil
	}

	if other.routed(leaving) {
		return true, nil
	}

	return e.cutOff(other.key)
}

// unrouteError is an app that kept its route, which keeps the proxy. It
// says what lets the remove through, and that the apps in done lost their
// routes before it.
//
// The request was state's, so what the plan refused is the machine's and
// not the user's.
func unrouteError(ctx context.Context, err error, key state.Key, done []string) error {
	err = errors.Wrap(err, "could not take away the route of instance: %s", key)

	// A canceled remove has nothing wrong with the app.
	if ctx.Err() == nil {
		err = errors.Wrap(err, "repair or remove %s first", key)
	}

	if len(done) > 0 {
		err = errors.Wrap(err, "brrito apply puts back the route of %s", strings.Join(done, " and "))
	}

	return errors.MarkFailed(err)
}

// StartsProxy reports whether the plan gives the machine a proxy that reads
// routes, which it did not have. The apps with a route get theirs at their
// next apply.
func (p *Plan) StartsProxy() bool {
	return p.server != "" && slices.ContainsFunc(p.Steps, func(step Step) bool {
		return step.Kind == resource.KindProxyFile && step.ID == p.server && step.Action == ActionCreate
	})
}

// server is where the server that reads the routes goes, for an instance
// that is a proxy, and empty for any other.
func (i *instance) server() (string, error) {
	if i.recipe.Proxy == nil {
		return "", nil
	}

	p, err := provider(i.recipe)
	if err != nil {
		return "", err
	}

	return p.ServerPath(), nil
}

// resolveRoute sets what an instance whose recipe declares a route gets from
// the proxy: its base URL, and whether the proxy's login is in front of it.
// It returns what the request sets without the setting of the route.
//
// The login is on unless the instance turns it off with basic_auth=false,
// which state keeps with its inputs. A recipe with a route has no input of
// that name.
//
// An app that asks for an HTTP login of its own has none of the proxy's in
// front of it, and so no such setting: a browser sends one login to a site.
func (e *Engine) resolveRoute(i *instance, req Request) (map[string]string, error) {
	if i.recipe.Route == nil {
		return req.Set, nil
	}

	if i.recipe.Route.OwnLogin {
		if _, ok := req.Set[recipe.SetBasicAuth]; ok {
			return nil, errors.Invalid("%s asks for a login of its own, so its route has none of the proxy's, and %s is no setting of it", i.recipe.Name, recipe.SetBasicAuth)
		}

		var err error
		if i.proxy, err = e.proxyFor(i.key, req); err != nil {
			return nil, err
		}

		return req.Set, nil
	}

	i.basicAuth = "true"
	if i.recorded != nil {
		if kept, ok := i.recorded.Inputs[recipe.SetBasicAuth]; ok {
			i.basicAuth = kept
		}
	}

	// A recipe that has come to need the login gets it back.
	if i.recipe.Route.RequireAuth {
		i.basicAuth = "true"
	}

	set := req.Set

	if asked, ok := req.Set[recipe.SetBasicAuth]; ok {
		if asked != "true" && asked != "false" {
			return nil, errors.Invalid("%s is '%s' and has to be true or false", recipe.SetBasicAuth, asked)
		}

		if asked == "false" && i.recipe.Route.RequireAuth {
			return nil, errors.Invalid("recipe %s has no login of its own, so %s cannot be false: its route would be open to anyone who reaches the proxy", i.recipe.Name, recipe.SetBasicAuth)
		}

		i.basicAuth = asked

		set = maps.Clone(req.Set)
		delete(set, recipe.SetBasicAuth)
	}

	var err error
	if i.proxy, err = e.proxyFor(i.key, req); err != nil {
		return nil, err
	}

	return set, nil
}

// setRoute gives the templates of a recipe with a route its base URL, and
// keeps the setting of the route with the inputs, where state has it. No
// template gets the setting.
func (i *instance) setRoute() {
	if i.recipe.Route == nil {
		return
	}

	i.values[recipe.VarBaseURL] = i.baseURL()
	i.values[recipe.VarRoutePath] = i.routePath()

	if !i.recipe.Route.OwnLogin {
		i.inputs[recipe.SetBasicAuth] = i.basicAuth
	}

	if i.recipe.Route.PHP == nil {
		return
	}

	i.values[recipe.VarPHPSocket] = i.phpSocket()
	i.values[recipe.VarProxyUser] = ""

	// A recipe that parses names a kind of proxy this brrito knows.
	if i.proxy != nil {
		if p, err := provider(i.proxy); err == nil {
			i.values[recipe.VarProxyUser] = p.User()
		}
	}
}

// phpSocket is where the PHP-FPM of an instance whose route serves a
// directory listens, in the directory systemd makes for its unit.
func (i *instance) phpSocket() string {
	return filepath.Join(i.runtimeDir(), "php.sock")
}

// runtimeDir is the directory in /run that systemd makes for the unit of an
// instance that has one, named as the unit is.
func (i *instance) runtimeDir() string {
	return "/run/" + strings.TrimSuffix(unitName(i.key), ".service")
}

// resolveLogin picks the inputs of an app of the machine, which only a
// proxy has: the user of the login in front of the routes. The name goes
// into a file the proxy reads a line at a time.
func (e *Engine) resolveLogin(ctx context.Context, i *instance, asked map[string]string) error {
	if len(i.recipe.Inputs) == 0 {
		return nil
	}

	var err error
	if i.inputs, err = e.resolveInputs(ctx, i, asked); err != nil {
		return err
	}

	for name, value := range i.inputs {
		i.values[recipe.VarInput(name)] = value
	}

	if i.recipe.Proxy == nil {
		return nil
	}

	if err := proxy.CheckLoginUser(i.inputs[recipe.ProxyUserInput]); err != nil {
		return errors.MarkInvalid(err)
	}

	return checkTLS(i.inputs)
}

// baseURL is the path the proxy serves the instance under, which the app is
// told. It is empty for an instance no proxy serves.
func (i *instance) baseURL() string {
	if i.proxy == nil {
		return ""
	}

	return proxy.BaseURL(i.key.Name)
}

// routePath is the base URL with a slash after it, where the app's pages
// are. It is empty for an instance no proxy serves.
func (i *instance) routePath() string {
	if i.proxy == nil {
		return ""
	}

	return i.baseURL() + "/"
}

// route is the instance's route in the proxy's config, and nothing for an
// instance no proxy serves. A route that state records and the instance no
// longer gets, as when the proxy was removed, goes as any stale resource.
func (e *Engine) route(i *instance) ([]managed, error) {
	if i.proxy == nil {
		return nil, nil
	}

	serving, err := e.serving(i.proxy)
	if err != nil {
		return nil, err
	}

	route := proxy.Route{
		Instance:  i.key.Name,
		BasicAuth: i.basicAuth == "true",
		Strip:     i.recipe.Route.Strip,
		SkipAuth:  i.recipe.Route.SkipAuth,
	}

	if php := i.recipe.Route.PHP; php != nil {
		root, err := recipe.Render(php.Root, i.values)
		if err != nil {
			return nil, errors.Wrap(err, "could not render route.php root of recipe: %s", i.recipe.Name)
		}

		route.PHP = &proxy.PHP{Root: root, Socket: i.phpSocket(), Deny: php.Deny}
	} else if route.Port, err = recipe.Render(i.recipe.Route.Port, i.values); err != nil {
		return nil, errors.Wrap(err, "could not render route port of recipe: %s", i.recipe.Name)
	}

	file, err := serving.Route(route)
	if err != nil {
		return nil, errors.Wrap(err, "could not route instance: %s", i.key)
	}

	return []managed{e.proxyFile(serving, file, proxyFilePerm, resource.Owner{})}, nil
}

// proxyFile makes a resource of a file of a proxy's config. The proxy checks
// its config after each write, as its kind has it do, and reloads.
func (e *Engine) proxyFile(p serving, file proxy.File, perm resource.Perm, owner resource.Owner) *resource.ProxyFile {
	return resource.NewProxyFile(e.host, e.host, p.check, p.unit, file.Path, []byte(file.Content), perm, owner)
}

// site is what the proxy is told of the machine it serves: the name it is
// reached by, and what goes with a certificate for it. A proxy whose
// recipe has no domain serves plain http.
func (i *instance) site() proxy.Site {
	return proxy.Site{
		Domain:    i.inputs[recipe.ProxyDomainInput],
		Email:     i.inputs[recipe.ProxyEmailInput],
		Authority: i.inputs[recipe.ProxyServerInput],
		Redirect:  i.inputs[recipe.ProxyRedirectInput] == "true",
	}
}

// proxyConfig builds what a proxy has beside its program: the directories
// of brrito's part of the config, the package's default site turned off, the
// login, and the server that reads the routes. The site goes before the
// server, since nginx takes one default server and refuses a second. An app
// that is no proxy has none of it.
func (e *Engine) proxyConfig(i *instance) ([]managed, error) {
	if i.recipe.Proxy == nil {
		return nil, nil
	}

	p, err := e.serving(i.recipe)
	if err != nil {
		return nil, err
	}

	logins, err := e.proxyLogins(i, p)
	if err != nil {
		return nil, err
	}

	server, err := p.Server(i.site())
	if err != nil {
		return nil, errors.MarkInvalid(errors.Wrap(err, "could not plan instance: %s", i.key))
	}

	root := resource.Owner{}

	var config []managed

	for _, dir := range p.Dirs() {
		config = append(config, resource.NewDir(e.host, dir, proxyDirPerm, root))
	}

	if packaged, ok := p.proxyProvider.(sited); ok {
		link, parked := packaged.DefaultSite()

		site, err := e.disabledSite(i, p, link, parked)
		if err != nil {
			return nil, err
		}

		config = append(config, site)
	}

	return append(config, logins, e.proxyFile(p, server, proxyFilePerm, root)), nil
}

// proxyLogins builds the login in front of the routes, which is for the
// proxy to read and for no one else: the file is root's, and the group of
// the user the proxy runs as reads it.
//
// The user of a proxy that comes as a package is on the machine before the
// package is. One that brrito makes for the proxy is not there when a first
// install is planned, so the file finds its group as it is written.
func (e *Engine) proxyLogins(i *instance, p serving) (*resource.ProxyFile, error) {
	logins, err := p.Logins(i.inputs[recipe.ProxyUserInput], i.secrets[recipe.ProxyPasswordSecret].Rendered())
	if err != nil {
		return nil, errors.Wrap(err, "could not plan instance: %s", i.key)
	}

	if i.recipe.User != nil {
		file := e.proxyFile(p, logins, proxyLoginsPerm, resource.Owner{})
		file.File.OwnedLater(func() (resource.Owner, error) {
			reader, err := e.host.LookupUser(p.User())

			return resource.Owner{GID: reader.GID}, err //nolint:wrapcheck // The file says whose owner it could not find.
		})

		return file, nil
	}

	reader, err := e.host.LookupUser(p.User())
	if err != nil {
		return nil, errors.Wrap(err, "could not find the user %s runs as: %s", i.recipe.Proxy.Type, p.User())
	}

	return e.proxyFile(p, logins, proxyLoginsPerm, resource.Owner{GID: reader.GID}), nil
}

// disabledSite turns off the package's default site, whose link is at link
// and is kept at parked meanwhile. State keeps where it is kept, which a
// remove puts back from.
func (e *Engine) disabledSite(i *instance, p serving, link, parked string) (managed, error) {
	if i.recorded != nil {
		for _, r := range i.recorded.Resources {
			if r.Kind != resource.KindDisabledSite || r.ID != link {
				continue
			}

			// The site is this proxy's, whatever unit state has for it.
			site, err := resource.LoadDisabledSite(e.host, e.host, func(string) resource.ProxyCheck { return p.check }, r.ID, r.Attrs)
			if err != nil {
				return nil, errors.Wrap(err, "could not read state")
			}

			site.Unit = p.unit

			return site, nil
		}
	}

	return resource.NewDisabledSite(e.host, e.host, p.check, p.unit, link, parked), nil
}
