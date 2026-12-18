package recipe

import (
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/secret"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routed returns the test recipe with a route on its port, and edits made to
// its recipe.toml after that.
func routed(t *testing.T, edits ...string) map[string]string {
	t.Helper()

	require.Zero(t, len(edits)%2, "edits come in pairs")

	files := newTestFS()
	files["recipe.toml"] += "\n[route]\nport = \"{{inputs.port}}\"\n"

	for pair := range slices.Chunk(edits, 2) {
		require.Contains(t, files["recipe.toml"], pair[0], "the test recipe changed and this case no longer breaks it")

		files["recipe.toml"] = strings.Replace(files["recipe.toml"], pair[0], pair[1], 1)
	}

	return files
}

func TestParse_Route(t *testing.T) {
	got, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)
	assert.Nil(t, got.Route)
	assert.NotContains(t, got.Variables(), VarBaseURL)
	assert.Empty(t, got.Needs(""))

	got, err = Parse(toFS(routed(t)))
	require.NoError(t, err)
	assert.Equal(t, &Route{Port: "{{inputs.port}}"}, got.Route)
	assert.Contains(t, got.Variables(), VarBaseURL)

	// An app that answers at the root has the proxy strip its base URL.
	got, err = Parse(toFS(routed(t, "[route]\n", "[route]\nstrip = true\n")))
	require.NoError(t, err)
	assert.Equal(t, &Route{Port: "{{inputs.port}}", Strip: true}, got.Route)

	// What the app guards with a key of its own skips the proxy's login.
	got, err = Parse(toFS(routed(t, "[route]\n", "[route]\nskip_auth = [\"/api\", \"/feed/v3.1\"]\n")))
	require.NoError(t, err)
	assert.Equal(t, []string{"/api", "/feed/v3.1"}, got.Route.SkipAuth)

	// An app with an HTTP login of its own has none of the proxy's, and a
	// check of it counts the 401 it answers.
	got, err = Parse(toFS(routed(t, "[route]\n", "[route]\nown_login = true\n", "[health]\n", "[health]\nlogin = true\n")))
	require.NoError(t, err)
	assert.True(t, got.Route.OwnLogin)
	assert.True(t, got.Health.Login)

	got, err = Parse(toFS(routed(t)))
	require.NoError(t, err)

	// A proxy that is applied first routes the app in the same apply. The
	// app runs without one, so it requires none.
	assert.Equal(t, []string{CapabilityProxy}, got.Needs(""))
	assert.Empty(t, got.Requires)
}

// The app is told its base URL where brrito writes on every apply: the
// service, a managed file and the health check.
func TestParse_Route_BaseURL(t *testing.T) {
	files := routed(t,
		`exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr --config={{config_dir}} --base-url={{base_url}}/"`,
		`http = "/api/healthz/liveness"`, `http = "{{base_url}}/api/healthz/liveness"`,
		`mode     = "seed"`, `mode     = "managed"`,
	)
	files["templates/config.toml"] += "baseUrl = \"{{base_url}}/\"\nroutePath = \"{{route_path}}\"\n"

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, "{{base_url}}/api/healthz/liveness", got.Health.HTTP)
	assert.Subset(t, got.Variables(), []string{VarBaseURL, VarRoutePath})

	// The braces take spaces there as they do in any template.
	spaced := routed(t, `http = "/api/healthz/liveness"`, `http = "{{ base_url }}/api/healthz/liveness"`)

	got, err = Parse(toFS(spaced))
	require.NoError(t, err)
	assert.Equal(t, "{{ base_url }}/api/healthz/liveness", got.Health.HTTP)

	// A recipe that requires the proxy as well names it once.
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "\n[inputs.host]", "\nrequires = [\"proxy\", \"dns\"]\n\n[inputs.host]", 1)

	got, err = Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, []string{"proxy", "dns"}, got.Needs(""))

	// What it needs is never written into what it requires, which is what
	// the engine refuses an install for.
	got.Requires = append(make([]string, 0, 4), "dns")
	assert.Equal(t, []string{"dns", "proxy"}, got.Needs(""))
	assert.Equal(t, []string{"dns"}, got.Requires)
	assert.Equal(t, []string{"dns", "x"}, append(got.Requires, "x"))
	assert.Equal(t, []string{"dns", "proxy"}, got.Needs(""))
}

