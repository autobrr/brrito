package proxy

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testPHPRoute is a route that serves a directory, with all it can have: the
// login, a directory and a script that skip it, and a path it denies.
var testPHPRoute = Route{
	Instance:  "rutorrent",
	BasicAuth: true,
	SkipAuth:  []string{"/api", "/rss.php"},
	PHP: &PHP{
		Root:   "/var/lib/brrito/instances/ze0s/rutorrent/current/files/www",
		Socket: "/run/brrito-rutorrent/php.sock",
		Deny:   []string{"/conf"},
	},
}

// rxpIfReturns matches an if of nginx's that only answers 404.
var rxpIfReturns = regexp.MustCompile(`if \([^\n]*\) \{\n\s*return 404;\n\s*\}`)

// A route that serves a directory is held to the same checks by every kind
// of proxy, before either writes a line.
func TestRoute_PHP_Errors(t *testing.T) {
	php := func(root string, deny ...string) *PHP {
		return &PHP{Root: root, Socket: "/run/brrito-app/php.sock", Deny: deny}
	}

	tests := []struct {
		name    string
		route   Route
		wantErr string
	}{
		{name: "no_root", route: Route{Instance: "app", PHP: php("")}, wantErr: "could not write route of app: directory '' must be a whole path"},
		{name: "a_root_that_is_no_whole_path", route: Route{Instance: "app", PHP: php("www")}, wantErr: "directory 'www' must be a whole path"},
		{name: "the_whole_machine", route: Route{Instance: "app", PHP: php("/")}, wantErr: "directory '/' must be a whole path"},
		{name: "a_root_with_a_slash_after", route: Route{Instance: "app", PHP: php("/srv/www/")}, wantErr: "directory '/srv/www/' must be a whole path"},
		{name: "a_root_with_a_way_up", route: Route{Instance: "app", PHP: php("/srv/www/../..")}, wantErr: "with no . or .. part"},
		{name: "a_root_with_a_dot", route: Route{Instance: "app", PHP: php("/srv/./www")}, wantErr: "with no . or .. part"},
		{name: "a_root_with_a_space", route: Route{Instance: "app", PHP: php("/srv/my www")}, wantErr: "must be a whole path of letters, digits and . _ @ + -"},
		{name: "a_root_that_ends_a_directive", route: Route{Instance: "app", PHP: php("/srv/www;")}, wantErr: "must be a whole path"},
		{name: "a_root_with_a_variable_of_nginx", route: Route{Instance: "app", PHP: php("/srv/$uri")}, wantErr: "must be a whole path"},
		{name: "a_root_with_a_placeholder_of_caddy", route: Route{Instance: "app", PHP: php("/srv/{path}")}, wantErr: "must be a whole path"},
		{name: "a_root_with_a_line", route: Route{Instance: "app", PHP: php("/srv/www\n")}, wantErr: "must be a whole path"},
		{name: "a_root_with_a_quote", route: Route{Instance: "app", PHP: php(`/srv/"www"`)}, wantErr: "must be a whole path"},
		{name: "strip", route: Route{Instance: "app", Strip: true, PHP: php("/srv/www")}, wantErr: "could not write route of app: a route that serves a directory strips nothing"},
		{name: "deny_with_a_slash_after", route: Route{Instance: "app", PHP: php("/srv/www", "/conf/")}, wantErr: "could not write route of app: deny path '/conf/' must be a path such as /api"},
		{name: "deny_a_way_up", route: Route{Instance: "app", PHP: php("/srv/www", "/conf/../x")}, wantErr: "deny path '/conf/../x' must be"},
		{name: "deny_a_pattern", route: Route{Instance: "app", PHP: php("/srv/www", "/conf*")}, wantErr: "deny path '/conf*' must be"},
		{name: "deny_twice", route: Route{Instance: "app", PHP: php("/srv/www", "/conf", "/conf")}, wantErr: "deny lists '/conf' twice"},
		{name: "skip_what_is_denied", route: Route{Instance: "app", BasicAuth: true, SkipAuth: []string{"/conf"}, PHP: php("/srv/www", "/conf")}, wantErr: "skip_auth path '/conf' is under '/conf', which is denied"},
		{name: "skip_under_what_is_denied", route: Route{Instance: "app", BasicAuth: true, SkipAuth: []string{"/conf/api"}, PHP: php("/srv/www", "/conf")}, wantErr: "skip_auth path '/conf/api' is under '/conf', which is denied"},
		{name: "skip_a_script_in_another_case", route: Route{Instance: "app", BasicAuth: true, SkipAuth: []string{"/Rss.PHP"}, PHP: php("/srv/www")}, wantErr: "skip_auth path '/Rss.PHP' names a script, whose name ends in .php in lower case"},
		{name: "a_port", route: Route{Instance: "app", Port: "9000", PHP: php("/srv/www")}, wantErr: "could not write route of app: a route that serves a directory has a socket and no port"},
		{name: "no_socket", route: Route{Instance: "app", PHP: &PHP{Root: "/srv/www"}}, wantErr: "could not write route of app: socket '' must be a whole path"},
		{name: "a_socket_that_is_no_whole_path", route: Route{Instance: "app", PHP: &PHP{Root: "/srv/www", Socket: "php.sock"}}, wantErr: "socket 'php.sock' must be a whole path"},
		{name: "a_socket_with_a_way_up", route: Route{Instance: "app", PHP: &PHP{Root: "/srv/www", Socket: "/run/../etc/x"}}, wantErr: "with no .. in it"},
		{name: "a_socket_that_ends_a_directive", route: Route{Instance: "app", PHP: &PHP{Root: "/srv/www", Socket: "/run/php.sock; x"}}, wantErr: "socket '/run/php.sock; x' must be a whole path"},
		{name: "a_socket_with_a_placeholder_of_caddy", route: Route{Instance: "app", PHP: &PHP{Root: "/srv/www", Socket: "/run/{path}"}}, wantErr: "must be a whole path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := nginxRoute(tt.route)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Empty(t, got)

			got, err = caddyRoute(tt.route)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Empty(t, got)
		})
	}

	// A home has parts that start with a dot, and a path that only starts
	// as a denied one is another path.
	fine := Route{Instance: "app", BasicAuth: true, SkipAuth: []string{"/confirm"}, PHP: php("/home/ze0s/.config/app/www_1.2+b@x", "/conf")}

	_, err := nginxRoute(fine)
	require.NoError(t, err)

	_, err = caddyRoute(fine)
	require.NoError(t, err)
}

