package proxy

import (
	"encoding/json/v2"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

// Caddy is Caddy as its project releases it: one program, which brrito
// downloads and runs as a user of its own. It gets and renews its own
// certificate, so brrito tells it the name and asks no authority itself.
type Caddy struct{}

// Where brrito's part of Caddy's config is. Caddy has no config of its own
// on a machine it was downloaded to, so the whole of /etc/caddy is brrito's.
const (
	// CaddyDir holds the config, and CaddyServerPath is the Caddyfile:
	// the one file Caddy is started with, which reads the rest.
	CaddyDir        = "/etc/caddy"
	CaddyServerPath = CaddyDir + "/Caddyfile"
	// CaddyBrritoDir holds what the Caddyfile reads, CaddyLoginPath the
	// login in front of the routes and CaddyRoutesDir the routes.
	CaddyBrritoDir = CaddyDir + "/brrito"
	CaddyLoginPath = CaddyBrritoDir + "/login"
	CaddyRoutesDir = CaddyBrritoDir + "/routes"
	// CaddyUser is the user Caddy runs as, who reads the login.
	CaddyUser = "caddy"
	// CaddyAdminSocket is where Caddy takes a new config from `caddy
	// reload`. It is in the runtime directory of the unit brrito writes for
	// an instance named caddy, which only the unit's user and root open.
	//
	// Caddy's own default is a port on loopback, which every user of the
	// machine can reach: anyone on a shared machine could read the config
	// there, the hash of the login included, and change the routes.
	CaddyAdminSocket = "/run/brrito-caddy/admin.sock"
)

const caddyHeader = "# Written by brrito, which writes it again on every apply. A change made here is lost.\n"

// caddyRoutes names what every site of the Caddyfile serves.
const caddyRoutes = "brrito_routes"

// Check has Caddy read its whole config and say what is wrong with it. bin
// is the directory the instance's caddy is in. Caddy makes the config ready
// to run, and starts nothing: it asks no certificate authority, and writes
// nothing to its data.
func (Caddy) Check(bin string) host.Command {
	return host.Command{Name: bin + "/caddy", Args: []string{"validate", "--config", CaddyServerPath}}
}

// Refusal picks what is wrong with the config out of what Caddy printed
// when it refused it. Caddy logs a JSON object a line, and the lines of
// level error say why.
func (Caddy) Refusal(output string) string {
	var reasons []string

	for line := range strings.Lines(output) {
		var entry struct {
			Level   string `json:"level"`
			Message string `json:"msg"`
		}

		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &entry); err != nil || entry.Level != "error" || entry.Message == "" {
			continue
		}

		reasons = append(reasons, entry.Message)
	}

	if len(reasons) == 0 {
		return strings.TrimSpace(output)
	}

	return strings.Join(reasons, ": ")
}

// User is the user Caddy runs as, who reads the login.
func (Caddy) User() string {
	return CaddyUser
}

// Dirs are the directories that hold the config, in the order they are
// made.
func (Caddy) Dirs() []string {
	return []string{CaddyDir, CaddyBrritoDir, CaddyRoutesDir}
}

// ServerPath is where the Caddyfile is.
func (Caddy) ServerPath() string {
	return CaddyServerPath
}

// RoutePath is where the route of an instance is.
func (Caddy) RoutePath(instance string) string {
	return CaddyRoutesDir + "/" + instance + ".caddy"
}

// Caddy reads {$NAME} in a Caddyfile as a variable of its environment and
// {name} as a placeholder, a quote and a backtick start a text, and a space
// ends a word.
func caddyWord(r rune) bool {
	return !strings.ContainsRune("{}\"`\\", r) && !unicode.IsSpace(r) && !unicode.IsControl(r)
}

// checkCaddyWord reports whether a value can go into a Caddyfile as one
// word that Caddy reads as it is written.
func checkCaddyWord(what, value string) error {
	if value == "" || strings.ContainsFunc(value, func(r rune) bool { return !caddyWord(r) }) {
		return errors.New("invalid %s '%s': Caddy's config takes no space, quote, backslash or brace in it", what, value)
	}

	return nil
}

