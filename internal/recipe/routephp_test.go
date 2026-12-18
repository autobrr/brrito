package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The health check of the test recipe, which asks the port a PHP route has
// PHP-FPM on.
const testHealth = "[health]\nhttp = \"/api/healthz/liveness\"\nport = \"{{inputs.port}}\"\n"

// routedPHP returns the test recipe with a route that serves a directory,
// and edits made to its recipe.toml after that. It has no health check: the
// route's port speaks FastCGI.
func routedPHP(t *testing.T, edits ...string) map[string]string {
	t.Helper()

	files := routed(t, append([]string{testHealth, ""}, edits...)...)
	files["recipe.toml"] += "\n[route.php]\nroot = \"{{files}}/www\"\n"

	return files
}

func TestParse_RoutePHP(t *testing.T) {
	got, err := Parse(toFS(routedPHP(t)))
	require.NoError(t, err)
	assert.Equal(t, &Route{Port: "{{inputs.port}}", PHP: &RoutePHP{Root: "{{files}}/www"}}, got.Route)

	// Its login, and the paths that skip it, are any route's.
	assert.Equal(t, []string{CapabilityProxy}, got.Needs(""))
	assert.Contains(t, got.Variables(), VarBaseURL)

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
}

func TestParse_RoutePHP_Root(t *testing.T) {
	for _, root := range []string{"{{files}}", "{{ files }}/www", "{{files}}/www/public_html", "{{config_dir}}/www", "{{files}}/ruTorrent-5.3.29"} {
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
		"{{inputs.host}}",
		"{{home}}/www",
		"{{bin}}",
		"{{base_url}}/www",
		"{{instance}}",
		"x{{files}}",
	} {
		files := routedPHP(t)
		files["recipe.toml"] = strings.Replace(files["recipe.toml"], `root = "{{files}}/www"`, `root = "`+root+`"`, 1)

		_, err := Parse(toFS(files))
		require.ErrorContains(t, err, "route.php root '"+root+"' must be {{files}} or {{config_dir}} and a plain path below it, such as {{files}}/www", root)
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

// The engine asks an app's health over HTTP, and the port of a PHP route
// is PHP-FPM's, which speaks FastCGI.
func TestParse_RoutePHP_Health(t *testing.T) {
	files := routed(t)
	files["recipe.toml"] += "\n[route.php]\nroot = \"{{files}}/www\"\n"

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "health asks the route's port over HTTP, and with route.php that port speaks FastCGI")

	// A health check on a port of the app's own is another matter.
	files = routedPHP(t,
		"[inputs.api_key]\n", "[inputs.status_port]\ntype = \"port\"\n\n[inputs.api_key]\n",
		"[route]\n", "[health]\nhttp = \"/status\"\nport = \"{{inputs.status_port}}\"\n\n[route]\n",
	)

	_, err = Parse(toFS(files))
	require.NoError(t, err)
}

// The proxy and PHP-FPM name each script by its path on the machine, which
// a container does not have.
func TestParse_RoutePHP_Image(t *testing.T) {
	files := newImageFS(t)
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], testHealth, "", 1)
	files["recipe.toml"] += "\n[route]\nport = \"{{inputs.port}}\"\n\n[route.php]\nroot = \"{{config_dir}}/www\"\n"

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
