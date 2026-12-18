package proxy

import (
	"regexp"
	"strings"

	"github.com/autobrr/brrito/internal/host"
)

// Nginx is nginx as Debian and Ubuntu package it. brrito gets its certificate
// for it, and has it serve https from a server of its own.
type Nginx struct{}

// Where brrito's part of nginx's config is. nginx.conf reads conf.d/*.conf
// inside http on both distros, and the rest is brrito's own directory, which
// the package and the admin leave alone.
const (
	// nginxServerPath holds the server that takes every request on port 80
	// and reads the routes.
	nginxServerPath = "/etc/nginx/conf.d/brrito.conf"
	// nginxLoginsPath holds the login in front of the routes.
	nginxLoginsPath = nginxDir + "/htpasswd"
	// nginxDefaultSite is the link of the site the package turns on, which
	// claims the same requests as brrito's server.
	nginxDefaultSite = "/etc/nginx/sites-enabled/default"
	// nginxParkedSite is where brrito keeps that link while the site is off.
	nginxParkedSite = nginxDir + "/default-site"
	// nginxUser is the user nginx's workers run as, who reads the logins.
	nginxUser = "www-data"

	// nginxDir holds what is brrito's alone, and nginxRoutesDir the routes.
	nginxDir       = "/etc/nginx/brrito"
	nginxRoutesDir = nginxDir + "/routes"

	// nginxTLSServerPath holds the server that takes every request on port
	// 443, once the machine has a certificate.
	nginxTLSServerPath = "/etc/nginx/conf.d/brrito-tls.conf"
	// nginxRedirectDir holds what the server on port 80 reads ahead of its
	// routes, and nginxRedirectPath what sends its requests on to https.
	nginxRedirectDir  = nginxDir + "/redirect"
	nginxRedirectPath = nginxRedirectDir + "/https.conf"
)

// Check has nginx read its whole config and say what is wrong with it, and
// nothing when it is fine. The path is where Debian and Ubuntu put nginx:
// brrito may run with a PATH that leaves /usr/sbin out.
func (Nginx) Check(_ string) host.Command {
	return host.Command{Name: "/usr/sbin/nginx", Args: []string{"-t", "-q"}}
}

// Refusal is what nginx printed when it refused its config: with -q it
// prints what is wrong, and nothing else.
func (Nginx) Refusal(output string) string {
	return strings.TrimSpace(output)
}

// ServerPath is where the server that reads the routes is.
func (Nginx) ServerPath() string {
	return nginxServerPath
}

// User is the user nginx's workers run as, who reads the logins.
func (Nginx) User() string {
	return nginxUser
}

// Dirs are the directories that hold brrito's part of the config, in the
// order they are made.
func (Nginx) Dirs() []string {
	return []string{nginxDir, nginxRoutesDir}
}

// DefaultSite is the link of the site the package turns on, which brrito's
// server takes the place of, and where brrito keeps the link meanwhile.
func (Nginx) DefaultSite() (link, parked string) {
	return nginxDefaultSite, nginxParkedSite
}

// RoutePath is where the route of an instance is.
func (Nginx) RoutePath(instance string) string {
	return nginxRoutesDir + "/" + instance + ".conf"
}

const nginxHeader = "# Written by brrito, which writes it again on every apply. A change made here is lost.\n"

// Server returns the server that takes every request on port 80 that no
// other server names, and reads the routes into it. A request for no route
// gets a 404.
//
// It is the same for every site: with a domain, a server of its own takes
// port 443, once brrito has the certificate it serves with.
func (Nginx) Server(_ Site) (File, error) {
	return File{Path: nginxServerPath, Content: nginxHeader + `
# An app that talks over a WebSocket asks for an upgrade, and the others get
# a connection that closes.
map $http_upgrade $brrito_connection {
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
    # answers for its name, and brrito puts the answer there while it asks
    # for a certificate.
    location ^~ ` + challengePath + ` {
        alias ` + ChallengeDir + `/;
        default_type text/plain;
    }

    # With a certificate, what sends every other request on to https. The
    # directory is there with a certificate alone.
    include ` + nginxRedirectDir + `/*.conf;

    include ` + nginxRoutesDir + `/*.conf;

    location / {
        return 404;
    }
}
`}, nil
}

