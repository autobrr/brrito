package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The route of the test recipe as routed adds it, with the port that a
// route which serves a directory does not have.
const testRoutePort = "[route]\nport = \"{{inputs.port}}\"\n"

// routedPHP returns the test recipe with a route that serves a directory,
// and edits made to its recipe.toml after that.
func routedPHP(t *testing.T, edits ...string) map[string]string {
	t.Helper()

	files := routed(t, append([]string{testRoutePort, "[route]\n"}, edits...)...)
	files["recipe.toml"] += "\n[route.php]\nroot = \"{{files}}/www\"\n"

	return files
}

func TestParse_RoutePHP(t *testing.T) {
	got, err := Parse(toFS(routedPHP(t)))
	require.NoError(t, err)
	assert.Equal(t, &Route{PHP: &RoutePHP{Root: "{{files}}/www"}}, got.Route)

	// Its login, and the paths that skip it, are any route's.
	assert.Equal(t, []string{CapabilityProxy}, got.Needs(""))
	assert.Contains(t, got.Variables(), VarBaseURL)

	// PHP-FPM is told where to listen, and whom to let in.
	assert.Contains(t, got.Variables(), VarPHPSocket)
	assert.Contains(t, got.Variables(), VarProxyUser)

	files := routedPHP(t, "[route]\n", "[route]\nskip_auth = [\"/api\", \"/rss.php\"]\n")
	files["recipe.toml"] += "deny = [\"/conf\", \"/share/users\"]\n"

	got, err = Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, []string{"/api", "/rss.php"}, got.Route.SkipAuth)
	assert.Equal(t, []string{"/conf", "/share/users"}, got.Route.PHP.Deny)

	// A route with no such table hands every request to the app.
	got, err = Parse(toFS(routed(t)))
	require.NoError(t, err)
	assert.Nil(t, got.Route.PHP)
	assert.NotContains(t, got.Variables(), VarPHPSocket)
	assert.NotContains(t, got.Variables(), VarProxyUser)
}

func TestParse_RoutePHP_Root(t *testing.T) {
	for _, root := range []string{"{{files}}", "{{ files }}/www", "{{files}}/www/public_html", "{{files}}/ruTorrent-5.3.29", "{{files}}/ruTorrent-{{version}}", "{{files}}/app-{{ version }}/www"} {
		files := routedPHP(t)
		files["recipe.toml"] = strings.Replace(files["recipe.toml"], `root = "{{files}}/www"`, `root = "`+root+`"`, 1)

		got, err := Parse(toFS(files))
		require.NoError(t, err, root)
		assert.Equal(t, root, got.Route.PHP.Root)
	}

	for _, root := range []string{
		"",
		"/var/www",
		"www",
		"{{files}}/",
		"{{files}}/www/",
		"{{files}}/../www",
		"{{files}}/www/..",
		"{{files}}/.www",
		"{{files}}//www",
		"{{files}}/w w",
		"{{files}}/www;",
		"{{files}}/$uri",
		"{{files}}/{path}",
		"{{files}}/{{inputs.host}}",
		"{{files}}{{inputs.host}}",
		// A version can start with anything a version does, and a part of
		// the path starts with a letter or a digit.
		"{{files}}/{{version}}",
		"{{files}}/app-{{release.php}}",
		"{{files}}/app-{{instance}}",
		"{{inputs.host}}",
		"{{home}}/www",
		// The owner writes there, and a proxy follows a link.
		"{{config_dir}}/www",
		"{{bin}}",
		"{{base_url}}/www",
		"{{instance}}",
		"x{{files}}",
	} {
		files := routedPHP(t)
		files["recipe.toml"] = strings.Replace(files["recipe.toml"], `root = "{{files}}/www"`, `root = "`+root+`"`, 1)

		_, err := Parse(toFS(files))
		require.ErrorContains(t, err, "route.php root '"+root+"' must be {{files}} and a plain path below it, such as {{files}}/www", root)
	}

	// No table means no root.
	files := routedPHP(t)
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], `root = "{{files}}/www"`, "", 1)

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "route.php root '' must be")
}