// Server returns the Caddyfile: Caddy's own settings, and the sites that
// read the routes. A request for no route gets a 404.
//
// Without a domain, one site takes every request on port 80. With one,
// Caddy gets a certificate for it from the site's authority, serves the
// routes over https under that name, and port 80 sends its requests there
// or, with the redirect off, serves the routes too. Caddy answers the
// authority on port 80 by itself, ahead of what the site there does.
//
// Caddy's own redirect is off since it would only send on the requests
// made under the name, and brrito's sends them all, as it does with nginx.
func (Caddy) Server(site Site) (File, error) {
	var b strings.Builder

	// Caddy's own formatter has the settings follow the comment.
	b.WriteString(caddyHeader + `{
	# Caddy takes its config from this file alone. caddy reload hands it
	# over through a socket that only Caddy's user and root open.
	admin unix/` + CaddyAdminSocket + `
	persist_config off
`)

	if site.Domain != "" {
		settings, err := caddyAuthority(site)
		if err != nil {
			return File{}, err
		}

		b.WriteString(settings)
	}

	b.WriteString(`}

(` + caddyRoutes + `) {
	import ` + CaddyRoutesDir + `/*.caddy

	handle {
		respond 404
	}
}
`)

	served := "\timport " + caddyRoutes + "\n"

	if site.Domain != "" {
		b.WriteString("\n" + site.Domain + " {\n" + served + "}\n")

		if site.Redirect {
			served = "\tredir https://" + site.Domain + "{uri} 301\n"
		}
	}

	b.WriteString("\n:80 {\n" + served + "}\n")

	return File{Path: CaddyServerPath, Content: b.String()}, nil
}

// caddyAuthority returns the settings of a site with a domain: who Caddy
// asks for the certificate, and the address it gives them.
func caddyAuthority(site Site) (string, error) {
	if err := CheckDomain(site.Domain); err != nil {
		return "", err
	}

	if err := checkCaddyWord("certificate authority", site.Authority); err != nil {
		return "", err
	}

	settings := "\n\tacme_ca " + site.Authority + "\n\tauto_https disable_redirects\n"

	if site.Email == "" {
		return settings, nil
	}

	if err := checkCaddyWord("email", site.Email); err != nil {
		return "", err
	}

	return "\n\t# The authority may write here about the certificate.\n\temail " + site.Email + "\n" + settings, nil
}

// Logins returns the login in front of the routes, which a route reads
// into the place it asks for it: one user, with the bcrypt hash of the
// password.
func (Caddy) Logins(user, hash string) (File, error) {
	if err := checkLogin(user, hash); err != nil {
		return File{}, err
	}

	return File{Path: CaddyLoginPath, Content: caddyHeader + "\nbasic_auth bcrypt brrito {\n\t" + user + " " + hash + "\n}\n"}, nil
}

// What a route sends on to the app. Caddy sends the Host the client named
// and the X-Forwarded headers by itself, takes a WebSocket through, and
// puts no limit on an upload.
func (r Route) caddyForward(indent string) string {
	return indent + "reverse_proxy 127.0.0.1:" + r.Port + " {\n" +
		indent + "\theader_up X-Real-IP {remote_host}\n" +
		indent + "\t# An app that streams events or logs sends them as they come.\n" +
		indent + "\tflush_interval -1\n" +
		indent + "}\n"
}

// caddyServe returns what answers a request of the route, once what comes
// ahead of it has let the request through: the app, or the proxy itself
// for a route that serves a directory.
//
// ordered says the block this goes into is a route.
func (r Route) caddyServe(indent string, ordered bool) string {
	if r.PHP != nil {
		return r.caddyPHP(indent, ordered)
	}

	return r.caddyForward(indent)
}