// TLSServer returns the server that takes every request on port 443
// that no other server names, with the routes port 80 has. nginx reads the
// certificate and its key as root, when it starts and at each reload.
//
// The protocols are named here, since the nginx.conf of the older releases
// still allows TLS 1.0.
func (Nginx) TLSServer(certificate, key string) File {
	return File{Path: nginxTLSServerPath, Content: nginxHeader + `
server {
    listen 443 ssl default_server;
    listen [::]:443 ssl default_server;
    server_name _;

    ssl_certificate ` + certificate + `;
    ssl_certificate_key ` + key + `;
    ssl_protocols TLSv1.2 TLSv1.3;

    absolute_redirect off;

    include ` + nginxRoutesDir + `/*.conf;

    location / {
        return 404;
    }
}
`}
}

// Redirect returns what the server on port 80 reads once the machine
// has a certificate: every request goes on to https under the name the
// certificate is for, but the one a certificate authority asks, which it
// asks on port 80. nginx reads an if of the server ahead of its locations.
//
// The path is tested as nginx makes it out, with each .. taken, and not as
// the request spells it: a path that starts as the authority's and leads
// back out with .. is an app's, and would be served here without https.
func (Nginx) Redirect(domain string) (File, error) {
	if err := CheckDomain(domain); err != nil {
		return File{}, err
	}

	return File{Path: nginxRedirectPath, Content: nginxHeader + `
if ($uri !~ "^` + regexp.QuoteMeta(challengePath) + `") {
    return 301 https://` + domain + `$request_uri;
}
`}, nil
}

// The login in front of a route. The app never gets it.
const nginxLogin = `    auth_basic "brrito";
    auth_basic_user_file ` + nginxLoginsPath + `;

    # The login is the proxy's, and the app has no use for it.
    proxy_set_header Authorization "";

`

// What a path without the login gets of the Authorization header. nginx
// reads an if with nothing but a set in it before it picks what to send.
const nginxNoLogin = `    # A browser that holds the proxy's login sends it here too, and the app
    # has no use for it. Any other credentials are for the app.
    set $brrito_authorization $http_authorization;
    if ($http_authorization ~* "^basic ") {
        set $brrito_authorization "";
    }
    proxy_set_header Authorization $brrito_authorization;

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
    proxy_set_header Connection $brrito_connection;

    # An app that streams events or logs sends them as they come, over a
    # connection that can stay quiet for a long time.
    proxy_buffering off;
    proxy_read_timeout 1h;
}
`

// Route returns the locations of a route. The app is told its base
// URL, so the request goes on as it came, with its path whole, unless the
// route strips it: a proxy_pass that ends in a path has nginx put that path
// in place of the location's. nginx then sends the path on as it reads it,
// decoded, so a %2F in it reaches the app as a slash.
//
// A path that skips the login gets two locations of its own: the path
// itself, and what is under it, which nginx picks over the route's for
// being the longer one. One location that ends in a slash would have nginx
// answer the path itself with a redirect to the slash. A route with no
// login has nothing to skip.
func (n Nginx) Route(r Route) (File, error) {
	if err := r.check(); err != nil {
		return File{}, err
	}

	if r.PHP != nil {
		return File{Path: n.RoutePath(r.Instance), Content: r.nginxPHP()}, nil
	}

	var b strings.Builder

	b.WriteString(nginxHeader)

	login := ""
	if r.BasicAuth {
		login = nginxLogin
	}

	r.location(&b, "", "/", "", login)

	if r.BasicAuth {
		for _, path := range r.SkipAuth {
			asked := r.asked(path)

			r.location(&b, "= ", path, asked, nginxNoLogin)
			r.location(&b, "", path+"/", asked, nginxNoLogin)
		}
	}

	return File{Path: n.RoutePath(r.Instance), Content: b.String()}, nil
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

// Logins returns the file nginx checks a login against: one user, with the
// bcrypt hash of the password, the one form of a password nginx reads on
// every release without a module.
func (Nginx) Logins(user, hash string) (File, error) {
	if err := checkLogin(user, hash); err != nil {
		return File{}, err
	}

	return File{Path: nginxLoginsPath, Content: user + ":" + hash + "\n"}, nil
}
