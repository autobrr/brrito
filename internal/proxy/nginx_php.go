package proxy

import (
	"regexp"
	"strings"
)

// The login in front of a route that nginx serves itself. PHP is told
// nothing of it, in nginxScript.
const nginxPHPLogin = `    auth_basic "brrito";
    auth_basic_user_file ` + nginxLoginsPath + `;

`

// What PHP gets of the Authorization header behind the login: nothing, as
// the login is the proxy's.
const nginxScriptLogin = `
    # The login is the proxy's, and the app has no use for it.
    fastcgi_param HTTP_AUTHORIZATION "";
`

// nginxAuthorization is the variable that holds what PHP gets of the
// Authorization header on a path without the login.
const nginxAuthorization = "$brrito_authorization"

// nginxSetAuthorization sets nginxAuthorization, for the whole server. A browser
// that holds the proxy's login sends it to a path without the login too,
// and the app has no use for it. Any other credentials are for the app.
//
// It stands in the server and in no location. An if in a location has
// nginx serve the request from a location of the if's own, which drops
// try_files, and PHP-FPM would then be asked for a script that is no file.
// In the server it only sets the variable, before a location is picked.
// Each route that needs it writes it, and they all write the same.
const nginxSetAuthorization = `
set ` + nginxAuthorization + ` $http_authorization;
if ($http_authorization ~* "^basic ") {
    set ` + nginxAuthorization + ` "";
}
`

// What PHP gets of the Authorization header on a path without the login.
const nginxScriptNoLogin = `
    # The proxy's login is kept from the app, and any other credentials
    # are for it.
    fastcgi_param HTTP_AUTHORIZATION ` + nginxAuthorization + `;
`

// nginxScriptName is the variable that holds the path of a script inside
// the directory, as the location that runs it finds it.
const nginxScriptName = "$brrito_script"

// nginxPHP returns the locations of a route that nginx serves itself: the
// files of a directory, and its .php files through PHP-FPM.
//
// nginx picks a location and a file by the path it has tidied, decoded and
// with the . and .. parts taken out, so no path leads out of the directory.
//
// A path that is denied gets two locations of its own, as one that skips
// the login does: the path itself, and what is under it. nginx picks them
// over the route's for being longer.
func (r Route) nginxPHP() string {
	var (
		base = BaseURL(r.Instance)
		b    strings.Builder
	)

	b.WriteString(nginxHeader)

	skips := r.BasicAuth && len(r.SkipAuth) > 0
	if skips {
		b.WriteString(nginxSetAuthorization)
	}

	// nginx sends a path without its slash on by itself only where it
	// hands the request to another server.
	b.WriteString("\nlocation = " + base + " {\n    return 301 " + base + "/$is_args$args;\n}\n")

	login, authorization := "", ""
	if r.BasicAuth {
		login, authorization = nginxPHPLogin, nginxScriptLogin
	}

	r.nginxTree(&b, "/", "", login, authorization)

	for _, path := range r.PHP.Deny {
		b.WriteString("\nlocation = " + base + path + " {\n    return 404;\n}\n")
		b.WriteString("\nlocation " + base + path + "/ {\n    return 404;\n}\n")
	}

	if !skips {
		return b.String()
	}

	for _, path := range r.SkipAuth {
		asked := r.asked(path)

		r.nginxFile(&b, path, asked)
		r.nginxTree(&b, path+"/", asked, "", nginxScriptNoLogin)
	}

	return b.String()
}

// nginxTree writes the location that serves what is under a path of the
// route, which ends in a slash, and inside it the ones nginx picks by a
// pattern: what is refused, and what runs.
//
// nginx reads the login of the location for the ones inside it too. What
// refuses a request is read for the location that serves it alone, so the
// one that runs a script gets it again.
//
// The patterns come in the order nginx tries them. A part of the path that
// starts with a dot is refused first. Then a path that ends in .php runs,
// and one that ends in it in any other case is refused, since a file named
// so would be sent as it is, source and all. The path that runs ends at \z,
// as a $ also matches ahead of a line break at the end of the path.
func (r Route) nginxTree(b *strings.Builder, path, refuse, login, authorization string) {
	base := BaseURL(r.Instance)

	b.WriteString("\nlocation " + base + path + " {\n")
	b.WriteString(refuse)
	b.WriteString(login)
	b.WriteString(`    # How much an upload may hold is PHP's to say.
    client_max_body_size 0;

    alias ` + r.PHP.Root + path + `;
    index index.php index.html;

    location ~ /\. {
        return 404;
    }

    location ~ ^` + regexp.QuoteMeta(base) + `/(?<` + nginxScriptName[1:] + `>.+\.php)\z {
`)
	b.WriteString(indent(refuse + r.nginxScript(nginxScriptName, authorization)))
	b.WriteString(`    }

    location ~* \.php$ {
        return 404;
    }
}
`)
}

