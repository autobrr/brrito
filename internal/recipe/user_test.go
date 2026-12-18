package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testUserRecipe is a proxy that brrito downloads, and that runs as a user of
// its own.
const testUserRecipe = `schema      = 1
name        = "caddy"
description = "Web server and reverse proxy"
homepage    = "https://caddyserver.com"
provides    = ["proxy"]

[inputs.user]
type    = "string"
default = "brrito"

[secrets.password]
form = "bcrypt"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["caddy"]

[user]
name = "caddy"
home = "/var/lib/caddy"

[service]
exec         = "{{bin}}/caddy run --config /etc/caddy/Caddyfile"
reload       = "{{bin}}/caddy reload --config /etc/caddy/Caddyfile --force"
notify       = true
capabilities = ["CAP_NET_BIND_SERVICE"]

[proxy]
type = "caddy"
`

const testUserLock = `schema = 1

[[version]]
version = "2.11.9"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/caddy_2.11.9_linux_amd64.tar.gz"
sha256 = "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420"
`

func newUserFS() map[string]string {
	return map[string]string{"recipe.toml": testUserRecipe, "versions.lock": testUserLock}
}

func TestParse_User(t *testing.T) {
	got, err := Parse(toFS(newUserFS()))
	require.NoError(t, err)

	// It is the machine's, as an app from a package is, and a download, as
	// an owner's app is.
	assert.True(t, got.Machine())
	assert.False(t, got.Packaged())
	assert.Equal(t, &User{Name: "caddy", Home: "/var/lib/caddy"}, got.User)
	assert.Equal(t, &Proxy{Type: ProxyCaddy}, got.Proxy)
	assert.Equal(t, &Service{
		Exec:         "{{bin}}/caddy run --config /etc/caddy/Caddyfile",
		Reload:       "{{bin}}/caddy reload --config /etc/caddy/Caddyfile --force",
		Notify:       true,
		Capabilities: []string{"CAP_NET_BIND_SERVICE"},
	}, got.Service)

	newest, ok := got.Lock.Newest(SourcePrebuilt, "amd64", nil)
	require.True(t, ok)
	assert.Equal(t, "2.11.9", newest.Version)

	// It has what a download brings, and nothing of an owner.
	assert.Equal(t, []string{"instance", "bin", "files", "version", "inputs.user", "secrets.password"}, got.Variables())
}

