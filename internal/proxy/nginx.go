// Package proxy writes the config of the proxy that serves the routes of the
// apps on a machine: nginx, as Debian and Ubuntu package it.
package proxy

import (
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/bale/pkg/errors"
)

// Where bale's part of nginx's config is. nginx.conf reads conf.d/*.conf
// inside http on both distros, and the rest is bale's own directory, which
// the package and the admin leave alone.
const (
	// NginxServerPath holds the server that takes every request on port 80
	// and reads the routes.
	NginxServerPath = "/etc/nginx/conf.d/bale.conf"
	// NginxLoginsPath holds the login in front of the routes.
	NginxLoginsPath = NginxDir + "/htpasswd"
	// NginxDefaultSite is the link of the site the package turns on, which
	// claims the same requests as bale's server.
	NginxDefaultSite = "/etc/nginx/sites-enabled/default"
	// NginxParkedSite is where bale keeps that link while the site is off.
	NginxParkedSite = NginxDir + "/default-site"
	// NginxUser is the user nginx's workers run as, who reads the logins.
	NginxUser = "www-data"

	// NginxDir holds what is bale's alone, and NginxRoutesDir the routes.
	NginxDir       = "/etc/nginx/bale"
	NginxRoutesDir = NginxDir + "/routes"

	// NginxTLSServerPath holds the server that takes every request on port
	// 443, once the machine has a certificate.
	NginxTLSServerPath = "/etc/nginx/conf.d/bale-tls.conf"
	// NginxRedirectDir holds what the server on port 80 reads ahead of its
	// routes, and NginxRedirectPath what sends its requests on to https.
	NginxRedirectDir  = NginxDir + "/redirect"
	NginxRedirectPath = NginxRedirectDir + "/https.conf"
	// ChallengeDir is where the answer to a certificate authority's
	// question goes, which the server on port 80 hands out. It is outside
	// /etc, since it holds nothing but what an apply puts there and takes
	// away again.
	ChallengeDir = "/var/lib/bale/acme-challenge"
)

// challengePath is where a certificate authority asks for the proof that a
// machine answers for a name, as RFC 8555 has it.
const challengePath = "/.well-known/acme-challenge/"

// ChallengeFile is where the answer for a token goes.
func ChallengeFile(token string) string {
	return ChallengeDir + "/" + token
}

// NginxRoutePath is where the route of an instance is.
func NginxRoutePath(instance string) string {
	return NginxRoutesDir + "/" + instance + ".conf"
}

// BaseURL is the path the proxy serves an instance under, which the app is
// told as its base URL.
func BaseURL(instance string) string {
	return "/" + instance
}

const nginxHeader = "# Written by bale, which writes it again on every apply. A change made here is lost.\n"

// NginxServer returns the server that takes every request on port 80 that
// no other server names, and reads the routes into it. A request for no
// route gets a 404.
func NginxServer() string {
	return nginxHeader + `
# An app that talks over a WebSocket asks for an upgrade, and the others get
# a connection that closes.
map $http_upgrade $bale_connection {
    default upgrade;
    ""      close;
}

server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name _;

    # A redirect names no host and no port, so it holds behind a tunnel or
    # another proxy, which nginx knows nothing of.
    absolute_redirect off;

    # A certificate authority asks here for the proof that this machine
    # answers for its name, and bale puts the answer there while it asks
    # for a certificate.
    location ^~ ` + challengePath + ` {
        alias ` + ChallengeDir + `/;
        default_type text/plain;
    }

    # With a certificate, what sends every other request on to https. The
    # directory is there with a certificate alone.
    include ` + NginxRedirectDir + `/*.conf;

    include ` + NginxRoutesDir + `/*.conf;

    location / {
        return 404;
    }
}
`
}

// NginxTLSServer returns the server that takes every request on port 443
// that no other server names, with the routes port 80 has. nginx reads the
// certificate and its key as root, when it starts and at each reload.
//
// The protocols are named here, since the nginx.conf of the older releases
// still allows TLS 1.0.
func NginxTLSServer(certificate, key string) string {
	return nginxHeader + `
server {
    listen 443 ssl default_server;
    listen [::]:443 ssl default_server;
    server_name _;

    ssl_certificate ` + certificate + `;
    ssl_certificate_key ` + key + `;
    ssl_protocols TLSv1.2 TLSv1.3;

    absolute_redirect off;

    include ` + NginxRoutesDir + `/*.conf;

    location / {
        return 404;
    }
}
`
}

// A name of the machine, as a certificate has it: labels of letters, digits
// and dashes with dots between them, and at least two of them. It goes into
// nginx's config and into a path as it is.
var rxpDomain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CheckDomain reports whether a name can be the one a machine has a
// certificate for. A certificate authority gives none for an address, and
// one for *.example.com takes a proof this bale cannot give.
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

// NginxRedirect returns what the server on port 80 reads once the machine
// has a certificate: every request goes on to https under the name the
// certificate is for, but the one a certificate authority asks, which it
// asks on port 80. nginx reads an if of the server ahead of its locations.
//
// The path is tested as nginx makes it out, with each .. taken, and not as
// the request spells it: a path that starts as the authority's and leads
// back out with .. is an app's, and would be served here without https.
func NginxRedirect(domain string) (string, error) {
	if err := CheckDomain(domain); err != nil {
		return "", err
	}

	return nginxHeader + `
if ($uri !~ "^` + regexp.QuoteMeta(challengePath) + `") {
    return 301 https://` + domain + `$request_uri;
}
`, nil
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
	// for an app that answers at the root. nginx then sends the path on as
	// it reads it, decoded, so a %2F in it reaches the app as a slash.
	Strip bool
	// SkipAuth lists the paths under the route that the login is not in
	// front of, such as /api for an API that takes a key of the app's.
	SkipAuth []string
}

