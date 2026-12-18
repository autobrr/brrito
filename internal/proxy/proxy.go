// Package proxy writes the config of the proxy that serves the routes of the
// apps on a machine. Each kind of proxy is a provider: it writes the server
// that reads the routes, a route, the logins, and what serves https, names
// where each of them goes, and gives the command that checks its config.
//
// What a user gives a proxy is checked here, the same for every kind.
package proxy

import (
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// File is one file of a proxy's config: where it goes and what it holds.
type File struct {
	Path    string
	Content string
}

// Site is what a proxy is told of the machine it serves, for the server
// that reads the routes.
type Site struct {
	// Domain is the name the machine is reached by, and empty for a
	// machine that serves plain http.
	Domain string
	// Email is the address a certificate authority may write to, and
	// Authority the ACME directory URL of the one that is asked.
	Email     string
	Authority string
	// Redirect has port 80 send its requests on to https.
	Redirect bool
}

// BaseURL is the path the proxy serves an instance under, which the app is
// told as its base URL.
func BaseURL(instance string) string {
	return "/" + instance
}

// A name of the machine, as a certificate has it: labels of letters, digits
// and dashes with dots between them, and at least two of them. It goes into
// the proxy's config and into a path as it is.
var rxpDomain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CheckDomain reports whether a name can be the one a machine has a
// certificate for. A certificate authority gives none for an address, and
// one for *.example.com takes a proof this brrito cannot give.
func CheckDomain(domain string) error {
	if len(domain) > 253 || !rxpDomain.MatchString(domain) {
		return errors.New("invalid domain '%s': must be a name such as box.example.com, in lower case, and no address", domain)
	}

	return nil
}

// CheckEmail reports whether an address can be the one a certificate
// authority writes to: the address alone, with no name around it.
func CheckEmail(email string) error {
	if parsed, err := mail.ParseAddress(email); err != nil || parsed.Address != email {
		return errors.New("invalid email '%s': must be an address such as me@example.com", email)
	}

	return nil
}

// Route is one instance as the proxy serves it.
type Route struct {
	// Instance names the instance, which is served under /<instance>/.
	Instance string
	// Port is the app's port on loopback.
	Port string
	// BasicAuth puts the proxy's login in front of the route.
	BasicAuth bool
	// Strip takes /<instance> off the path before the app gets the request,
	// for an app that answers at the root.
	Strip bool
	// SkipAuth lists the paths under the route that the login is not in
	// front of, such as /api for an API that takes a key of the app's.
	SkipAuth []string
	// PHP has the proxy serve a directory itself, in place of handing
	// every request to the app. The route then has no port.
	PHP *PHP
}

// PHP is a directory the proxy serves for a route: its files as they are,
// and each .php file among them through PHP-FPM.
//
// PHP-FPM listens on a Unix socket, which the app opens to its owner and
// the proxy's user alone. FastCGI has no login, and whoever reaches PHP-FPM
// names the file it runs, so a port on loopback would let every user of the
// machine run a script as the owner.
//
// Every kind of proxy holds to the same rules, whatever PHP-FPM is set to.
// A script runs when the path names a file in the directory that ends in
// .php, and it is that file: nothing after its name is path info, and a
// path that names no file is a 404. So a file a user uploaded under another
// name is never run through a path that only ends in .php, which is what
// PHP's cgi.fix_pathinfo would otherwise allow. A path with a part that
// starts with a dot is a 404.
type PHP struct {
	// Root is the directory, as a whole path.
	Root string
	// Socket is the Unix socket PHP-FPM listens on, as a whole path.
	Socket string
	// Deny lists the paths under the route that answer 404 for everyone,
	// with what is under them.
	Deny []string
}

var (
	// A name goes into a path, a file name and the proxy's config as it
	// is.
	rxpInstance = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	// A path that skips the login goes into the proxy's config as it is.
	// Each part starts with a letter or a digit, so none is a . that a
	// proxy takes out of a path before it looks for what serves it.
	rxpSkipAuth = regexp.MustCompile(`^(/[A-Za-z0-9][A-Za-z0-9_.-]*)+$`)
	// The directory of a PHP route goes into the proxy's config as it is,
	// so it is a whole path of characters that mean nothing there. A home
	// has parts that start with a dot, such as .config.
	rxpRoot = regexp.MustCompile(`^(/[A-Za-z0-9._@+-]+)+$`)
)

// checkPaths reports whether the paths can go into a proxy's config as
// paths under a route: each made of whole parts of letters, digits and
// . _ -, with no slash at the end, and listed once.
func checkPaths(what string, paths []string) error {
	for n, path := range paths {
		if !rxpSkipAuth.MatchString(path) {
			return errors.New("%s path '%s' must be a path such as /api, of letters, digits and . _ -, with no slash at its end", what, path)
		}

		if slices.Contains(paths[:n], path) {
			return errors.New("%s lists '%s' twice", what, path)
		}
	}

	return nil
}

// check reports whether the directory and the paths it denies can go into a
// proxy's config.
func (p *PHP) check() error {
	if !rxpRoot.MatchString(p.Root) || slices.ContainsFunc(strings.Split(p.Root, "/"), func(part string) bool { return part == "." || part == ".." }) {
		return errors.New("directory '%s' must be a whole path of letters, digits and . _ @ + -, with no . or .. part", p.Root)
	}

	if !rxpRoot.MatchString(p.Socket) || strings.Contains(p.Socket, "..") {
		return errors.New("socket '%s' must be a whole path of letters, digits and . _ @ + -, with no .. in it", p.Socket)
	}

	return checkPaths("deny", p.Deny)
}

// check reports whether the route can go into a proxy's config: its name
// into a path and a file name, its port after the address of the app, and
// its paths without the login as they are written.
func (r Route) check() error {
	if !rxpInstance.MatchString(r.Instance) || strings.Contains(r.Instance, "..") {
		return errors.New("could not write route: instance name '%s' is not safe in a path", r.Instance)
	}

	if err := checkPaths("skip_auth", r.SkipAuth); err != nil {
		return errors.Wrap(err, "could not write route of %s", r.Instance)
	}

	if r.PHP == nil {
		if port, err := strconv.Atoi(r.Port); err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != r.Port {
			return errors.New("could not write route of %s: '%s' is no port", r.Instance, r.Port)
		}

		return nil
	}

	return r.checkPHP()
}

// checkPHP reports whether a route that serves a directory can go into a
// proxy's config.
func (r Route) checkPHP() error {
	if r.Port != "" {
		return errors.New("could not write route of %s: a route that serves a directory has a socket and no port", r.Instance)
	}

	if r.Strip {
		return errors.New("could not write route of %s: a route that serves a directory strips nothing", r.Instance)
	}

	if err := r.PHP.check(); err != nil {
		return errors.Wrap(err, "could not write route of %s", r.Instance)
	}

	// A proxy picks the longest path, so a path without the login inside
	// one that is denied would be served. One that names a script in
	// another case than .php would be sent as it is, source and all.
	for _, skip := range r.SkipAuth {
		if strings.HasSuffix(strings.ToLower(skip), ".php") && !strings.HasSuffix(skip, ".php") {
			return errors.New("could not write route of %s: skip_auth path '%s' names a script, whose name ends in .php in lower case", r.Instance, skip)
		}

		for _, deny := range r.PHP.Deny {
			if skip == deny || strings.HasPrefix(skip, deny+"/") {
				return errors.New("could not write route of %s: skip_auth path '%s' is under '%s', which is denied", r.Instance, skip, deny)
			}
		}
	}

	return nil
}

var (
	// A user name goes ahead of the colon in a line of the file.
	rxpLoginUser = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,63}$`)
	// A bcrypt hash, the one form of a password every proxy reads.
	rxpBcrypt = regexp.MustCompile(`^\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}$`)
)

// CheckLoginUser reports whether a name can be the user of the proxy's
// login.
func CheckLoginUser(user string) error {
	if !rxpLoginUser.MatchString(user) {
		return errors.New("invalid user '%s' for the proxy's login: must be 1 to 64 letters, digits and . _ @ -, and start with a letter or digit", user)
	}

	return nil
}

// checkLogin reports whether a user and the hash of its password can be the
// proxy's login.
func checkLogin(user, hash string) error {
	if err := CheckLoginUser(user); err != nil {
		return err
	}

	if !rxpBcrypt.MatchString(hash) {
		return errors.New("could not write the proxy's login: the password of %s is no bcrypt hash", user)
	}

	return nil
}
