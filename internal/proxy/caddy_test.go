package proxy

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What each test below holds Caddy to was tried against Caddy 2.11.9, with
// an app behind it that answers with the request it got.
func caddyRoute(r Route) (string, error) {
	file, err := Caddy{}.Route(r)

	return file.Content, err
}

func caddyServer(site Site) (string, error) {
	file, err := Caddy{}.Server(site)

	return file.Content, err
}

func TestCaddyPaths(t *testing.T) {
	c := Caddy{}

	assert.Equal(t, "/etc/caddy/Caddyfile", c.ServerPath())
	assert.Equal(t, []string{"/etc/caddy", "/etc/caddy/brrito", "/etc/caddy/brrito/routes"}, c.Dirs())
	assert.Equal(t, "caddy", c.User())
	assert.Equal(t,
		"/var/lib/brrito/instances/@machine/caddy/current/bin/caddy validate --config /etc/caddy/Caddyfile",
		c.Check("/var/lib/brrito/instances/@machine/caddy/current/bin").String())

	server, err := c.Server(Site{})
	require.NoError(t, err)
	assert.Equal(t, c.ServerPath(), server.Path)

	logins, err := c.Logins("ze0s", testHash)
	require.NoError(t, err)
	assert.Equal(t, "/etc/caddy/brrito/login", logins.Path)

	route, err := c.Route(Route{Instance: "autobrr", Port: "7474"})
	require.NoError(t, err)
	assert.Equal(t, "/etc/caddy/brrito/routes/autobrr.caddy", route.Path)
	assert.Equal(t, route.Path, c.RoutePath("autobrr"))
}