// Route returns what serves a route. The app is told its base URL, so
// the request goes on as it came, with its path whole, unless the route
// strips it. A route that serves a directory is in caddyPHP.
//
// Each block is a route, which has Caddy run what is in it in the order it
// is written: the login comes ahead of what answers, so a request without
// one gets a 401 and never a redirect that tells it the app is there.
//
// The base URL without its slash goes on to the one with it. A path that
// skips the login gets a block of its own, which Caddy picks ahead of the
// rest. A route with no login has nothing to skip.
func (c Caddy) Route(r Route) (File, error) {
	if err := r.check(); err != nil {
		return File{}, err
	}

	var (
		base  = BaseURL(r.Instance)
		login = ""
		strip = ""
		b     strings.Builder
	)

	if r.BasicAuth {
		login = "import " + CaddyLoginPath + "\n"
	}

	if r.Strip {
		strip = "uri strip_prefix " + base + "\n"
	}

	b.WriteString(caddyHeader + "\nhandle " + base + " {\n\troute {\n")

	if r.BasicAuth {
		b.WriteString("\t\t" + login)
	}

	// A redirect that names no host holds behind a tunnel or another proxy.
	b.WriteString("\t\tredir * " + base + "/{?query} 301\n\t}\n}\n\nhandle " + base + "/* {\n")

	if r.PHP != nil {
		b.WriteString(r.caddyDenied())
	}

	if r.BasicAuth {
		for n, path := range r.SkipAuth {
			b.WriteString(r.caddySkip(n, path, strip))
		}
	}

	b.WriteString("\thandle {\n\t\troute {\n")

	if r.BasicAuth {
		b.WriteString("\t\t\t" + login +
			"\t\t\t# The login is the proxy's, and the app has no use for it.\n" +
			"\t\t\trequest_header -Authorization\n")
	}

	if r.Strip {
		b.WriteString("\t\t\t" + strip)
	}

	b.WriteString(r.caddyServe("\t\t\t", true) + "\t\t}\n\t}\n}\n")

	return File{Path: c.RoutePath(r.Instance), Content: b.String()}, nil
}

// caddySkip returns the block of one path that skips the login: the path
// itself, and what is under it.
//
// Caddy picks the block by the path it has tidied: decoded, with the . and
// .. parts and the doubled slashes taken out. An app that is told its base
// URL gets the path as the client wrote it, so /sonarr/x/..%2fapi/ would be
// picked as the API and could be read by the app as another page, with no
// login in front of it. So the block serves a request that was for the path
// as the client wrote it, and answers any other with a 404. A dot in the
// pattern stands for itself.
func (r Route) caddySkip(n int, path, strip string) string {
	var (
		whole = BaseURL(r.Instance) + path
		skip  = "@skip" + strconv.Itoa(n)
		asked = "@asked" + strconv.Itoa(n)
		b     strings.Builder
	)

	b.WriteString("\t" + skip + " path " + whole + " " + whole + "/*\n")
	b.WriteString("\thandle " + skip + " {\n\t\troute {\n")
	b.WriteString("\t\t\t# The path is as the client wrote it, and not one that only reads\n")
	b.WriteString("\t\t\t# as this one once Caddy has tidied it.\n")
	b.WriteString("\t\t\t" + asked + " vars_regexp {http.request.orig_uri} ^" + regexp.QuoteMeta(whole) + `(/|\?|$)` + "\n")
	b.WriteString("\t\t\thandle " + asked + " {\n")
	b.WriteString("\t\t\t\t# A browser that holds the proxy's login sends it here too, and the\n")
	b.WriteString("\t\t\t\t# app has no use for it. Any other credentials are for the app.\n")
	b.WriteString("\t\t\t\t@basic header_regexp Authorization (?i)^basic\\s\n")
	b.WriteString("\t\t\t\trequest_header @basic -Authorization\n")

	if strip != "" {
		b.WriteString("\t\t\t\t" + strip)
	}

	b.WriteString(r.caddyServe("\t\t\t\t", false))
	b.WriteString("\t\t\t}\n\n\t\t\trespond 404\n\t\t}\n\t}\n\n")

	return b.String()
}