func TestParse_Route_Errors(t *testing.T) {
	tests := []struct {
		name string
		// files returns the recipe's files.
		files   func(t *testing.T) map[string]string
		wantErr string
	}{
		{
			name: "no_port",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[route]\nport = \"{{inputs.port}}\"\n", "[route]\n")
			},
			wantErr: "route port '' must be one port input, such as {{inputs.port}}",
		},
		{
			name: "a_fixed_port",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[route]\nport = \"{{inputs.port}}\"", "[route]\nport = \"7474\"")
			},
			wantErr: "route port '7474' must be one port input",
		},
		{
			name: "an_input_that_is_no_port",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[route]\nport = \"{{inputs.port}}\"", "[route]\nport = \"{{inputs.host}}\"")
			},
			wantErr: "route port uses input 'host', which is a string and not a port",
		},
		{
			name: "an_input_the_recipe_lacks",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[route]\nport = \"{{inputs.port}}\"", "[route]\nport = \"{{inputs.web}}\"")
			},
			wantErr: "route port uses input 'web', which the recipe does not declare",
		},
		{
			name: "more_than_the_input",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[route]\nport = \"{{inputs.port}}\"", "[route]\nport = \"1{{inputs.port}}\"")
			},
			wantErr: "route port '1{{inputs.port}}' must be one port input",
		},
		{
			// brrito asks the app on its own port, where a stripped base
			// URL never was part of the path.
			name: "health_under_a_base_url_the_route_strips",
			files: func(t *testing.T) map[string]string {
				return routed(t,
					"[route]\n", "[route]\nstrip = true\n",
					`http = "/api/healthz/liveness"`, `http = "{{base_url}}/api/healthz/liveness"`,
				)
			},
			wantErr: "health http '{{base_url}}/api/healthz/liveness' starts with {{base_url}}, and the route strips it",
		},
		{
			name: "strip_that_is_no_boolean",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[route]\n", "[route]\nstrip = \"yes\"\n")
			},
			wantErr: "cannot decode TOML string into struct field recipe.Route.Strip of type bool",
		},
		{
			name: "an_unknown_key",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[route]\n", "[route]\nhost = \"autobrr.example.com\"\n")
			},
			wantErr: "could not parse recipe.toml: unknown key",
		},
		{
			name: "an_input_named_as_the_setting",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[inputs.host]", "[inputs.basic_auth]\ntype = \"string\"\ndefault = \"true\"\n\n[inputs.host]")
			},
			wantErr: "input 'basic_auth' has the name of the setting every app with a route takes",
		},
		{
			name: "no_service",
			files: func(t *testing.T) map[string]string {
				files := routed(t)
				head, _, ok := strings.Cut(files["recipe.toml"], "[service]")
				require.True(t, ok)

				files["recipe.toml"] = head + "[route]\nport = \"{{inputs.port}}\"\n"

				return files
			},
			wantErr: "route needs a service to reach",
		},
		{
			name: "base_url_in_a_seeded_file",
			files: func(t *testing.T) map[string]string {
				files := routed(t)
				files["templates/config.toml"] += "baseUrl = \"{{base_url}}/\"\n"

				return files
			},
			wantErr: "file '{{config_dir}}/config.toml' is seeded and uses {{base_url}}, which changes after the file is written: set it in the service's env or in a managed file",
		},
		{
			name: "route_path_in_a_seeded_file",
			files: func(t *testing.T) map[string]string {
				files := routed(t)
				files["templates/config.toml"] += "baseUrl = \"{{route_path}}\"\n"

				return files
			},
			wantErr: "file '{{config_dir}}/config.toml' is seeded and uses {{route_path}}, which changes after the file is written",
		},
		{
			name: "route_path_in_the_path_of_a_dir",
			files: func(t *testing.T) map[string]string {
				return routed(t, `path = "{{config_dir}}"`, `path = "{{config_dir}}/logs{{route_path}}"`)
			},
			wantErr: "path uses {{route_path}}, which changes when a proxy comes or goes",
		},
		{
			name: "route_path_without_a_route",
			files: func(t *testing.T) map[string]string {
				files := newTestFS()
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr --base-url={{route_path}}"`, 1)

				return files
			},
			wantErr: "service exec: unknown variable 'route_path'",
		},
		{
			name: "health_under_route_path",
			files: func(t *testing.T) map[string]string {
				return routed(t, `http = "/api/healthz/liveness"`, `http = "{{route_path}}api/healthz/liveness"`)
			},
			wantErr: "health http '{{route_path}}api/healthz/liveness' must be a path that starts with /",
		},
		{
			name: "base_url_without_a_route",
			files: func(t *testing.T) map[string]string {
				files := newTestFS()
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr --base-url={{base_url}}"`, 1)

				return files
			},
			wantErr: "service exec: unknown variable 'base_url'",
		},
		{
			name: "health_under_base_url_without_a_route",
			files: func(t *testing.T) map[string]string {
				files := newTestFS()
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], `http = "/api/healthz/liveness"`, `http = "{{base_url}}/api/healthz/liveness"`, 1)

				return files
			},
			wantErr: "health http '{{base_url}}/api/healthz/liveness' must be a path that starts with /",
		},
		{
			name: "health_with_base_url_inside",
			files: func(t *testing.T) map[string]string {
				return routed(t, `http = "/api/healthz/liveness"`, `http = "/api{{base_url}}/healthz"`)
			},
			wantErr: "health http '/api{{base_url}}/healthz' must be a plain path after a leading {{base_url}}: no other variable and no spaces",
		},
		{
			name: "health_that_is_base_url_alone",
			files: func(t *testing.T) map[string]string {
				return routed(t, `http = "/api/healthz/liveness"`, `http = "{{base_url}}"`)
			},
			wantErr: "health http '{{base_url}}' must be a path that starts with /",
		},
		{
			name: "health_with_base_url_twice",
			files: func(t *testing.T) map[string]string {
				return routed(t, `http = "/api/healthz/liveness"`, `http = "{{base_url}}{{base_url}}/healthz"`)
			},
			wantErr: "health http '{{base_url}}{{base_url}}/healthz' must be a path that starts with /",
		},
		{
			// A route that strips has no base URL to lead the path, so the
			// error names none.
			name: "health_with_a_space_under_a_route_that_strips",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[route]\n", "[route]\nstrip = true\n", `http = "/api/healthz/liveness"`, `http = "/a b"`)
			},
			wantErr: "health http '/a b' must be a plain path: no variables and no spaces",
		},
		{
			name: "a_variant_named_as_the_setting",
			files: func(t *testing.T) map[string]string {
				return routed(t, "[inputs.host]", "[variants.basic_auth]\nvalues = [\"true\", \"false\"]\ndefault = \"true\"\n\n[inputs.host]")
			},
			wantErr: "variant 'basic_auth' has the name of the setting every app with a route takes",
		},
		{
			// A path stays where it is, and the base URL does not.
			name: "base_url_in_the_path_of_a_dir",
			files: func(t *testing.T) map[string]string {
				return routed(t, `path = "{{config_dir}}"`, `path = "{{config_dir}}/logs{{base_url}}"`)
			},
			wantErr: "path uses {{base_url}}, which changes when a proxy comes or goes",
		},
		{
			name: "base_url_in_the_path_of_a_file",
			files: func(t *testing.T) map[string]string {
				return routed(t, `path     = "{{config_dir}}/config.toml"`, `path     = "{{config_dir}}/{{ base_url }}"`)
			},
			wantErr: "path uses {{base_url}}, which changes when a proxy comes or goes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(toFS(tt.files(t)))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// testProxyRecipe is the package recipe as the machine's proxy.
const testProxyRecipe = `schema      = 1
name        = "nginx"
description = "Web server and reverse proxy"
provides    = ["proxy"]

[inputs.user]
type    = "string"
default = "brrito"

[secrets.password]
form = "bcrypt"

[source]
default = "package"

[source.package]
name = "nginx"

[service]
unit = "nginx.service"

[proxy]
type = "nginx"
`

// A path that skips the login goes into the proxy's config, so it is a plain
// path and nothing nginx reads as more.
func TestParse_Route_SkipAuth_Errors(t *testing.T) {
	const wantErr = "must be a path such as /api, of letters, digits and . _ -, with no slash at its end"

	for name, path := range map[string]string{
		"empty":          "",
		"the_whole":      "/",
		"no_slash_ahead": "api",
		"a_slash_after":  "/api/",
		"two_slashes":    "/api//v3",
		"a_way_up":       "/api/../login",
		"a_dot":          "/api/.",
		"a_dot_ahead":    "/.well-known",
		"a_pattern":      "/api.*",
		"a_brace":        "/api {",
		"a_space":        "/a pi",
		"a_variable":     "/{{instance}}",
		"a_semicolon":    "/api;",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(toFS(routed(t, "[route]\n", "[route]\nskip_auth = ['"+path+"']\n")))
			require.ErrorContains(t, err, "route skip_auth '"+path+"' "+wantErr)
		})
	}

	_, err := Parse(toFS(routed(t, "[route]\n", "[route]\nskip_auth = [\"/api\", \"/feed\", \"/api\"]\n")))
	require.ErrorContains(t, err, "route skip_auth lists '/api' twice")

	_, err = Parse(toFS(routed(t, "[route]\n", "[route]\nown_login = true\nskip_auth = [\"/api\"]\n")))
	require.ErrorContains(t, err, "route has own_login, and so no login of the proxy for skip_auth to leave out")

	_, err = Parse(toFS(routed(t, "[route]\n", "[route]\nown_login = true\nrequire_auth = true\n")))
	require.ErrorContains(t, err, "route has own_login and require_auth")
}