func TestCaddyServer(t *testing.T) {
	got, err := caddyServer(Site{})
	require.NoError(t, err)

	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.
{
	# Caddy takes its config from this file alone. caddy reload hands it
	# over through a socket that only Caddy's user and root open.
	admin unix//run/brrito-caddy/admin.sock
	persist_config off
}

(brrito_routes) {
	import /etc/caddy/brrito/routes/*.caddy

	handle {
		respond 404
	}
}

:80 {
	import brrito_routes
}
`, got)

	// What is told of a certificate says nothing while there is no name to
	// get one for.
	same, err := caddyServer(Site{Email: "me@example.com", Authority: "https://acme.example.com/directory", Redirect: true})
	require.NoError(t, err)
	assert.Equal(t, got, same)
}

func TestCaddyServer_Domain(t *testing.T) {
	got, err := caddyServer(Site{
		Domain:    "box.example.com",
		Email:     "me@example.com",
		Authority: "https://acme.example.com/directory",
		Redirect:  true,
	})
	require.NoError(t, err)

	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.
{
	# Caddy takes its config from this file alone. caddy reload hands it
	# over through a socket that only Caddy's user and root open.
	admin unix//run/brrito-caddy/admin.sock
	persist_config off

	# The authority may write here about the certificate.
	email me@example.com

	acme_ca https://acme.example.com/directory
	auto_https disable_redirects
}

(brrito_routes) {
	import /etc/caddy/brrito/routes/*.caddy

	handle {
		respond 404
	}
}

box.example.com {
	import brrito_routes
}

:80 {
	redir https://box.example.com{uri} 301
}
`, got)
}

// With the redirect off, port 80 serves the routes as port 443 does, and
// no email is written when none was given.
func TestCaddyServer_NoRedirect(t *testing.T) {
	got, err := caddyServer(Site{Domain: "box.example.com", Authority: "https://acme.example.com/directory"})
	require.NoError(t, err)

	assert.NotContains(t, got, "email")
	assert.NotContains(t, got, "redir ")
	assert.True(t, strings.HasSuffix(got, `
box.example.com {
	import brrito_routes
}

:80 {
	import brrito_routes
}
`), got)
}

// Each value goes into the Caddyfile as it is, where a brace starts a
// placeholder or a variable of Caddy's environment.
func TestCaddyServer_Errors(t *testing.T) {
	const authority = "https://acme.example.com/directory"

	tests := []struct {
		name    string
		site    Site
		wantErr string
	}{
		{name: "an_address", site: Site{Domain: "192.0.2.1", Authority: authority}, wantErr: "invalid domain '192.0.2.1'"},
		{name: "a_domain_with_a_block", site: Site{Domain: "box.example.com {", Authority: authority}, wantErr: "invalid domain 'box.example.com {'"},
		{name: "no_authority", site: Site{Domain: "box.example.com"}, wantErr: "invalid certificate authority ''"},
		{name: "an_authority_from_the_environment", site: Site{Domain: "box.example.com", Authority: "https://{$HOME}/dir"}, wantErr: "invalid certificate authority 'https://{$HOME}/dir': Caddy's config takes no space, quote, backslash or brace in it"},
		{name: "an_authority_of_two_words", site: Site{Domain: "box.example.com", Authority: authority + " x"}, wantErr: "invalid certificate authority"},
		{name: "an_authority_of_two_lines", site: Site{Domain: "box.example.com", Authority: authority + "\n}"}, wantErr: "invalid certificate authority"},
		{name: "an_email_with_a_placeholder", site: Site{Domain: "box.example.com", Authority: authority, Email: "{env.HOME}@example.com"}, wantErr: "invalid email '{env.HOME}@example.com'"},
		{name: "an_email_with_a_quote", site: Site{Domain: "box.example.com", Authority: authority, Email: `"me"@example.com`}, wantErr: "invalid email"},
		{name: "an_email_with_a_backtick", site: Site{Domain: "box.example.com", Authority: authority, Email: "`me@example.com"}, wantErr: "invalid email"},
		{name: "an_email_with_a_backslash", site: Site{Domain: "box.example.com", Authority: authority, Email: `me\@example.com`}, wantErr: "invalid email"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Caddy{}.Server(tt.site)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestCaddyLogins(t *testing.T) {
	file, err := Caddy{}.Logins("ze0s", testHash)
	require.NoError(t, err)

	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.

basic_auth bcrypt brrito {
	ze0s `+testHash+`
}
`, file.Content)

	_, err = Caddy{}.Logins("ze0s {", testHash)
	require.ErrorContains(t, err, "invalid user 'ze0s {' for the proxy's login")

	_, err = Caddy{}.Logins("ze0s", "secret")
	require.ErrorContains(t, err, "the password of ze0s is no bcrypt hash")
}

// An app that is told its base URL gets the request as it came. The login
// is asked for ahead of the redirect to the slash, and the app never gets
// it.
func TestCaddyRoute(t *testing.T) {
	got, err := caddyRoute(Route{Instance: "sonarr", Port: "8989", BasicAuth: true})
	require.NoError(t, err)

	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.

handle /sonarr {
	route {
		import /etc/caddy/brrito/login
		redir * /sonarr/{?query} 301
	}
}

handle /sonarr/* {
	handle {
		route {
			import /etc/caddy/brrito/login
			# The login is the proxy's, and the app has no use for it.
			request_header -Authorization
			reverse_proxy 127.0.0.1:8989 {
				header_up X-Real-IP {remote_host}
				# An app that streams events or logs sends them as they come.
				flush_interval -1
			}
		}
	}
}
`, got)
}

// With no login the request goes on with whatever credentials it has, and
// the paths that would skip the login have nothing to skip.
func TestCaddyRoute_NoLogin(t *testing.T) {
	got, err := caddyRoute(Route{Instance: "autobrr", Port: "7474", Strip: true, SkipAuth: []string{"/api"}})
	require.NoError(t, err)

	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.

handle /autobrr {
	route {
		redir * /autobrr/{?query} 301
	}
}

handle /autobrr/* {
	handle {
		route {
			uri strip_prefix /autobrr
			reverse_proxy 127.0.0.1:7474 {
				header_up X-Real-IP {remote_host}
				# An app that streams events or logs sends them as they come.
				flush_interval -1
			}
		}
	}
}
`, got)
}

// A path that skips the login serves a request that was written for it,
// takes the proxy's own login out of it, and leaves any other credentials
// for the app. A dot in the path stands for itself.
func TestCaddyRoute_SkipAuth(t *testing.T) {
	got, err := caddyRoute(Route{Instance: "my.app", Port: "7474", BasicAuth: true, Strip: true, SkipAuth: []string{"/api", "/feed.v1"}})
	require.NoError(t, err)

	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.

handle /my.app {
	route {
		import /etc/caddy/brrito/login
		redir * /my.app/{?query} 301
	}
}

handle /my.app/* {
	@skip0 path /my.app/api /my.app/api/*
	handle @skip0 {
		route {
			# The path is as the client wrote it, and not one that only reads
			# as this one once Caddy has tidied it.
			@asked0 vars_regexp {http.request.orig_uri} ^/my\.app/api(/|\?|$)
			handle @asked0 {
				# A browser that holds the proxy's login sends it here too, and the
				# app has no use for it. Any other credentials are for the app.
				@basic header_regexp Authorization (?i)^basic\s
				request_header @basic -Authorization
				uri strip_prefix /my.app
				reverse_proxy 127.0.0.1:7474 {
					header_up X-Real-IP {remote_host}
					# An app that streams events or logs sends them as they come.
					flush_interval -1
				}
			}

			respond 404
		}
	}

	@skip1 path /my.app/feed.v1 /my.app/feed.v1/*
	handle @skip1 {
		route {
			# The path is as the client wrote it, and not one that only reads
			# as this one once Caddy has tidied it.
			@asked1 vars_regexp {http.request.orig_uri} ^/my\.app/feed\.v1(/|\?|$)
			handle @asked1 {
				# A browser that holds the proxy's login sends it here too, and the
				# app has no use for it. Any other credentials are for the app.
				@basic header_regexp Authorization (?i)^basic\s
				request_header @basic -Authorization
				uri strip_prefix /my.app
				reverse_proxy 127.0.0.1:7474 {
					header_up X-Real-IP {remote_host}
					# An app that streams events or logs sends them as they come.
					flush_interval -1
				}
			}

			respond 404
		}
	}

	handle {
		route {
			import /etc/caddy/brrito/login
			# The login is the proxy's, and the app has no use for it.
			request_header -Authorization
			uri strip_prefix /my.app
			reverse_proxy 127.0.0.1:7474 {
				header_up X-Real-IP {remote_host}
				# An app that streams events or logs sends them as they come.
				flush_interval -1
			}
		}
	}
}
`, got)
}

// What a route is made of goes into Caddy's config as it is, so a route
// that could say more than a route is refused, as nginx's is.
func TestCaddyRoute_Errors(t *testing.T) {
	tests := []struct {
		name    string
		route   Route
		wantErr string
	}{
		{name: "a_name_that_leads_up", route: Route{Instance: "..", Port: "7474"}, wantErr: "instance name '..' is not safe in a path"},
		{name: "a_name_with_a_block", route: Route{Instance: "a {", Port: "7474"}, wantErr: "instance name 'a {' is not safe in a path"},
		{name: "a_name_with_a_placeholder", route: Route{Instance: "{path}", Port: "7474"}, wantErr: "is not safe in a path"},
		{name: "no_port", route: Route{Instance: "autobrr"}, wantErr: "'' is no port"},
		{name: "a_port_with_a_tail", route: Route{Instance: "autobrr", Port: "7474 {"}, wantErr: "'7474 {' is no port"},
		{name: "a_path_with_a_pattern", route: Route{Instance: "autobrr", Port: "7474", BasicAuth: true, SkipAuth: []string{"/api*"}}, wantErr: "skip_auth path '/api*'"},
		{name: "a_path_with_a_placeholder", route: Route{Instance: "autobrr", Port: "7474", BasicAuth: true, SkipAuth: []string{"/{path}"}}, wantErr: "skip_auth path '/{path}'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Caddy{}.Route(tt.route)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestCaddyRefusal(t *testing.T) {
	c := Caddy{}

	// What caddy validate prints for a directive it does not know.
	output := `{"level":"info","ts":1797087324.2792087,"msg":"using config from file","file":"/etc/caddy/Caddyfile"}
{"level":"error","ts":1797087324.2793171,"msg":"adapting config using caddyfile: /etc/caddy/brrito/routes/autobrr.caddy:2: unrecognized directive: bogus"}
`
	assert.Equal(t, "adapting config using caddyfile: /etc/caddy/brrito/routes/autobrr.caddy:2: unrecognized directive: bogus", c.Refusal(output))

	// Anything else it says is passed on whole.
	assert.Equal(t, "Error: no such file", c.Refusal("Error: no such file\n"))
	assert.Empty(t, c.Refusal(""))
}

func TestNginxRefusal(t *testing.T) {
	assert.Equal(t, "nginx: [emerg] unknown directive", Nginx{}.Refusal("nginx: [emerg] unknown directive\n"))
}