func TestParse_User_Errors(t *testing.T) {
	const userTable = "[user]\nname = \"caddy\"\nhome = \"/var/lib/caddy\"\n"

	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{name: "no_lock", wantErr: "versions.lock"},
		{name: "no_name", from: `name = "caddy"` + "\nhome", to: "home", wantErr: "invalid user name ''"},
		{name: "root", from: `name = "caddy"` + "\nhome", to: `name = "root"` + "\nhome", wantErr: "invalid user name 'root': must be a lowercase letter, then lowercase letters, digits and hyphens, at most 31 characters, and not root"},
		{name: "a_name_that_is_an_option", from: `name = "caddy"` + "\nhome", to: `name = "-o"` + "\nhome", wantErr: "invalid user name '-o'"},
		{name: "a_name_with_a_colon", from: `name = "caddy"` + "\nhome", to: `name = "a:b"` + "\nhome", wantErr: "invalid user name 'a:b'"},
		{name: "no_home", from: "home = \"/var/lib/caddy\"\n", to: "", wantErr: "invalid user home '': must be a directory of the app's own in /var/lib, such as /var/lib/caddy"},
		{name: "a_home_of_a_person", from: `home = "/var/lib/caddy"`, to: `home = "/home/caddy"`, wantErr: "invalid user home '/home/caddy'"},
		{name: "a_home_that_is_var_lib", from: `home = "/var/lib/caddy"`, to: `home = "/var/lib"`, wantErr: "invalid user home '/var/lib'"},
		{name: "a_home_below_another", from: `home = "/var/lib/caddy"`, to: `home = "/var/lib/caddy/data"`, wantErr: "invalid user home '/var/lib/caddy/data'"},
		{name: "a_home_that_leads_up", from: `home = "/var/lib/caddy"`, to: `home = "/var/lib/.."`, wantErr: "invalid user home '/var/lib/..'"},
		{name: "the_home_of_brrito", from: `home = "/var/lib/caddy"`, to: `home = "/var/lib/brrito"`, wantErr: "invalid user home '/var/lib/brrito'"},
		{name: "a_home_with_a_variable", from: `home = "/var/lib/caddy"`, to: `home = "/var/lib/{{instance}}"`, wantErr: "invalid user home '/var/lib/{{instance}}'"},
		{name: "a_package", from: "default = \"prebuilt\"\n\n[source.prebuilt]\nbins = [\"caddy\"]\n", to: "default = \"package\"\n\n[source.package]\nname = \"caddy\"\n", wantErr: "user does not go with source.package, whose package brings its own user"},
		{name: "a_variant", from: "[source]", to: "[variants.flavor]\nvalues = [\"core\", \"full\"]\ndefault = \"core\"\n\n[source]", wantErr: "user does not go with variants: the app has no owner, and keeps what it writes in its user's home"},
		{name: "a_dir", from: "[service]", to: "[[dir]]\npath = \"{{config_dir}}\"\n\n[service]", wantErr: "user does not go with a dir"},
		{name: "data", from: "[service]", to: "[data]\nfiles = [\"{{config_dir}}/caddy.db\"]\n\n[service]", wantErr: "user does not go with data"},
		{name: "a_route", from: "[proxy]", to: "[route]\nport = \"{{inputs.port}}\"\n\n[proxy]", wantErr: "user does not go with a route: the app has no owner, and no proxy serves it"},
		{name: "an_owner_in_the_service", from: "{{bin}}/caddy run", to: "{{home}}/caddy run", wantErr: "service exec: unknown variable 'home'"},
		{name: "a_unit", from: "notify       = true", to: `unit = "caddy.service"`, wantErr: "service unit names the unit a package ships"},
		{name: "a_reload_of_two_lines", from: "caddy reload --config", to: `caddy reload\n--config`, wantErr: "service reload must be one line and not blank"},
		{name: "a_blank_reload", from: `"{{bin}}/caddy reload --config /etc/caddy/Caddyfile --force"`, to: `" "`, wantErr: "service reload must be one line and not blank"},
		{name: "a_secret_in_the_reload", from: "caddy reload --config", to: "caddy reload {{secrets.password}} --config", wantErr: "service reload: variable 'secrets.password' is a secret"},
		{name: "a_capability_brrito_does_not_give", from: `["CAP_NET_BIND_SERVICE"]`, to: `["CAP_SYS_ADMIN"]`, wantErr: "service capability 'CAP_SYS_ADMIN' is not one a recipe can give: CAP_NET_BIND_SERVICE"},
		{name: "a_capability_twice", from: `["CAP_NET_BIND_SERVICE"]`, to: `["CAP_NET_BIND_SERVICE", "CAP_NET_BIND_SERVICE"]`, wantErr: "service capabilities list 'CAP_NET_BIND_SERVICE' twice"},
		{name: "a_proxy_without_reload", from: "reload       = \"{{bin}}/caddy reload --config /etc/caddy/Caddyfile --force\"\n", to: "", wantErr: "proxy of type caddy needs a [user] and a service with reload and notify, which brrito has it read its config with"},
		{name: "a_proxy_without_notify", from: "notify       = true\n", to: "", wantErr: "proxy of type caddy needs a [user] and a service with reload and notify"},
		{name: "a_proxy_without_a_user", from: userTable, to: "", wantErr: "service capabilities are for an app with a [user] of its own"},
		{name: "the_proxy_of_a_package", from: `type = "caddy"`, to: `type = "nginx"`, wantErr: "proxy needs source.package and the unit its package ships"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newUserFS()

			if tt.name == "no_lock" {
				delete(files, "versions.lock")
			} else {
				require.Contains(t, testUserRecipe, tt.from, "the test recipe changed and this case no longer breaks it")
				files["recipe.toml"] = strings.Replace(testUserRecipe, tt.from, tt.to, 1)
			}

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// An owner's app is the owner's to run, and gets no part of root.
func TestParse_Service_OwnedApp(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(testRecipe, "[service]\n", "[service]\ncapabilities = [\"CAP_NET_BIND_SERVICE\"]\n", 1)

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "service capabilities are for an app with a [user] of its own")

	// It can say how it reads its config again, and that it tells systemd
	// when it is ready.
	files["recipe.toml"] = strings.Replace(testRecipe, "[service]\n", "[service]\nreload = \"{{bin}}/autobrr reload\"\nnotify = true\n", 1)

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, "{{bin}}/autobrr reload", got.Service.Reload)
	assert.True(t, got.Service.Notify)
}