// nginxFile writes the location of a path without the login itself, with
// no slash after it. It is a script when its name says so, and a file or a
// directory when not. nginx takes no location inside one for a path alone.
func (r Route) nginxFile(b *strings.Builder, path, refuse string) {
	b.WriteString("\nlocation = " + BaseURL(r.Instance) + path + " {\n")

	if strings.HasSuffix(path, ".php") {
		b.WriteString(refuse + r.nginxScript(path[1:], nginxScriptNoLogin) + "}\n")

		return
	}

	b.WriteString(refuse)
	b.WriteString("    alias " + r.PHP.Root + path + ";\n}\n")
}

// nginxScript returns what hands one script to PHP-FPM. script is its path
// inside the directory, with no slash ahead.
//
// try_files answers 404 unless the script is a file in the directory, and
// only then does PHP-FPM hear of it. nginx reads it after the login, where
// an if would answer ahead of it and tell anyone which scripts there are.
// It also has nginx take the script's path for the request's, so what PHP
// is told of the path is spelled out here, with the base URL in it.
//
// The parameters are the ones nginx ships as fastcgi_params, written out
// since that file differs from one release to the next. PHP gets the Host
// the client named, and the X-Real-IP and X-Forwarded headers as nginx
// sets them, as the app of any other route does, and none as a client
// wrote them. The Proxy header is kept
// from it, as an HTTP client in PHP would take it for the proxy to send its
// own requests through.
func (r Route) nginxScript(script, authorization string) string {
	var (
		name = BaseURL(r.Instance) + "/" + script
		file = r.PHP.Root + "/" + script
	)

	return `    root ` + r.PHP.Root + `;
    try_files /` + script + ` =404;

    fastcgi_pass unix:` + r.PHP.Socket + `;

    fastcgi_param SCRIPT_FILENAME ` + file + `;
    fastcgi_param SCRIPT_NAME ` + name + `;
    fastcgi_param DOCUMENT_URI ` + name + `;
    fastcgi_param DOCUMENT_ROOT ` + r.PHP.Root + `;
    fastcgi_param REQUEST_URI $request_uri;
    fastcgi_param QUERY_STRING $query_string;
    fastcgi_param REQUEST_METHOD $request_method;
    fastcgi_param CONTENT_TYPE $content_type;
    fastcgi_param CONTENT_LENGTH $content_length;
    fastcgi_param SERVER_PROTOCOL $server_protocol;
    fastcgi_param REQUEST_SCHEME $scheme;
    fastcgi_param HTTPS $https if_not_empty;
    fastcgi_param GATEWAY_INTERFACE CGI/1.1;
    fastcgi_param SERVER_SOFTWARE nginx;
    fastcgi_param REMOTE_ADDR $remote_addr;
    fastcgi_param REMOTE_PORT $remote_port;
    fastcgi_param SERVER_ADDR $server_addr;
    fastcgi_param SERVER_PORT $server_port;
    fastcgi_param SERVER_NAME $host;
    fastcgi_param REDIRECT_STATUS 200;
    fastcgi_param HTTP_PROXY "";
    fastcgi_param HTTP_X_REAL_IP $remote_addr;
    fastcgi_param HTTP_X_FORWARDED_FOR $proxy_add_x_forwarded_for;
    fastcgi_param HTTP_X_FORWARDED_HOST $http_host;
    fastcgi_param HTTP_X_FORWARDED_PROTO $scheme;
` + authorization + `
    # A script that sends a file or events sends them as they come, over
    # a connection that can stay quiet for a long time.
    fastcgi_buffering off;
    fastcgi_read_timeout 1h;
`
}

// indent moves each line of a part of nginx's config one level in.
func indent(text string) string {
	var b strings.Builder

	for line := range strings.Lines(text) {
		if strings.TrimSpace(line) != "" {
			b.WriteString("    ")
		}

		b.WriteString(line)
	}

	return b.String()
}