func TestNginxRoute_PHP(t *testing.T) {
	got, err := nginxRoute(testPHPRoute)
	require.NoError(t, err)
	assert.Equal(t, nginxPHPGolden, got)

	file, err := Nginx{}.Route(testPHPRoute)
	require.NoError(t, err)
	assert.Equal(t, "/etc/nginx/brrito/routes/rutorrent.conf", file.Path)

	// nginx hands nothing of such a route to another server.
	assert.NotContains(t, got, "proxy_pass")
	assert.NotContains(t, got, "proxy_set_header")

	// PHP-FPM hears of a script through one line alone, which try_files
	// comes ahead of in every location that has it.
	locations := strings.Split(got, "\nlocation ")

	for _, location := range locations[1:] {
		if strings.Contains(location, "fastcgi_pass") {
			assert.Less(t, strings.Index(location, "try_files"), strings.Index(location, "fastcgi_pass"), location)
		}

		// An if in a location that does anything but answer has nginx
		// drop try_files, and PHP-FPM is then asked for what is no file.
		assert.Len(t, rxpIfReturns.FindAllString(location, -1), strings.Count(location, "if ("), location)
	}

	assert.Equal(t, 1, strings.Count(locations[0], "if ("), "the one if that sets a variable is the server's")
}

// With no login on the route there is nothing to skip, and what the route
// denies stays denied. PHP then gets the Authorization header as it came.
func TestNginxRoute_PHP_NoLogin(t *testing.T) {
	open := testPHPRoute
	open.BasicAuth = false

	got, err := nginxRoute(open)
	require.NoError(t, err)

	assert.NotContains(t, got, "auth_basic")
	assert.NotContains(t, got, "HTTP_AUTHORIZATION")
	assert.NotContains(t, got, "/rutorrent/api")
	assert.Contains(t, got, "\nlocation = /rutorrent/conf {\n    return 404;\n}\n\nlocation /rutorrent/conf/ {\n    return 404;\n}\n")
	assert.Equal(t, 1, strings.Count(got, "fastcgi_pass unix:/run/brrito-rutorrent/php.sock;"))
	assert.NotContains(t, got, "if (")

	plain := open
	plain.SkipAuth = nil

	want, err := nginxRoute(plain)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// A dot in the name of an instance or of a path stands for itself where
// nginx reads a pattern.
func TestNginxRoute_PHP_Quoted(t *testing.T) {
	got, err := nginxRoute(Route{Instance: "app.2", BasicAuth: true, SkipAuth: []string{"/v2.1"}, PHP: &PHP{Root: "/srv/www", Socket: "/run/brrito-app.2/php.sock"}})
	require.NoError(t, err)

	assert.Contains(t, got, `location ~ ^/app\.2/(?<brrito_script>.+\.php)\z {`)
	assert.Contains(t, got, `if ($request_uri !~ "^/app\.2/v2\.1(/|\?|$)") {`)
	assert.NotContains(t, got, `^/app.2/`)
}

func TestCaddyRoute_PHP(t *testing.T) {
	got, err := caddyRoute(testPHPRoute)
	require.NoError(t, err)
	assert.Equal(t, caddyPHPGolden, got)

	file, err := Caddy{}.Route(testPHPRoute)
	require.NoError(t, err)
	assert.Equal(t, "/etc/caddy/brrito/routes/rutorrent.caddy", file.Path)

	// Caddy hands a request to PHP-FPM alone, and only one that @script
	// matched.
	assert.Equal(t, strings.Count(got, "reverse_proxy"), strings.Count(got, "reverse_proxy @script unix//run/brrito-rutorrent/php.sock {"))
	assert.NotContains(t, got, "php_fastcgi")
}

func TestCaddyRoute_PHP_NoLogin(t *testing.T) {
	open := testPHPRoute
	open.BasicAuth = false

	got, err := caddyRoute(open)
	require.NoError(t, err)

	assert.NotContains(t, got, "import "+CaddyLoginPath)
	assert.NotContains(t, got, "Authorization")
	assert.NotContains(t, got, "@skip")
	assert.Contains(t, got, "\t@denied path */.* /rutorrent/conf /rutorrent/conf/*\n\thandle @denied {\n\t\trespond 404\n\t}\n")
	assert.Equal(t, 1, strings.Count(got, "reverse_proxy @script"))

	plain := open
	plain.SkipAuth = nil

	want, err := caddyRoute(plain)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// A route that hands every request to the app has none of what serves a
// directory, in either proxy.
func TestRoute_NoPHP(t *testing.T) {
	route := Route{Instance: "sonarr", Port: "8989", BasicAuth: true, SkipAuth: []string{"/api"}}

	got, err := nginxRoute(route)
	require.NoError(t, err)
	assert.NotContains(t, got, "fastcgi")
	assert.NotContains(t, got, "alias")

	got, err = caddyRoute(route)
	require.NoError(t, err)
	assert.NotContains(t, got, "fastcgi")
	assert.NotContains(t, got, "file_server")
	assert.NotContains(t, got, "@denied")
}