func TestParse_Proxy(t *testing.T) {
	got, err := Parse(toFS(map[string]string{"recipe.toml": testProxyRecipe}))
	require.NoError(t, err)

	assert.True(t, got.Machine())
	assert.Equal(t, &Proxy{Type: ProxyNginx}, got.Proxy)
	assert.Equal(t, []string{"proxy"}, got.Provides)
	assert.Equal(t, secret.FormBcrypt, got.Secrets["password"].Form)

	// The login is all it can be set, and it has nothing of an owner.
	assert.Equal(t, []string{"instance", "inputs.user", "secrets.password"}, got.Variables())
	assert.Empty(t, got.Needs(""))
}

func TestParse_Proxy_Errors(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{name: "the_table_without_provides", from: "provides    = [\"proxy\"]\n", to: "", wantErr: "proxy needs provides to name 'proxy'"},
		{name: "another_type", from: `type = "nginx"`, to: `type = "traefik"`, wantErr: "invalid proxy type 'traefik': must be nginx or caddy"},
		{name: "the_type_of_a_download", from: `type = "nginx"`, to: `type = "caddy"`, wantErr: "proxy of type caddy needs a [user] and a service with reload and notify"},
		{name: "no_type", from: `type = "nginx"`, to: "", wantErr: "invalid proxy type '': must be nginx or caddy"},
		{name: "no_unit", from: "[service]\nunit = \"nginx.service\"\n", to: "", wantErr: "proxy needs source.package and the unit its package ships, which brrito reloads"},
		{name: "no_user", from: "[inputs.user]\ntype    = \"string\"\ndefault = \"brrito\"\n", to: "", wantErr: "proxy needs a string input 'user', the user of the login in front of the routes"},
		{name: "a_user_that_is_a_port", from: "type    = \"string\"\ndefault = \"brrito\"", to: `type = "port"`, wantErr: "proxy needs a string input 'user'"},
		{name: "no_password", from: "[secrets.password]\nform = \"bcrypt\"\n", to: "", wantErr: "proxy needs a secret 'password' of form bcrypt, the password of the login in front of the routes"},
		{name: "a_plain_password", from: `form = "bcrypt"`, to: `form = "plain"`, wantErr: "proxy needs a secret 'password' of form bcrypt"},
		{name: "a_variant", from: "[source]", to: "[variants.flavor]\nvalues = [\"core\", \"full\"]\ndefault = \"core\"\n\n[source]", wantErr: "source.package does not go with variants"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Contains(t, testProxyRecipe, tt.from, "the test recipe changed and this case no longer breaks it")

			_, err := Parse(toFS(map[string]string{"recipe.toml": strings.Replace(testProxyRecipe, tt.from, tt.to, 1)}))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// testTLSInputs are what a proxy that can serve https has on top.
const testTLSInputs = `
[inputs.domain]
type    = "string"
default = ""

[inputs.email]
type    = "string"
default = ""

[inputs.acme_server]
type    = "string"
default = "https://acme.example.com/directory"

[inputs.https_redirect]
type    = "string"
default = "true"
`

func TestParse_Proxy_TLS(t *testing.T) {
	text := strings.Replace(testProxyRecipe, "[secrets.password]", testTLSInputs+"\n[secrets.password]", 1)

	got, err := Parse(toFS(map[string]string{"recipe.toml": text}))
	require.NoError(t, err)
	assert.Contains(t, got.Inputs, ProxyDomainInput)

	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{name: "no_email", from: "[inputs.email]\ntype    = \"string\"\ndefault = \"\"\n", to: "", wantErr: "proxy with an input 'domain' needs a string input 'email'"},
		{name: "no_server", from: "[inputs.acme_server]\ntype    = \"string\"\ndefault = \"https://acme.example.com/directory\"\n", to: "", wantErr: "proxy with an input 'domain' needs a string input 'acme_server'"},
		{name: "no_redirect", from: "[inputs.https_redirect]\ntype    = \"string\"\ndefault = \"true\"\n", to: "", wantErr: "proxy with an input 'domain' needs a string input 'https_redirect'"},
		{name: "a_domain_that_is_a_port", from: "[inputs.domain]\ntype    = \"string\"\ndefault = \"\"", to: "[inputs.domain]\ntype = \"port\"", wantErr: "proxy with an input 'domain' needs a string input 'domain'"},
		{name: "a_server_without_a_default", from: `default = "https://acme.example.com/directory"`, to: `default = ""`, wantErr: "proxy input 'acme_server' needs a default, the certificate authority brrito asks"},
		{name: "a_redirect_that_is_neither", from: `default = "true"`, to: `default = "yes"`, wantErr: "proxy input 'https_redirect' needs the default true or false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Contains(t, text, tt.from, "the test recipe changed and this case no longer breaks it")

			_, err := Parse(toFS(map[string]string{"recipe.toml": strings.Replace(text, tt.from, tt.to, 1)}))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// Inputs and secrets stay refused for an app from a package that is no proxy.
func TestParse_Package_NoProxy(t *testing.T) {
	files := newPackageFS()
	files["recipe.toml"] += "\n[inputs.user]\ntype = \"string\"\ndefault = \"brrito\"\n"

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "source.package does not go with inputs")

	// One that says it provides the proxy says which kind.
	files = newPackageFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "description =", "provides = [\"proxy\"]\ndescription =", 1)

	_, err = Parse(toFS(files))
	require.ErrorContains(t, err, "provides 'proxy' and has no [proxy] table to say which kind")

	files = newPackageFS()
	files["recipe.toml"] += "\n[secrets.password]\nform = \"bcrypt\"\n"

	_, err = Parse(toFS(files))
	require.ErrorContains(t, err, "source.package does not go with secrets")
}

// A proxy is the machine's, and an app with a route is a user's.
func TestParse_Proxy_OwnedApp(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "\n[inputs.host]", "\nprovides = [\"proxy\"]\n\n[inputs.host]", 1) + "\n[proxy]\ntype = \"nginx\"\n"

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "proxy needs source.package and the unit its package ships")

	_, err = Parse(toFS(map[string]string{"recipe.toml": testProxyRecipe + "\n[route]\nport = \"{{inputs.user}}\"\n"}))
	require.ErrorContains(t, err, "source.package does not go with a route")
}
