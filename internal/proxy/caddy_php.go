package proxy

import "strings"

// caddyDenied returns the block that answers 404 for what a route that
// serves a directory never serves: a path with a part that starts with a
// dot, and the paths the route denies with what is under them. It comes
// ahead of the login, so it tells nobody what is there.
//
// Caddy matches a path decoded and tidied, with the . and .. parts taken
// out, and without regard to case, which denies more and never less.
func (r Route) caddyDenied() string {
	var (
		base = BaseURL(r.Instance)
		b    strings.Builder
	)

	b.WriteString("\t@denied path */.*")

	for _, path := range r.PHP.Deny {
		b.WriteString(" " + base + path + " " + base + path + "/*")
	}

	b.WriteString("\n\thandle @denied {\n\t\trespond 404\n\t}\n\n")

	return b.String()
}

// caddyPHP returns what serves the directory of a route: its files, and its
// .php files through PHP-FPM. It is Caddy's php_fastcgi written out, since
// that directive sends a path that names no file to index.php and takes
// what follows a script's name as path info, and has no setting that turns
// either off.
//
// The base URL is taken off the path, which then names a file in the
// directory, and Caddy never serves one outside it. A directory is asked
// for its index.php, after a redirect to its path with the slash where the
// path came without. The redirect starts with the base URL as brrito
// writes it, and never with the path as the client did: that one can start
// with two slashes, which a browser reads as the name of another host. A script runs when the path ends in .php, holds .php
// nowhere else in any case, and names a file: Caddy splits the path at the
// first .php to find the script, and the path then has one place to split
// at, its end. Any other path that ends in .php, in any case and with
// space after it, is a 404, as a file named so would be sent as it is,
// source and all.
//
// PHP is told its base URL in SCRIPT_NAME, where Caddy would name the path
// without it. Caddy names the user of its login to PHP by itself, which
// brrito keeps from it: the login is the proxy's. Caddy keeps the Proxy
// header from PHP too.
//
// ordered says the block this goes into is a route, which has Caddy run
// what is in it in the order it is written. In any other block Caddy sorts
// by an order of its own, which answers a path that ends in .php with the
// 404 ahead of the script, so there this is a route itself.
func (r Route) caddyPHP(indent string, ordered bool) string {
	base := BaseURL(r.Instance)

	lines := []string{
		"uri strip_prefix " + base,
		"root * " + r.PHP.Root,
		"",
		"@directory {",
		"\tnot path */",
		"\tfile {path}/index.php",
		"}",
		"redir @directory " + base + "{path}/{?query} 301",
		"",
		"@index {",
		"\tpath */",
		"\tfile {path}index.php",
		"}",
		"rewrite @index {path}index.php",
		"",
		"@script {",
		`	path_regexp \.php$`,
		`	not path_regexp (?is)\.php.`,
		"\tfile {path}",
		"}",
		"reverse_proxy @script unix/" + r.PHP.Socket + " {",
		"\theader_up X-Real-IP {remote_host}",
		"\ttransport fastcgi {",
		"\t\tsplit .php",
		"\t\tenv SCRIPT_NAME " + base + "{path}",
		"\t\tenv DOCUMENT_URI " + base + "{path}",
		"\t\tenv REMOTE_USER \"\"",
		"\t\t# A script that sends a file or events can stay quiet for a long time.",
		"\t\tread_timeout 1h",
		"\t}",
		"\t# A script that sends a file or events sends them as they come.",
		"\tflush_interval -1",
		"}",
		"",
		`@php path_regexp (?i)\.php\s*$`,
		"respond @php 404",
		"",
		"file_server {",
		"\tindex index.html",
		"}",
	}

	var b strings.Builder

	if !ordered {
		b.WriteString(indent + "route {\n")

		indent += "\t"
	}

	for _, line := range lines {
		if line != "" {
			b.WriteString(indent + line)
		}

		b.WriteString("\n")
	}

	if !ordered {
		b.WriteString(indent[1:] + "}\n")
	}

	return b.String()
}