func TestParse_RoutePHP_Errors(t *testing.T) {
	tests := []struct {
		name    string
		edits   []string
		more    string
		wantErr string
	}{
		{
			name:    "strip",
			edits:   []string{"[route]\n", "[route]\nstrip = true\n"},
			wantErr: "route.php does not go with strip",
		},
		{
			name:    "a_port",
			edits:   []string{"[route]\n", testRoutePort},
			wantErr: "route.php does not go with a route port: PHP-FPM listens on {{php_socket}}",
		},
		{
			name:    "skip_a_script_in_another_case",
			edits:   []string{"[route]\n", "[route]\nskip_auth = [\"/Rss.PHP\"]\n"},
			wantErr: "route skip_auth '/Rss.PHP' names a script, whose name ends in .php in lower case",
		},
		{
			name:    "the_proxy_user_in_a_path",
			edits:   []string{`path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/{{proxy_user}}"`},
			wantErr: "path uses {{proxy_user}}, which changes when a proxy comes or goes",
		},
		{
			name:    "deny_with_a_slash_after",
			more:    `deny = ["/conf/"]`,
			wantErr: "route.php deny '/conf/' must be a path such as /conf, of letters, digits and . _ -, with no slash at its end",
		},
		{
			name:    "deny_the_whole",
			more:    `deny = ["/"]`,
			wantErr: "route.php deny '/' must be a path such as /conf",
		},
		{
			name:    "deny_a_way_up",
			more:    `deny = ["/conf/../share"]`,
			wantErr: "route.php deny '/conf/../share' must be",
		},
		{
			name:    "deny_a_pattern",
			more:    `deny = ["/conf*"]`,
			wantErr: "route.php deny '/conf*' must be",
		},
		{
			name:    "deny_a_variable",
			more:    `deny = ["/{{inputs.host}}"]`,
			wantErr: "route.php deny '/{{inputs.host}}' must be",
		},
		{
			name:    "deny_twice",
			more:    `deny = ["/conf", "/share", "/conf"]`,
			wantErr: "route.php deny lists '/conf' twice",
		},
		{
			name:    "skip_what_is_denied",
			edits:   []string{"[route]\n", "[route]\nskip_auth = [\"/conf\"]\n"},
			more:    `deny = ["/conf"]`,
			wantErr: "route skip_auth '/conf' is under '/conf', which route.php denies",
		},
		{
			name:    "skip_under_what_is_denied",
			edits:   []string{"[route]\n", "[route]\nskip_auth = [\"/share/api\"]\n"},
			more:    `deny = ["/share"]`,
			wantErr: "route skip_auth '/share/api' is under '/share', which route.php denies",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := routedPHP(t, tt.edits...)
			files["recipe.toml"] += tt.more + "\n"

			_, err := Parse(toFS(files))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}

	// A path that only starts as a denied one is another path, and what is
	// denied inside a path without the login stays denied.
	files := routedPHP(t, "[route]\n", "[route]\nskip_auth = [\"/confirm\", \"/api\"]\n")
	files["recipe.toml"] += "deny = [\"/conf\", \"/api/private\"]\n"

	_, err := Parse(toFS(files))
	require.NoError(t, err)
}

// PHP-FPM is told of its socket and of the proxy's user where the app is
// told anything, and a recipe without such a route has neither.
func TestParse_RoutePHP_Socket(t *testing.T) {
	env := "AUTOBRR__PORT = \"{{inputs.port}}\"\n"
	told := env + "PHP_SOCKET = \"{{php_socket}}\"\nPHP_PROXY = \"{{proxy_user}}\"\n"

	_, err := Parse(toFS(routedPHP(t, env, told)))
	require.NoError(t, err)

	_, err = Parse(toFS(routed(t, env, told)))
	require.ErrorContains(t, err, "unknown variable 'proxy_user'")
}

// The proxy and PHP-FPM name each script by its path on the machine, which
// a container does not have.
func TestParse_RoutePHP_Image(t *testing.T) {
	files := newImageFS(t)
	files["recipe.toml"] += "\n[route]\n\n[route.php]\nroot = \"{{files}}/www\"\n"

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "route.php does not go with source.image")
}

// The directory of a download is a variable beside the one of its
// executables, wherever that one is.
func TestParse_Files(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr --config={{config_dir}} --web={{files}}/web"`, 1)

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Contains(t, got.Variables(), VarFiles)

	// A path is the same for every source, and an image has no download.
	image := newImageFS(t)
	image["recipe.toml"] = strings.Replace(image["recipe.toml"], `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/{{files}}"`, 1)

	_, err = Parse(toFS(image))
	require.ErrorContains(t, err, "variable 'files' is the directory of a download, which an install from the image does not have")
}

// A PHP route's app is up once PHP-FPM listens for the proxy, so its health
// check can be that socket, which no other recipe has.
func TestParse_RoutePHP_Health(t *testing.T) {
	health := "[health]\nhttp = \"/api/healthz/liveness\"\nport = \"{{inputs.port}}\"\n"

	for _, socket := range []string{"{{php_socket}}", "{{ php_socket }}", "{{config_dir}}/php.sock"} {
		got, err := Parse(toFS(routedPHP(t, health, "[health]\nsocket = \""+socket+"\"\n")))
		require.NoError(t, err, socket)
		assert.Equal(t, socket, got.Health.Socket)
	}

	for _, socket := range []string{"{{php_socket}}/x", "{{php_socket}}.old", "/run/brrito-autobrr/php.sock"} {
		_, err := Parse(toFS(routedPHP(t, health, "[health]\nsocket = \""+socket+"\"\n")))
		require.ErrorContains(t, err, "health socket '"+socket+"': path must start with {{config_dir}}", socket)
	}

	_, err := Parse(toFS(routed(t, health, "[health]\nsocket = \"{{php_socket}}\"\n")))
	require.ErrorContains(t, err, "health socket '{{php_socket}}': path must start with {{config_dir}}")
}

// A download a route serves as a directory can hold no program, where the
// release's PHP-FPM runs it. Any other download has one.
func TestParse_RoutePHP_NoBins(t *testing.T) {
	const bins = `bins = ["autobrr", "autobrrctl"]`

	files := routedPHP(t, bins, "bins = []", `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "/usr/sbin/php-fpm --fpm-config {{config_dir}}/fpm.conf"`)

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Empty(t, got.Source.Prebuilt.Bins)

	files = newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], bins, "bins = []", 1)

	_, err = Parse(toFS(files))
	require.ErrorContains(t, err, "source.prebuilt lists no bins")
}

// An app with no login of its own keeps the proxy's on every path.
func TestParse_Route_RequireAuth(t *testing.T) {
	got, err := Parse(toFS(routedPHP(t, "[route]\n", "[route]\nrequire_auth = true\n")))
	require.NoError(t, err)
	assert.True(t, got.Route.RequireAuth)

	got, err = Parse(toFS(routed(t, testRoutePort, testRoutePort+"require_auth = true\n")))
	require.NoError(t, err)
	assert.True(t, got.Route.RequireAuth)

	got, err = Parse(toFS(routed(t)))
	require.NoError(t, err)
	assert.False(t, got.Route.RequireAuth)

	_, err = Parse(toFS(routed(t, testRoutePort, testRoutePort+"require_auth = true\nskip_auth = [\"/api\"]\n")))
	require.ErrorContains(t, err, "route require_auth does not go with skip_auth: the app has no login of its own to guard a path with")
}