var (
	// A name goes into a path, a file name and nginx's config as it is.
	rxpInstance = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	// A path that skips the login goes into nginx's config as it is. Each
	// part starts with a letter or a digit, so none is a . that nginx
	// takes out of a path before it looks for the location.
	rxpSkipAuth = regexp.MustCompile(`^(/[A-Za-z0-9][A-Za-z0-9_.-]*)+$`)
)

// checkSkipAuth reports whether the paths can be ones the login is not in
// front of: each made of whole parts of letters, digits and . _ -, with no
// slash at the end, and listed once.
func checkSkipAuth(paths []string) error {
	for n, path := range paths {
		if !rxpSkipAuth.MatchString(path) {
			return errors.New("skip_auth path '%s' must be a path such as /api, of letters, digits and . _ -, with no slash at its end", path)
		}

		if slices.Contains(paths[:n], path) {
			return errors.New("skip_auth lists '%s' twice", path)
		}
	}

	return nil
}

// The login in front of a route. The app never gets it.
const nginxLogin = `    auth_basic "bale";
    auth_basic_user_file ` + NginxLoginsPath + `;

    # The login is the proxy's, and the app has no use for it.
    proxy_set_header Authorization "";

`

// What a path without the login gets of the Authorization header. nginx
// reads an if with nothing but a set in it before it picks what to send.
const nginxNoLogin = `    # A browser that holds the proxy's login sends it here too, and the app
    # has no use for it. Any other credentials are for the app.
    set $bale_authorization $http_authorization;
    if ($http_authorization ~* "^basic ") {
        set $bale_authorization "";
    }
    proxy_set_header Authorization $bale_authorization;

`

// What every location sends on with the request.
const nginxForward = `    proxy_http_version 1.1;

    # How much an upload may hold is the app's to say.
    client_max_body_size 0;

    proxy_set_header Host $http_host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;

    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $bale_connection;

    # An app that streams events or logs sends them as they come, over a
    # connection that can stay quiet for a long time.
    proxy_buffering off;
    proxy_read_timeout 1h;
}
`

// NginxRoute returns the locations of a route. The app is told its base
// URL, so the request goes on as it came, with its path whole, unless the
// route strips it: a proxy_pass that ends in a path has nginx put that path
// in place of the location's.
//
// A path that skips the login gets two locations of its own: the path
// itself, and what is under it, which nginx picks over the route's for
// being the longer one. One location that ends in a slash would have nginx
// answer the path itself with a redirect to the slash. A route with no
// login has nothing to skip.
func NginxRoute(r Route) (string, error) {
	if !rxpInstance.MatchString(r.Instance) || strings.Contains(r.Instance, "..") {
		return "", errors.New("could not write route: instance name '%s' is not safe in a path", r.Instance)
	}

	if port, err := strconv.Atoi(r.Port); err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != r.Port {
		return "", errors.New("could not write route of %s: '%s' is no port", r.Instance, r.Port)
	}

	if err := checkSkipAuth(r.SkipAuth); err != nil {
		return "", errors.Wrap(err, "could not write route of %s", r.Instance)
	}

	var b strings.Builder

	b.WriteString(nginxHeader)

	login := ""
	if r.BasicAuth {
		login = nginxLogin
	}

	r.location(&b, "", "/", "", login)

	if !r.BasicAuth {
		return b.String(), nil
	}

	for _, path := range r.SkipAuth {
		asked := r.asked(path)

		r.location(&b, "= ", path, asked, nginxNoLogin)
		r.location(&b, "", path+"/", asked, nginxNoLogin)
	}

	return b.String(), nil
}

// asked returns what has a path that skips the login refuse a request that
// was not for it as the client wrote it.
//
// nginx picks a location by the path it has tidied: decoded, with the . and
// .. parts and the doubled slashes taken out. An app that is told its base
// URL gets the path as the client wrote it, so /sonarr/x/..%2fapi/ would
// be picked as the API and could be read by the app as another page, with
// no login in front of it. A dot in the pattern stands for itself.
func (r Route) asked(path string) string {
	return `    # The path is as the client wrote it, and not one that only reads
    # as this one once nginx has tidied it.
    if ($request_uri !~ "^` + regexp.QuoteMeta(BaseURL(r.Instance)+path) + `(/|\?|$)") {
        return 404;
    }

`
}

// location writes the location of one path under the route, with what it
// refuses and what it does about a login. match is how nginx compares the
// path: nothing for all that starts with it, and "= " for the path alone.
func (r Route) location(b *strings.Builder, match, path, refuse, login string) {
	upstream := "http://127.0.0.1:" + r.Port
	if r.Strip {
		upstream += path
	}

	b.WriteString("\nlocation " + match + BaseURL(r.Instance) + path + " {\n")
	b.WriteString(refuse)
	b.WriteString(login)
	b.WriteString("    proxy_pass " + upstream + ";\n")
	b.WriteString(nginxForward)
}

var (
	// A user name goes ahead of the colon in a line of the file.
	rxpLoginUser = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,63}$`)
	// A bcrypt hash, the one form of a password nginx reads on every
	// release without a module.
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

// NginxLogins returns the file nginx checks a login against: one user, with
// the bcrypt hash of the password.
func NginxLogins(user, hash string) (string, error) {
	if err := CheckLoginUser(user); err != nil {
		return "", err
	}

	if !rxpBcrypt.MatchString(hash) {
		return "", errors.New("could not write the proxy's login: the password of %s is no bcrypt hash", user)
	}

	return user + ":" + hash + "\n", nil
}
