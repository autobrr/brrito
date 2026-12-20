package catalog

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipe/upstream"
	"github.com/autobrr/brrito/internal/secret"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every recipe brrito ships has to load. This is the test that catches a broken
// recipe before a release does.
func TestNewCatalog_Shipped(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	list := c.List()
	require.NotEmpty(t, list)

	// An install that sets nothing has to work on both arches.
	for _, r := range list {
		// apt picks the build of an app that comes as a package.
		if r.Packaged() {
			continue
		}

		defaults := make(map[string]string, len(r.Variants))
		for name, variant := range r.Variants {
			defaults[name] = variant.Default
		}

		// The source is the recipe's default, which is the download for
		// every app but one that has none yet.
		for _, arch := range []string{"amd64", "arm64"} {
			_, ok := r.Lock.Newest(r.Source.Default, arch, defaults)
			assert.True(t, ok, "%s has no %s %s of its default variants", r.Name, arch, r.Source.Default)
		}
	}
}

// Each shipped recipe has a digest of its own, which state records, and a
// second load of the same tree gives the same one.
func TestNewCatalog_Shipped_Digest(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	again, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	seen := map[string]string{}

	for _, r := range c.List() {
		assert.Regexp(t, `^sha256:[0-9a-f]{64}$`, r.Digest, r.Name)

		other, ok := seen[r.Digest]
		assert.False(t, ok, "%s has the digest of %s", r.Name, other)
		seen[r.Digest] = r.Name

		same, err := again.FindByName(r.Name)
		require.NoError(t, err)
		assert.Equal(t, r.Digest, same.Digest, r.Name)

		if r.Packaged() {
			assert.Empty(t, r.Lock.Origin, r.Name)
		} else {
			assert.Equal(t, recipe.LockEmbedded, r.Lock.Origin, r.Name)
		}
	}
}

func TestCatalog_Autobrr(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("autobrr")
	require.NoError(t, err)

	values := map[string]string{
		recipe.VarBin:       "/var/lib/brrito/instances/ze0s/autobrr/current/bin",
		recipe.VarConfigDir: "/home/ze0s/.config/autobrr",
		recipe.VarOwner:     "ze0s",
		recipe.VarInstance:  "autobrr2",
		recipe.VarBaseURL:   "/autobrr2",
		recipe.VarRoutePath: "/autobrr2/",
		"inputs.host":       "0.0.0.0",
		"inputs.port":       "7475",
	}

	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/brrito/instances/ze0s/autobrr/current/bin/autobrr --config=/home/ze0s/.config/autobrr", exec)

	// Host and port reach autobrr through the service, which brrito rewrites
	// on every apply. The seeded config is written once, so it must not hold
	// them: a later change to an input would leave it behind.
	env := make(map[string]string, len(r.Service.Env))

	for name, text := range r.Service.Env {
		env[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	// So does the base URL, which changes when nginx comes or goes. autobrr
	// writes its links under it and answers at the root, so nginx strips it.
	assert.Equal(t, map[string]string{
		"AUTOBRR__HOST":     "0.0.0.0",
		"AUTOBRR__PORT":     "7475",
		"AUTOBRR__BASE_URL": "/autobrr2/",
	}, env)

	// Without nginx it is empty, which the engine leaves out of the
	// service: the base URL is then config.toml's, as it was before routes.
	values[recipe.VarBaseURL] = ""
	values[recipe.VarRoutePath] = ""

	base, err := recipe.Render(r.Service.Env["AUTOBRR__BASE_URL"], values)
	require.NoError(t, err)
	assert.Empty(t, base)

	assert.Equal(t, &recipe.Route{Port: "{{inputs.port}}", Strip: true}, r.Route)
	assert.Equal(t, "/api/healthz/liveness", r.Health.HTTP)
	assert.Equal(t, []string{recipe.CapabilityProxy}, r.Needs(""))
	assert.Empty(t, r.Requires, "autobrr runs without nginx")

	require.Len(t, r.Files, 1)
	assert.Equal(t, recipe.FileModeSeed, r.Files[0].Mode)

	config, err := recipe.Render(r.Templates[r.Files[0].Template], values)
	require.NoError(t, err)
	assert.Contains(t, config, "brrito install autobrr --owner ze0s --name autobrr2 --set port=7475\n")

	assert.NotRegexp(t, `(?mi)^\s*(host|port|baseUrl\w*)\s*=`, config)
}

func TestCatalog_FindByName_NotFound(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("no-such-app")
	assert.Nil(t, r)
	assert.ErrorIs(t, err, ErrNotFound)
}

const (
	testRecipe = `schema      = 1
name        = "tool"
description = "A program"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["tool"]
`
	testLock = `schema = 1

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/tool.tar.gz"
sha256 = "0000000000000000000000000000000000000000000000000000000000000000"
`
)

// sortedNames has more names than fit in a map's first group of eight. A
// smaller map is walked in the order its entries went in, from a random
// start, and a catalog that forgot to sort would pass now and then.
var sortedNames = []string{
	"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india",
	"juliett", "kilo", "lima", "mike", "november", "oscar", "papa", "quebec", "romeo",
}

// newTestRecipes returns a tree with one valid recipe per name.
func newTestRecipes(names ...string) fstest.MapFS {
	fsys := make(fstest.MapFS, 2*len(names))

	for _, name := range names {
		fsys[name+"/recipe.toml"] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(testRecipe, "tool", name))}
		fsys[name+"/versions.lock"] = &fstest.MapFile{Data: []byte(testLock)}
	}

	return fsys
}

func TestNewCatalog(t *testing.T) {
	tests := []struct {
		name    string
		fsys    fstest.MapFS
		want    []string
		wantErr string
	}{
		{
			name: "files_at_the_root_skipped",
			fsys: fstest.MapFS{
				"embed.go":           {Data: []byte("package recipes\n")},
				"tool/recipe.toml":   {Data: []byte(testRecipe)},
				"tool/versions.lock": {Data: []byte(testLock)},
			},
			want: []string{"tool"},
		},
		{
			name: "sorted",
			fsys: newTestRecipes(sortedNames...),
			want: sortedNames,
		},
		{
			// The shipped tree is embedded whole, with whatever else is in it.
			name: "dot_and_underscore_directories_skipped",
			fsys: fstest.MapFS{
				".idea/workspace.xml":   {Data: []byte("<project/>\n")},
				"_shared/notes.md":      {Data: []byte("notes\n")},
				"_draft/recipe.toml":    {Data: []byte("schema = 1\n")},
				"tool/recipe.toml":      {Data: []byte(testRecipe)},
				"tool/versions.lock":    {Data: []byte(testLock)},
				"tool/templates/.env":   {Data: []byte("PORT=1\n")},
				"tool/templates/_extra": {Data: []byte("extra\n")},
			},
			want: []string{"tool"},
		},
		{
			name: "empty",
			fsys: fstest.MapFS{},
		},
		{
			name: "name_differs_from_directory",
			fsys: fstest.MapFS{
				"other/recipe.toml":   {Data: []byte(testRecipe)},
				"other/versions.lock": {Data: []byte(testLock)},
			},
			wantErr: "could not load recipe other: its name is 'tool', which must match the directory",
		},
		{
			name: "broken_recipe_fails_the_catalog",
			fsys: fstest.MapFS{
				"tool/recipe.toml":     {Data: []byte(testRecipe)},
				"tool/versions.lock":   {Data: []byte(testLock)},
				"broken/recipe.toml":   {Data: []byte("schema = 1\n")},
				"broken/versions.lock": {Data: []byte(testLock)},
			},
			wantErr: "could not load recipe: broken",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := NewCatalog(tt.fsys)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, c)

				return
			}

			require.NoError(t, err)

			var names []string
			for _, r := range c.List() {
				names = append(names, r.Name)
			}

			assert.Equal(t, tt.want, names)
		})
	}
}

func TestCatalog_Qbittorrent(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("qbittorrent")
	require.NoError(t, err)

	// userdocs ships the program itself, with no archive around it.
	assert.Equal(t, recipe.FormatBinary, r.Source.Prebuilt.Format)

	// qBittorrent is told no base URL and answers at the root, so nginx
	// strips the base URL, and the health check stays where it was.
	assert.Equal(t, &recipe.Route{Port: "{{inputs.webui_port}}", Strip: true}, r.Route)
	assert.Equal(t, "/", r.Health.HTTP)
	assert.Empty(t, r.Requires, "qBittorrent runs without nginx")

	// Every version has a build of every libtorrent line on both arches,
	// so two instances can run side by side on any pair of them.
	for _, version := range r.Lock.Versions {
		for _, line := range r.Variants["libtorrent"].Values {
			for _, arch := range []string{"amd64", "arm64"} {
				_, ok := version.Artifact(arch, map[string]string{"libtorrent": line})
				assert.True(t, ok, "%s has no %s build on libtorrent %s", version.Version, arch, line)
			}
		}
	}

	// The config gets the hash of the web UI password, never the password.
	assert.Equal(t, secret.FormQBittorrentPBKDF2, r.Secrets["webui_password"].Form)

	values := map[string]string{
		recipe.VarOwner:          "ze0s",
		recipe.VarBin:            "/var/lib/brrito/instances/ze0s/qbittorrent/current/bin",
		recipe.VarConfigDir:      "/home/ze0s/.config/qbittorrent",
		"inputs.host":            "127.0.0.1",
		"inputs.webui_port":      "8080",
		"inputs.peer_port":       "10000",
		"secrets.webui_password": "c2FsdA==:a2V5",
	}

	// Both ports reach qBittorrent through the service, which brrito rewrites
	// on every apply.
	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/brrito/instances/ze0s/qbittorrent/current/bin/qbittorrent-nox --profile=/home/ze0s/.config/qbittorrent "+
		"--webui-port=8080 --torrenting-port=10000 --confirm-legal-notice", exec)

	// With --profile, qBittorrent reads its config from below the profile.
	require.Len(t, r.Files, 1)
	assert.Equal(t, "{{config_dir}}/qBittorrent/config/qBittorrent.conf", r.Files[0].Path)
	assert.Equal(t, recipe.FileModeSeed, r.Files[0].Mode)

	// QSettings reads each value with its quotes taken off. The hash
	// follows @ByteArray(, so its own start is no type.
	assert.Equal(t, recipe.FileFormatQtINI, r.Files[0].Format)

	config, err := recipe.RenderFile(r.Templates[r.Files[0].Template], r.Files[0].Format, values)
	require.NoError(t, err)
	assert.Equal(t, `[WebUI]
Address="127.0.0.1"
Username="ze0s"
Password_PBKDF2="@ByteArray(c2FsdA==:a2V5)"
HostHeaderValidation=false
ReverseProxySupportEnabled=true
TrustedReverseProxiesList=127.0.0.1
`, config)
}

func TestCatalog_Sonarr(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("sonarr")
	require.NoError(t, err)

	values := map[string]string{
		recipe.VarBin:            "/var/lib/brrito/instances/ze0s/sonarr/current/bin",
		recipe.VarConfigDir:      "/home/ze0s/.config/sonarr",
		recipe.VarOwner:          "ze0s",
		recipe.VarInstance:       "sonarr2",
		recipe.VarBaseURL:        "/sonarr2",
		recipe.VarRoutePath:      "/sonarr2/",
		"inputs.host":            "0.0.0.0",
		"inputs.port":            "8990",
		"secrets.api_key":        "<key from a file & more>",
		"secrets.webui_password": "pass\"word",
	}

	// Sonarr exits on an error it cannot get past, so that systemd starts it
	// again, instead of waiting without listening.
	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/brrito/instances/ze0s/sonarr/current/bin/Sonarr -nobrowser -exitimmediately -data=/home/ze0s/.config/sonarr", exec)

	// Host, port and the updater reach Sonarr through the service, which brrito
	// rewrites on every apply, and win over what config.xml says.
	env := make(map[string]string, len(r.Service.Env))

	for name, text := range r.Service.Env {
		env[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{
		"SONARR__SERVER__BINDADDRESS":   "0.0.0.0",
		"SONARR__SERVER__PORT":          "8990",
		"SONARR__SERVER__URLBASE":       "/sonarr2",
		"SONARR__UPDATE__MECHANISM":     "External",
		"SONARR__UPDATE__AUTOMATICALLY": "false",
	}, env)

	// Behind nginx Sonarr answers under its URL base, health check included,
	// and its API and calendar feed take the key with no login of nginx.
	health, err := recipe.Render(r.Health.HTTP, values)
	require.NoError(t, err)
	assert.Equal(t, "/sonarr2/ping", health)
	assert.Equal(t, &recipe.Route{Port: "{{inputs.port}}", SkipAuth: []string{"/api", "/feed"}}, r.Route)
	assert.Empty(t, r.Requires, "Sonarr runs without nginx")

	// The seeded config holds the key, turns the login form on, and holds
	// the web UI's first user, escaped, since a secret picked by hand can
	// hold any character.
	require.Len(t, r.Files, 1)
	assert.Equal(t, recipe.FileModeSeed, r.Files[0].Mode)
	assert.Equal(t, recipe.FileFormatXML, r.Files[0].Format)

	config, err := recipe.RenderFile(r.Templates[r.Files[0].Template], r.Files[0].Format, values)
	require.NoError(t, err)
	assert.Equal(t, `<Config>
  <ApiKey>&lt;key from a file &amp; more&gt;</ApiKey>
  <AuthenticationMethod>Forms</AuthenticationMethod>
  <Username>ze0s</Username>
  <Password>pass&#34;word</Password>
</Config>
`, config)
}

func TestCatalog_Radarr(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("radarr")
	require.NoError(t, err)

	values := map[string]string{
		recipe.VarBin:            "/var/lib/brrito/instances/ze0s/radarr/current/bin",
		recipe.VarConfigDir:      "/home/ze0s/.config/radarr",
		recipe.VarOwner:          "ze0s",
		recipe.VarInstance:       "radarr2",
		recipe.VarBaseURL:        "/radarr2",
		recipe.VarRoutePath:      "/radarr2/",
		"inputs.host":            "0.0.0.0",
		"inputs.port":            "7879",
		"secrets.api_key":        "<key from a file & more>",
		"secrets.webui_password": "pass\"word",
	}

	// Radarr exits on an error it cannot get past, so that systemd starts it
	// again, instead of waiting without listening.
	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/brrito/instances/ze0s/radarr/current/bin/Radarr -nobrowser -exitimmediately -data=/home/ze0s/.config/radarr", exec)

	// Host, port and the updater reach Radarr through the service, which brrito
	// rewrites on every apply, and win over what config.xml says.
	env := make(map[string]string, len(r.Service.Env))

	for name, text := range r.Service.Env {
		env[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{
		"RADARR__SERVER__BINDADDRESS":   "0.0.0.0",
		"RADARR__SERVER__PORT":          "7879",
		"RADARR__SERVER__URLBASE":       "/radarr2",
		"RADARR__UPDATE__MECHANISM":     "External",
		"RADARR__UPDATE__AUTOMATICALLY": "false",
	}, env)

	// Behind nginx Radarr answers under its URL base, health check included,
	// and its API and calendar feed take the key with no login of nginx.
	health, err := recipe.Render(r.Health.HTTP, values)
	require.NoError(t, err)
	assert.Equal(t, "/radarr2/ping", health)
	assert.Equal(t, &recipe.Route{Port: "{{inputs.port}}", SkipAuth: []string{"/api", "/feed"}}, r.Route)
	assert.Empty(t, r.Requires, "Radarr runs without nginx")

	// The seeded config holds the key, turns the login form on, and holds
	// the web UI's first user, escaped, since a secret picked by hand can
	// hold any character.
	require.Len(t, r.Files, 1)
	assert.Equal(t, recipe.FileModeSeed, r.Files[0].Mode)
	assert.Equal(t, recipe.FileFormatXML, r.Files[0].Format)

	config, err := recipe.RenderFile(r.Templates[r.Files[0].Template], r.Files[0].Format, values)
	require.NoError(t, err)
	assert.Equal(t, `<Config>
  <ApiKey>&lt;key from a file &amp; more&gt;</ApiKey>
  <AuthenticationMethod>Forms</AuthenticationMethod>
  <Username>ze0s</Username>
  <Password>pass&#34;word</Password>
</Config>
`, config)
}

func TestCatalog_Qui(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("qui")
	require.NoError(t, err)

	values := map[string]string{
		recipe.VarBin:            "/var/lib/brrito/instances/ze0s/qui/current/bin",
		recipe.VarConfigDir:      "/home/ze0s/.config/qui",
		recipe.VarOwner:          "ze0s",
		recipe.VarInstance:       "qui2",
		recipe.VarBaseURL:        "/qui2",
		recipe.VarRoutePath:      "/qui2/",
		"inputs.host":            "0.0.0.0",
		"inputs.port":            "7477",
		"secrets.session_secret": "a \"secret\" \\ picked by hand",
	}

	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/brrito/instances/ze0s/qui/current/bin/qui serve --config-dir=/home/ze0s/.config/qui", exec)

	// Host, port and the updater reach qui through the service, which brrito
	// rewrites on every apply, and win over what config.toml says.
	env := make(map[string]string, len(r.Service.Env))

	for name, text := range r.Service.Env {
		env[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{
		"QUI__HOST":                "0.0.0.0",
		"QUI__PORT":                "7477",
		"QUI__BASE_URL":            "/qui2/",
		"QUI__CHECK_FOR_UPDATES":   "false",
		"QUI__DISABLE_SELF_UPDATE": "true",
	}, env)

	// Behind nginx qui answers under its base URL, with the login of nginx
	// in front of all of it. Its health stays at the root: under the base
	// URL every path gets the web UI's page.
	assert.Equal(t, "/health", r.Health.HTTP)
	assert.Equal(t, &recipe.Route{Port: "{{inputs.port}}"}, r.Route)
	assert.Empty(t, r.Requires, "qui runs without nginx")

	// qui warns about a session secret under 32 characters.
	require.NotNil(t, r.Secrets["session_secret"].Length)
	assert.Equal(t, 64, *r.Secrets["session_secret"].Length)

	// The seeded config holds the session secret, escaped, since a secret
	// picked by hand can hold any character.
	require.Len(t, r.Files, 1)
	assert.Equal(t, recipe.FileModeSeed, r.Files[0].Mode)
	assert.Equal(t, recipe.FileFormatTOML, r.Files[0].Format)

	config, err := recipe.RenderFile(r.Templates[r.Files[0].Template], r.Files[0].Format, values)
	require.NoError(t, err)
	assert.Contains(t, config, "--name qui2 --set port=7477\n")
	assert.Contains(t, config, `sessionSecret = "a \"secret\" \\ picked by hand"`+"\n")
}

func TestCatalog_Nginx(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("nginx")
	require.NoError(t, err)

	// nginx is the distro's package under the unit that package ships, once
	// for the machine. brrito locks no version of it.
	assert.True(t, r.Machine())
	assert.Equal(t, recipe.SourcePackage, r.Source.Default)
	assert.Equal(t, "nginx", r.Source.Package.Name)
	assert.Equal(t, "nginx.service", r.Service.Unit)
	assert.Empty(t, r.Service.Exec)
	assert.Empty(t, r.Lock.Versions)

	// The package is the app, and not one brrito installs beside it.
	assert.Nil(t, r.Apt)

	// What nginx answers is up to its admin's sites, so its unit alone says
	// whether it is up.
	assert.Nil(t, r.Health)

	// It is the proxy of the machine, with one login in front of the apps:
	// a user that can be set, and a password nginx gets as a bcrypt hash.
	assert.Equal(t, []string{recipe.CapabilityProxy}, r.Provides)
	assert.Equal(t, &recipe.Proxy{Type: recipe.ProxyNginx}, r.Proxy)

	user, ok := r.Inputs[recipe.ProxyUserInput].DefaultString()
	assert.True(t, ok)
	assert.Equal(t, "brrito", user)
	assert.Equal(t, secret.FormBcrypt, r.Secrets[recipe.ProxyPasswordSecret].Form)

	// It serves http alone until it is given a domain. The certificate
	// then comes from Let's Encrypt, and port 80 sends its requests on.
	for name, want := range map[string]string{
		recipe.ProxyDomainInput:   "",
		recipe.ProxyEmailInput:    "",
		recipe.ProxyServerInput:   "https://acme-v02.api.letsencrypt.org/directory",
		recipe.ProxyRedirectInput: "true",
	} {
		got, ok := r.Inputs[name].DefaultString()
		assert.True(t, ok, name)
		assert.Equal(t, want, got, name)
	}

	// brrito init asks for the login's user, the domain and the email, and
	// leaves the authority and the redirect at their defaults.
	for name, input := range r.Inputs {
		ask := name == recipe.ProxyUserInput || name == recipe.ProxyDomainInput || name == recipe.ProxyEmailInput
		assert.Equal(t, ask, input.Ask, name)
	}
}

func TestCatalog_Caddy(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("caddy")
	require.NoError(t, err)

	// Caddy is its project's release, once for the machine, pinned for
	// both arches as any download is.
	assert.True(t, r.Machine())
	assert.False(t, r.Packaged())
	assert.Equal(t, recipe.SourcePrebuilt, r.Source.Default)
	assert.Equal(t, []string{"caddy"}, r.Source.Prebuilt.Bins)

	newest, ok := r.Lock.Newest(recipe.SourcePrebuilt, "amd64", nil)
	require.True(t, ok)

	for _, arch := range []string{"amd64", "arm64"} {
		artifact, ok := newest.Artifact(arch, nil)
		require.True(t, ok, arch)
		assert.Equal(t, "https://github.com/caddyserver/caddy/releases/download/v"+newest.Version+"/caddy_"+newest.Version+"_linux_"+arch+".tar.gz", artifact.URL)
	}

	// It checks the authority's certificate against the machine's own.
	assert.Equal(t, []string{"ca-certificates"}, r.Apt.Packages)

	// The recipe and brrito's part of Caddy's config have to agree on who
	// Caddy runs as and which file it reads: brrito writes the Caddyfile,
	// gives the login to the group of that user, and checks the file with
	// the caddy the unit runs. The instance is named after the recipe, and
	// the socket Caddy takes a reload on is in the runtime directory of
	// that instance's unit.
	assert.Equal(t, "caddy", r.Name)
	assert.Equal(t, &recipe.User{Name: proxy.CaddyUser, Home: "/var/lib/caddy"}, r.User)
	assert.Equal(t, "{{bin}}/caddy run --environ --config "+proxy.CaddyServerPath, r.Service.Exec)
	assert.Equal(t, "{{bin}}/caddy reload --config "+proxy.CaddyServerPath+" --force", r.Service.Reload)
	assert.Equal(t, proxy.CaddyAdminSocket, "/run/brrito-"+r.Name+"/admin.sock")
	assert.Equal(t, "{{bin}}/caddy validate --config "+proxy.CaddyServerPath, proxy.Caddy{}.Check("{{bin}}").String())

	// A Caddy that cannot load its config fails its start, and it listens
	// on 80 and 443 without being root.
	assert.True(t, r.Service.Notify)
	assert.Equal(t, []string{recipe.CapNetBindService}, r.Service.Capabilities)
	assert.Empty(t, r.Service.Unit)
	assert.Nil(t, r.Health)

	// It is the proxy of the machine, with the login and the inputs nginx
	// has, so a machine moves from one to the other with its settings.
	assert.Equal(t, []string{recipe.CapabilityProxy}, r.Provides)
	assert.Equal(t, &recipe.Proxy{Type: recipe.ProxyCaddy}, r.Proxy)
	assert.Equal(t, secret.FormBcrypt, r.Secrets[recipe.ProxyPasswordSecret].Form)

	nginx, err := c.FindByName("nginx")
	require.NoError(t, err)

	for name, input := range nginx.Inputs {
		own, ok := r.Inputs[name]
		require.True(t, ok, name)
		assert.Equal(t, input.Type, own.Type, name)
		assert.Equal(t, input.Default, own.Default, name)
		assert.Equal(t, input.Ask, own.Ask, name)
	}

	assert.Len(t, r.Inputs, len(nginx.Inputs))
}

// brrito init asks for no input of an app, and for each variant that has a
// choice to make: the libtorrent line of a torrent client.
func TestCatalog_Asked(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	var variants []string

	for _, r := range c.List() {
		for name, input := range r.Inputs {
			assert.Equal(t, r.Proxy != nil && input.Ask, input.Ask, "%s %s", r.Name, name)
		}

		for name, variant := range r.Variants {
			if len(variant.Values) > 1 {
				variants = append(variants, r.Name+" "+name)
			}
		}
	}

	assert.Equal(t, []string{"deluge libtorrent", "qbittorrent libtorrent"}, variants)
}

func TestCatalog_Prowlarr(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("prowlarr")
	require.NoError(t, err)

	values := map[string]string{
		recipe.VarBin:            "/var/lib/brrito/instances/ze0s/prowlarr/current/bin",
		recipe.VarConfigDir:      "/home/ze0s/.config/prowlarr",
		recipe.VarOwner:          "ze0s",
		recipe.VarInstance:       "prowlarr2",
		recipe.VarBaseURL:        "/prowlarr2",
		recipe.VarRoutePath:      "/prowlarr2/",
		"inputs.host":            "0.0.0.0",
		"inputs.port":            "9697",
		"secrets.api_key":        "<key from a file & more>",
		"secrets.webui_password": "pass\"word",
	}

	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/brrito/instances/ze0s/prowlarr/current/bin/Prowlarr -nobrowser -exitimmediately -data=/home/ze0s/.config/prowlarr", exec)

	env := make(map[string]string, len(r.Service.Env))

	for name, text := range r.Service.Env {
		env[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{
		"PROWLARR__SERVER__BINDADDRESS":   "0.0.0.0",
		"PROWLARR__SERVER__PORT":          "9697",
		"PROWLARR__SERVER__URLBASE":       "/prowlarr2",
		"PROWLARR__UPDATE__MECHANISM":     "External",
		"PROWLARR__UPDATE__AUTOMATICALLY": "false",
	}, env)

	// Behind nginx Prowlarr answers under its URL base, health check included,
	// and its API takes the key with no login of nginx.
	health, err := recipe.Render(r.Health.HTTP, values)
	require.NoError(t, err)
	assert.Equal(t, "/prowlarr2/ping", health)
	assert.Equal(t, &recipe.Route{Port: "{{inputs.port}}", SkipAuth: []string{"/api"}}, r.Route)
	assert.Empty(t, r.Requires, "Prowlarr runs without nginx")

	// Prowlarr takes no user from config.xml. The seeded config turns the
	// login on with none, so no one signs in until the hook sets the owner.
	require.Len(t, r.Files, 1)
	assert.Equal(t, recipe.FileModeSeed, r.Files[0].Mode)

	config, err := recipe.RenderFile(r.Templates[r.Files[0].Template], r.Files[0].Format, values)
	require.NoError(t, err)
	assert.Equal(t, `<Config>
  <ApiKey>&lt;key from a file &amp; more&gt;</ApiKey>
  <AuthenticationMethod>Forms</AuthenticationMethod>
</Config>
`, config)

	// The hook gets the password as it is, in its environment, the port it
	// reaches Prowlarr on, and config.xml, which holds the key.
	hook := r.Hooks.PostInstall
	require.NotNil(t, hook)

	hookEnv := make(map[string]string, len(hook.Env))

	for name, text := range hook.Env {
		hookEnv[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{
		"PORT":     "9697",
		"CONFIG":   "/home/ze0s/.config/prowlarr/config.xml",
		"USERNAME": "ze0s",
		"PASSWORD": "pass\"word",
	}, hookEnv)
	assert.Contains(t, r.Scripts[hook.Script], "/api/v1/config/host")
}

// prowlarrHook returns the Prowlarr hook's script.
func prowlarrHook(t *testing.T) string {
	t.Helper()

	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("prowlarr")
	require.NoError(t, err)

	return r.Scripts[r.Hooks.PostInstall.Script]
}

// hookFunction returns a bash function of the Prowlarr hook, to run alone.
func hookFunction(t *testing.T, name string) string {
	t.Helper()

	script := prowlarrHook(t)
	start := strings.Index(script, name+"() {")
	require.GreaterOrEqual(t, start, 0, "no %s in the hook", name)

	end := strings.Index(script[start:], "\n}\n")
	require.GreaterOrEqual(t, end, 0, "no end of %s in the hook", name)

	return script[start : start+end+3]
}

// runHookFunction runs a function of the Prowlarr hook with bash, and
// returns what it printed.
func runHookFunction(t *testing.T, name string, env []string, stdin string) string {
	t.Helper()

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}

	cmd := exec.CommandContext(t.Context(), bash, "-c", hookFunction(t, name)+name)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	cmd.Stdin = strings.NewReader(stdin)

	out, err := cmd.Output()
	require.NoError(t, err)

	return string(out)
}

// TestProwlarrHook_APIKey runs the hook's api_key on config.xml as brrito seeds
// it and as Prowlarr saves it, which escape a key apart.
func TestProwlarrHook_APIKey(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("prowlarr")
	require.NoError(t, err)

	const key = `"it's" <a> & \ key, \" or &amp;`

	seeded, err := recipe.RenderFile(r.Templates[r.Files[0].Template], r.Files[0].Format, map[string]string{"secrets.api_key": key})
	require.NoError(t, err)

	saved := "<Config>\n  <BindAddress>*</BindAddress>\n  <ApiKey>\"it's\" &lt;a&gt; &amp; \\ key, \\\" or &amp;amp;</ApiKey>\n</Config>\n"

	for name, config := range map[string]string{"seeded": seeded, "saved": saved} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.xml")
			require.NoError(t, os.WriteFile(path, []byte(config), 0o600))

			assert.Equal(t, key+"\n", runHookFunction(t, "api_key", []string{"CONFIG=" + path}, ""))
		})
	}

	// Prowlarr rewrites config.xml in place around its start, and the hook
	// can find it empty.
	t.Run("rewritten", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.xml")
		require.NoError(t, os.WriteFile(path, nil, 0o600))

		written := make(chan error, 1)

		go func() {
			time.Sleep(300 * time.Millisecond)
			written <- os.WriteFile(path, []byte(saved), 0o600)
		}()

		assert.Equal(t, key+"\n", runHookFunction(t, "api_key", []string{"CONFIG=" + path}, ""))
		require.NoError(t, <-written)
	})
}

// A refused login goes out by field and reason, and without the value
// Prowlarr got, which can be the password.
func TestProwlarrHook_Refusals(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}

	refused := `[{"propertyName":"Password","errorMessage":"Password must be at least 6 characters","attemptedValue":"hunter","severity":"error"},` +
		`{"propertyName":"Branch","errorMessage":"Branch name is required","attemptedValue":"","severity":"error"}]`

	assert.Equal(t, "Password: Password must be at least 6 characters\nBranch: Branch name is required\n", runHookFunction(t, "refusals", nil, refused))

	// An answer that is no list of fields, or no JSON, adds nothing.
	assert.Empty(t, runHookFunction(t, "refusals", nil, `{"message":"Unauthorized"}`))
	assert.Empty(t, runHookFunction(t, "refusals", nil, "<html>Bad Request</html>"))
}

// A URL base set in the web UI moves the API, and Prowlarr redirects the old
// path there. The hook follows it, and sends the login to where it ended up.
func TestProwlarrHook_URLBase(t *testing.T) {
	for _, tool := range []string{"curl", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}

	const key = "0123456789abcdef"

	tests := []struct {
		name     string
		username string
		wantPut  bool
	}{
		{name: "no_user", wantPut: true},
		// A user set in the web UI stays.
		{name: "user_there", username: "someone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var put map[string]any

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Header.Get("X-Api-Key") != key {
					w.WriteHeader(http.StatusUnauthorized)

					return
				}

				switch {
				case req.Method == http.MethodGet && req.URL.Path == "/api/v1/config/host":
					http.Redirect(w, req, "/base/api/v1/config/host", http.StatusTemporaryRedirect)
				case req.Method == http.MethodGet && req.URL.Path == "/base/api/v1/config/host":
					_, _ = fmt.Fprintf(w, `{"id":1,"bindAddress":"*","username":%q}`, tt.username)
				case req.Method == http.MethodPut && req.URL.Path == "/base/api/v1/config/host/1":
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&put))
					w.WriteHeader(http.StatusAccepted)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			config := filepath.Join(t.TempDir(), "config.xml")
			require.NoError(t, os.WriteFile(config, []byte("<Config><ApiKey>"+key+"</ApiKey></Config>\n"), 0o600))

			//nolint:gosec // G204: the script is the recipe's own hook, embedded in brrito.
			cmd := exec.CommandContext(t.Context(), bash, "-c", prowlarrHook(t))
			cmd.Env = []string{
				"PATH=/usr/bin:/bin",
				"PORT=" + strings.TrimPrefix(srv.URL, "http://127.0.0.1:"),
				"CONFIG=" + config,
				"USERNAME=ze0s",
				"PASSWORD=hunter22",
			}

			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))

			// Close waits for the handlers, which put was written in.
			srv.Close()

			if !tt.wantPut {
				assert.Nil(t, put)

				return
			}

			assert.Equal(t, map[string]any{
				"id":                   float64(1),
				"bindAddress":          "*",
				"authenticationMethod": "forms",
				"username":             "ze0s",
				"password":             "hunter22",
				"passwordConfirmation": "hunter22",
			}, put)
		})
	}
}

func TestCatalog_Rtorrent(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("rtorrent")
	require.NoError(t, err)

	// What ruTorrent requires, by the name of what it is and not of the
	// recipe.
	assert.Equal(t, []string{"rtorrent"}, r.Provides)
	assert.Empty(t, r.Requires)
	assert.Nil(t, r.Route, "rTorrent has no web UI")

	// The download is the builds repo's container build, and the build
	// stays for an instance that takes patches.
	assert.Equal(t, recipe.SourcePrebuilt, r.Source.Default)
	assert.Equal(t, &recipe.Prebuilt{Format: recipe.FormatTarGz, Bins: []string{"bin/rtorrent"}}, r.Source.Prebuilt)
	assert.Equal(t, []string{recipe.BuilderContainer, recipe.BuilderHost}, r.Source.Build.Builders)
	assert.Equal(t, []string{"bin/rtorrent"}, r.Source.Build.Bins)
	assert.Empty(t, r.Source.Build.Host.Unsupported, "the host build runs on every release")

	// The libraries the program links changed their package names with the
	// 64-bit time_t, and the packages that compile it did not.
	for release, runtime := range map[string][]string{
		"debian-12":    {"zlib1g", "libcurl4", "libssl3"},
		"debian-13":    {"zlib1g", "libcurl4t64", "libssl3t64"},
		"ubuntu-22.04": {"zlib1g", "libcurl4", "libssl3"},
		"ubuntu-24.04": {"zlib1g", "libcurl4t64", "libssl3t64"},
		"ubuntu-26.04": {"zlib1g", "libcurl4t64", "libssl3t64"},
	} {
		got, err := r.Source.Build.Host.RuntimeFor(release)
		require.NoError(t, err)
		assert.Equal(t, runtime, got, release)

		packages, err := r.Source.Build.Host.PackagesFor(release)
		require.NoError(t, err)
		assert.Equal(t, []string{"build-essential", "pkg-config", "libcurl4-openssl-dev", "libssl-dev", "zlib1g-dev"}, packages, release)
	}

	// Two versions build, so an instance can upgrade, each from the pair
	// rTorrent releases together, on either builder. swizzin tags an image
	// of the newest alone.
	require.Len(t, r.Lock.Versions, 2)

	for n, version := range r.Lock.Versions {
		built, ok := version.Build(nil)
		require.True(t, ok, version.Version)

		for _, builder := range []string{recipe.BuilderContainer, recipe.BuilderHost} {
			sources := built.SourcesFor(builder)
			require.Len(t, sources, 2, "%s on the %s builder", version.Version, builder)

			for _, source := range sources {
				assert.Equal(t, "https://github.com/rakshasa/rtorrent/releases/download/v"+version.Version+"/"+source.Name+"-"+version.Version+".tar.gz", source.URL)
			}
		}

		for _, arch := range []string{"amd64", "arm64"} {
			assert.True(t, version.Has(recipe.SourcePrebuilt, arch, nil), "%s download of %s", arch, version.Version)
			assert.Equal(t, n == 0, version.Has(recipe.SourceImage, arch, nil), "%s image of %s", arch, version.Version)
		}
	}

	// The socket is where brrito asks, and it takes commands from whoever
	// can open it: the directory keeps all but the owner out.
	assert.Equal(t, &recipe.Health{Socket: "{{config_dir}}/rpc.socket"}, r.Health)
	require.NotEmpty(t, r.Dirs)
	assert.Equal(t, "{{config_dir}}", r.Dirs[0].Path)
	assert.Equal(t, os.FileMode(0o700), r.Dirs[0].Perm.Or(0o755))

	values := map[string]string{
		recipe.VarBin:       "/var/lib/brrito/instances/ze0s/rtorrent/current/bin",
		recipe.VarConfigDir: "/home/ze0s/.config/rtorrent",
		"inputs.peer_port":  "10000",
	}

	// The directories come before the owner's config, which can change
	// them. The socket and the port come after it, so they hold.
	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/brrito/instances/ze0s/rtorrent/current/bin/rtorrent -n "+
		"-o session.path.set=/home/ze0s/.config/rtorrent/session "+
		"-o directory.default.set=/home/ze0s/.config/rtorrent/downloads "+
		"-o import=/home/ze0s/.config/rtorrent/rtorrent.rc "+
		"-o system.daemon.set=true "+
		"-o network.scgi.open_local=/home/ze0s/.config/rtorrent/rpc.socket "+
		"-o network.listen.port.range.set=10000-10000 "+
		"-o network.listen.port.random.set=no", exec)

	// The container gets the same arguments, each as one word, and no lock
	// on its session: a lock names a PID, which in a container is the same
	// one at every start.
	native := strings.Fields(strings.TrimPrefix(r.Service.Exec, "{{bin}}/rtorrent "))
	assert.Equal(t, append(native, "-o", "session.use_lock.set=no"), r.Source.Image.Exec)

	// The owner's config is in rTorrent's own syntax, so nothing of the
	// instance goes into it, and it never opens a second socket.
	require.Len(t, r.Files, 2)
	assert.Equal(t, "{{config_dir}}/rtorrent.rc", r.Files[0].Path)
	assert.Equal(t, recipe.FileModeSeed, r.Files[0].Mode)
	assert.Equal(t, recipe.FileFormatText, r.Files[0].Format)

	config, err := recipe.RenderFile(r.Templates[r.Files[0].Template], r.Files[0].Format, values)
	require.NoError(t, err)
	assert.Equal(t, r.Templates[r.Files[0].Template], config)

	for line := range strings.Lines(config) {
		if !strings.HasPrefix(line, "#") {
			assert.NotContains(t, line, "scgi", "a line that is no comment")
		}
	}
}

// rTorrent runs scripts of ruTorrent's plugins itself, which read ruTorrent's
// settings from the environment they inherit. So rTorrent's unit names the
// same profile and socket ruTorrent's does, in its own config directory.
func TestCatalog_Rtorrent_RutorrentProfile(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	rtorrent, err := c.FindByName("rtorrent")
	require.NoError(t, err)

	rutorrent, err := c.FindByName("rutorrent")
	require.NoError(t, err)

	const dir = "/home/ze0s/.config/rtorrent"

	render := func(r *recipe.Recipe, values map[string]string) map[string]string {
		env := make(map[string]string)

		for name, text := range r.Service.Env {
			if !strings.HasPrefix(name, "RU_") {
				continue
			}

			value, err := recipe.Render(text, values)
			require.NoError(t, err, name)

			env[name] = value
		}

		return env
	}

	want := map[string]string{
		"RU_LOG_FILE":       dir + "/rutorrent/errors.log",
		"RU_PROFILE_MASK":   "0700",
		"RU_PROFILE_PATH":   dir + "/rutorrent",
		"RU_SCGI_HOST":      "unix://" + dir + "/rpc.socket",
		"RU_SCGI_PORT":      "0",
		"RU_TEMP_DIRECTORY": dir + "/rutorrent/tmp",
	}

	assert.Equal(t, want, render(rtorrent, map[string]string{recipe.VarConfigDir: dir}))
	assert.Equal(t, want, render(rutorrent, map[string]string{recipe.VarConfigDirOf("rtorrent"): dir}))

	// PHP on Debian and Ubuntu hands a script no environment unless it is
	// told to, by a file each reads beside the machine's own.
	for _, r := range []*recipe.Recipe{rtorrent, rutorrent} {
		assert.Equal(t, ":{{config_dir}}/php", r.Service.Env["PHP_INI_SCAN_DIR"], r.Name)

		n := slices.IndexFunc(r.Files, func(file recipe.File) bool { return file.Path == "{{config_dir}}/php/environment.ini" })
		require.GreaterOrEqual(t, n, 0, r.Name)
		assert.Equal(t, recipe.FileModeManaged, r.Files[n].Mode, r.Name)
		assert.Contains(t, r.Templates[r.Files[n].Template], "\nvariables_order = \"EGPCS\"\n", r.Name)
	}

	// The profile is the owner's alone: it holds tracker logins. ruTorrent
	// expects the directory of the .torrent files to be there.
	for _, path := range []string{"{{config_dir}}/rutorrent", "{{config_dir}}/rutorrent/torrents"} {
		n := slices.IndexFunc(rtorrent.Dirs, func(d recipe.Dir) bool { return d.Path == path })
		require.GreaterOrEqual(t, n, 0, path)
		assert.Equal(t, os.FileMode(0o700), rtorrent.Dirs[n].Perm.Or(0o755), path)
	}
}

func TestCatalog_Rutorrent(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("rutorrent")
	require.NoError(t, err)

	// It drives an rTorrent of its owner, which it names.
	assert.Equal(t, []string{"rtorrent"}, r.Requires)
	assert.Equal(t, recipe.Input{
		Type:        recipe.InputTypeInstance,
		Provides:    "rtorrent",
		Description: "Name of the rTorrent instance of the same owner that this web UI drives",
		Default:     "rtorrent",
	}, r.Inputs["rtorrent"])

	// The download is PHP and JavaScript: no program, and no container.
	assert.Equal(t, recipe.SourcePrebuilt, r.Source.Default)
	assert.Empty(t, r.Source.Prebuilt.Bins)
	assert.Nil(t, r.Source.Image)
	assert.Nil(t, r.Source.Build)

	// Each release runs the PHP it ships, and the service of its package
	// is stopped: every instance runs a PHP-FPM of its own.
	for release, php := range map[string]string{
		"debian-12":    "8.2",
		"debian-13":    "8.4",
		"ubuntu-22.04": "8.1",
		"ubuntu-24.04": "8.3",
		"ubuntu-26.04": "8.5",
	} {
		assert.Equal(t, map[string]string{"php": php}, r.Release[release], release)

		packages, err := r.Apt.For(release)
		require.NoError(t, err)
		assert.Equal(t, []string{"ca-certificates", "curl", "php" + php + "-fpm", "php" + php + "-curl", "php" + php + "-mbstring", "php" + php + "-sqlite3", "php" + php + "-xml", "php" + php + "-zip"}, packages, release)

		assert.Equal(t, "php"+php+"-fpm.service", r.Apt.Stop["php"+php+"-fpm"], release)

		exec, err := recipe.Render(r.Service.Exec, map[string]string{"release.php": php, recipe.VarConfigDir: "/home/ze0s/.config/rutorrent"})
		require.NoError(t, err)
		assert.Equal(t, "/usr/sbin/php-fpm"+php+" --nodaemonize --fpm-config /home/ze0s/.config/rutorrent/php-fpm.conf", exec)
	}

	assert.Len(t, r.Apt.Stop, 5)
	assert.True(t, r.Service.Notify)
	assert.Equal(t, &recipe.Health{Socket: "{{php_socket}}"}, r.Health)

	// ruTorrent has no login, and whoever reaches it runs programs as its
	// owner. The proxy's login stays on every path, and the directories
	// that are not for a browser answer with a 404.
	assert.Equal(t, &recipe.Route{
		RequireAuth: true,
		PHP:         &recipe.RoutePHP{Root: "{{files}}/ruTorrent-{{version}}", Deny: []string{"/conf", "/share", "/tests"}},
	}, r.Route)

	// The tarball of a tag is the same on every architecture, and unpacks
	// into a directory named after the version.
	require.Len(t, r.Lock.Versions, 2)

	for _, version := range r.Lock.Versions {
		require.Len(t, version.Prebuilt, 2, version.Version)

		for n, arch := range []string{"amd64", "arm64"} {
			assert.Equal(t, recipe.Artifact{
				Arch:   arch,
				URL:    "https://github.com/Novik/ruTorrent/archive/refs/tags/v" + version.Version + ".tar.gz",
				SHA256: version.Prebuilt[0].SHA256,
			}, version.Prebuilt[n], version.Version)
		}
	}

	// The browser holds the proxy's login, so PHP runs a check ahead of
	// every script that refuses a request another site made. rTorrent's
	// PHP, which answers no browser, runs none.
	assert.Equal(t, "{{config_dir}}/php/guard.php", r.Service.Env["RUTORRENT_GUARD"])
	assert.Contains(t, r.Templates["templates/environment.ini"], "\nauto_prepend_file = ${RUTORRENT_GUARD}\n")
	assert.Contains(t, r.Templates["templates/guard.php"], "HTTP_SEC_FETCH_SITE")
	assert.True(t, slices.ContainsFunc(r.Files, func(file recipe.File) bool {
		return file.Path == "{{config_dir}}/php/guard.php" && file.Mode == recipe.FileModeManaged
	}))

	rtorrent, err := c.FindByName("rtorrent")
	require.NoError(t, err)
	assert.NotContains(t, rtorrent.Templates["templates/environment.ini"], "auto_prepend_file")

	// PHP-FPM listens where the proxy is told, for the proxy's user alone,
	// and hands its environment to PHP: that is where ruTorrent's settings
	// are.
	pool := r.Templates["templates/php-fpm.conf"]
	for _, line := range []string{"listen = ${RUTORRENT_SOCKET}", "listen.mode = 0600", "listen.acl_users = ${RUTORRENT_PROXY_USER}", "clear_env = no"} {
		assert.Contains(t, pool, "\n"+line+"\n")
	}
}

func TestCatalog_Deluge(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("deluge")
	require.NoError(t, err)

	// No release of the builds repo has Deluge yet. The build is the one
	// source every release installs from, and it runs on the host alone:
	// the bundle's Python needs glibc, which the container builder's
	// Alpine does not have.
	assert.Equal(t, recipe.SourceBuild, r.Source.Default)
	assert.Nil(t, r.Source.Prebuilt)
	assert.Equal(t, []string{recipe.BuilderHost}, r.Source.Build.Builders)
	assert.Equal(t, []string{"bin/deluged", "bin/deluge-web", "bin/deluge-console"}, r.Source.Build.Bins)
	assert.Empty(t, r.Source.Build.Host.Unsupported, "the host build runs on every release")

	// The binding links the release's OpenSSL, whose package changed its
	// name with the 64-bit time_t.
	for release, runtime := range map[string][]string{
		"debian-12":    {"libssl3"},
		"debian-13":    {"libssl3t64"},
		"ubuntu-22.04": {"libssl3"},
		"ubuntu-24.04": {"libssl3t64"},
		"ubuntu-26.04": {"libssl3t64"},
	} {
		got, err := r.Source.Build.Host.RuntimeFor(release)
		require.NoError(t, err)
		assert.Equal(t, runtime, got, release)
	}

	assert.Equal(t, []string{"1.2", "2.1"}, r.Variants["libtorrent"].Values)
	require.Len(t, r.Lock.Versions, 1)

	version := r.Lock.Versions[0]

	for _, line := range r.Variants["libtorrent"].Values {
		variants := map[string]string{"libtorrent": line}

		built, ok := version.Build(variants)
		require.True(t, ok, line)

		byArch := make(map[string][]string)

		for _, arch := range []string{"amd64", "arm64"} {
			assert.True(t, version.Has(recipe.SourceImage, arch, variants), "%s image on libtorrent %s", arch, line)

			wheels := 0

			// The script names three sources. Every other one is a wheel
			// it finds by its file, and a wheel that compiles nothing is
			// the same file on both architectures.
			for _, source := range built.SourcesOf(recipe.BuilderHost, arch) {
				byArch[arch] = append(byArch[arch], source.Name)

				switch source.Name {
				case "python":
					assert.Contains(t, source.URL, "https://github.com/astral-sh/python-build-standalone/releases/download/")
					assert.NotEmpty(t, source.Arch, "a Python is of one architecture")
					assert.Empty(t, source.File())
				case "libtorrent":
					assert.Contains(t, source.URL, "/libtorrent-rasterbar-"+line+".")
					assert.Empty(t, source.File())
				case "boost":
					assert.Empty(t, source.File())
				default:
					wheels++

					assert.Contains(t, source.URL, "https://files.pythonhosted.org/packages/")
					assert.NotEmpty(t, source.File(), "%s is no wheel", source.Name)
				}
			}

			assert.Equal(t, 26, wheels, "%s wheels on libtorrent %s", arch, line)
		}

		assert.Equal(t, byArch["amd64"], byArch["arm64"], "both architectures build from the same sources")
		assert.Contains(t, byArch["amd64"], "deluge")
	}

	// brrito hands Deluge the hash it keeps, so no start has the password
	// Deluge ships with.
	assert.Equal(t, secret.FormDelugeSHA1, r.Secrets["web_password"].Form)

	// The daemon's logins are in the directory, which keeps all but the
	// owner out.
	require.NotEmpty(t, r.Dirs)
	assert.Equal(t, "{{config_dir}}", r.Dirs[0].Path)
	assert.Equal(t, os.FileMode(0o700), r.Dirs[0].Perm.Or(0o755))

	modes := make(map[string]recipe.FileMode)
	for _, file := range r.Files {
		modes[strings.TrimPrefix(file.Path, "{{config_dir}}/")] = file.Mode
	}

	// Deluge rewrites its two config files, so they are its own after the
	// first install. The script and the daemon the web UI connects to
	// follow the instance.
	assert.Equal(t, map[string]recipe.FileMode{
		"core.conf":       recipe.FileModeSeed,
		"web.conf":        recipe.FileModeSeed,
		"hostlist.conf":   recipe.FileModeManaged,
		"brrito-start.sh": recipe.FileModeManaged,
	}, modes)

	values := map[string]string{
		recipe.VarBin:          "/var/lib/brrito/instances/ze0s/deluge/current/bin",
		recipe.VarConfigDir:    "/home/ze0s/.config/deluge",
		recipe.VarBaseURL:      "/deluge",
		"inputs.web_port":      "8112",
		"inputs.daemon_port":   "58846",
		"inputs.peer_port":     "10000",
		"secrets.web_password": "f3bbbd66a63d4bf1747940578ec3d0103530e21d",
	}

	// The ports and the base path are on the command line, so a change
	// reaches an instance that is installed.
	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/bin/sh /home/ze0s/.config/deluge/brrito-start.sh /var/lib/brrito/instances/ze0s/deluge/current/bin "+
		"/home/ze0s/.config/deluge 58846 8112 10000 /deluge/", exec)

	// The container starts the same script with the same arguments, and
	// finds the programs where the image has them.
	native := strings.Fields(strings.Replace(r.Service.Exec, "{{bin}}", "/usr/local/bin", 1))
	assert.Equal(t, native, r.Source.Image.Exec)

	assert.Equal(t, &recipe.Health{HTTP: "{{base_url}}/", Port: "{{inputs.web_port}}"}, r.Health)
	require.NotNil(t, r.Route)
	assert.Equal(t, "{{inputs.web_port}}", r.Route.Port)

	for _, file := range r.Files {
		got, err := recipe.RenderFile(r.Templates[file.Template], file.Format, values)
		require.NoError(t, err, file.Path)

		switch strings.TrimPrefix(file.Path, "{{config_dir}}/") {
		case "web.conf":
			// An empty salt, so the hash is of the password alone.
			assert.Contains(t, got, `"pwd_sha1": "f3bbbd66a63d4bf1747940578ec3d0103530e21d"`)
			assert.Contains(t, got, `"pwd_salt": ""`)
			assert.Contains(t, got, `"default_daemon": "brrito"`)
		case "hostlist.conf":
			// No login: the web UI reads the daemon's from the auth file.
			assert.Contains(t, strings.Join(strings.Fields(got), ""), `"hosts":[["brrito","127.0.0.1",58846,"",""]]`)
		case "core.conf":
			assert.Contains(t, got, `"download_location": "/home/ze0s/.config/deluge/downloads"`)
		case "brrito-start.sh":
			assert.Equal(t, r.Templates[file.Template], got, "nothing of the instance is in the script")
		}
	}
}

func TestCatalog_Podman(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("podman")
	require.NoError(t, err)

	// Podman is the distro's package, once for the machine. It runs no
	// daemon, so there is no unit and nothing to ask whether it is up.
	assert.True(t, r.Machine())
	assert.Equal(t, recipe.SourcePackage, r.Source.Default)
	assert.Equal(t, "podman", r.Source.Package.Name)
	assert.Nil(t, r.Service)
	assert.Nil(t, r.Health)
	assert.Empty(t, r.Lock.Versions)

	// It is what an app from an image runs in, and no proxy.
	assert.Equal(t, []string{recipe.CapabilityContainerRuntime}, r.Provides)
	assert.Nil(t, r.Proxy)

	// The two releases whose Podman has no Quadlet are named with the
	// reason, and need no release's package beside it.
	old := []string{"debian-12", "ubuntu-22.04"}
	assert.ElementsMatch(t, old, slices.Collect(maps.Keys(r.Unsupported)))

	for _, release := range recipe.Releases {
		names, err := r.Apt.For(release)
		require.NoError(t, err, release)

		// Podman checks a registry against the machine's certificates, and
		// a plain podman run as root, which the container builder is, needs
		// the system bus.
		assert.Contains(t, names, "ca-certificates", release)
		assert.Contains(t, names, "dbus", release)

		if slices.Contains(old, release) {
			assert.Equal(t, []string{"ca-certificates", "dbus"}, names, release)
			assert.Contains(t, r.Unsupported[release], "Quadlet", release)

			continue
		}

		// netavark goes in ahead of Podman, which comes last, so apt takes
		// it for the network stack and leaves the CNI plugins out. It needs
		// a firewall tool its package only recommends.
		assert.Contains(t, names, "netavark", release)
		assert.True(t, slices.Contains(names, "nftables") || slices.Contains(names, "iptables"), "%s: %v", release, names)
	}
}

// The apps that also come as an image, and how each image is run. An image
// that switches user itself takes PUID and PGID, and any other starts as the
// owner.
func TestCatalog_Images(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	arr := func(name string) map[string]string {
		return map[string]string{
			name + "__SERVER__BINDADDRESS": "{{inputs.host}}",
			name + "__SERVER__PORT":        "{{inputs.port}}",
			name + "__SERVER__URLBASE":     "{{base_url}}",
			"UMASK":                        "022",
			"TZ":                           "/etc/localtime",
		}
	}

	want := map[string]*recipe.Image{
		"autobrr": {
			Image:  "ghcr.io/autobrr/autobrr",
			Config: "/config",
			Owner:  recipe.ImageOwnerUser,
			Env: map[string]string{
				"AUTOBRR__HOST":     "{{inputs.host}}",
				"AUTOBRR__PORT":     "{{inputs.port}}",
				"AUTOBRR__BASE_URL": "{{route_path}}",
			},
		},
		"netronome": {
			Image:  "ghcr.io/autobrr/netronome",
			Config: "/data",
			Owner:  recipe.ImageOwnerUser,
			Exec:   []string{"serve", "--config=/data/config.toml"},
			Env: map[string]string{
				"NETRONOME__HOST":              "{{inputs.host}}",
				"NETRONOME__PORT":              "{{inputs.port}}",
				"NETRONOME__BASE_URL":          "{{base_url}}",
				"NETRONOME__CHECK_FOR_UPDATES": "false",
			},
		},
		"qui": {
			Image:  "ghcr.io/autobrr/qui",
			Config: "/config",
			Owner:  recipe.ImageOwnerUser,
			Exec:   []string{"serve", "--config-dir=/config"},
			Env: map[string]string{
				"QUI__HOST":                "{{inputs.host}}",
				"QUI__PORT":                "{{inputs.port}}",
				"QUI__BASE_URL":            "{{route_path}}",
				"QUI__CHECK_FOR_UPDATES":   "false",
				"QUI__DISABLE_SELF_UPDATE": "true",
			},
		},
		// qBittorrent keeps the paths of its torrents, so its container has
		// the config directory where the machine has it.
		"qbittorrent": {
			Image:  "ghcr.io/swizzin/qbittorrent",
			Config: "{{config_dir}}",
			Owner:  recipe.ImageOwnerUser,
			Exec:   []string{"--profile={{config_dir}}", "--webui-port={{inputs.webui_port}}", "--torrenting-port={{inputs.peer_port}}"},
			Env: map[string]string{
				"HOME":            "{{config_dir}}",
				"XDG_CONFIG_HOME": "{{config_dir}}",
				"XDG_DATA_HOME":   "{{config_dir}}",
			},
		},
		// rTorrent keeps the paths of its torrents too, and makes its
		// socket in the config directory, where the machine looks for it.
		"rtorrent": {
			Image:  "ghcr.io/swizzin/rtorrent",
			Config: "{{config_dir}}",
			Owner:  recipe.ImageOwnerUser,
			Exec: []string{
				"-n",
				"-o", "session.path.set={{config_dir}}/session",
				"-o", "directory.default.set={{config_dir}}/downloads",
				"-o", "import={{config_dir}}/rtorrent.rc",
				"-o", "system.daemon.set=true",
				"-o", "network.scgi.open_local={{config_dir}}/rpc.socket",
				"-o", "network.listen.port.range.set={{inputs.peer_port}}-{{inputs.peer_port}}",
				"-o", "network.listen.port.random.set=no",
				"-o", "session.use_lock.set=no",
			},
			Env: map[string]string{"HOME": "{{config_dir}}"},
		},
		// Deluge keeps the paths of its torrents too. Its image starts the
		// daemon alone, so the container starts what the service starts.
		"deluge": {
			Image:  "ghcr.io/swizzin/deluge",
			Config: "{{config_dir}}",
			Owner:  recipe.ImageOwnerUser,
			Exec: []string{
				"/bin/sh", "{{config_dir}}/brrito-start.sh", "/usr/local/bin", "{{config_dir}}",
				"{{inputs.daemon_port}}", "{{inputs.web_port}}", "{{inputs.peer_port}}", "{{base_url}}/",
			},
			Env: map[string]string{"HOME": "{{config_dir}}"},
		},
		"jellyfin": {
			Image:      "ghcr.io/jellyfin/jellyfin",
			Config:     "{{config_dir}}",
			Owner:      recipe.ImageOwnerUser,
			Entrypoint: "/bin/sh",
			Exec: []string{
				"{{config_dir}}/brrito-start.sh", "/jellyfin/jellyfin", "/jellyfin/jellyfin-web", "/usr/lib/jellyfin-ffmpeg/ffmpeg",
				"{{config_dir}}", "{{inputs.host}}", "{{inputs.port}}", "{{base_url}}/",
			},
			Env: map[string]string{"HOME": "{{config_dir}}", "XDG_CACHE_HOME": "{{config_dir}}/.cache"},
		},
		"sonarr":   {Image: "ghcr.io/hotio/sonarr", Config: "/config", Owner: recipe.ImageOwnerPUID, Env: arr("SONARR")},
		"radarr":   {Image: "ghcr.io/hotio/radarr", Config: "/config", Owner: recipe.ImageOwnerPUID, Env: arr("RADARR")},
		"prowlarr": {Image: "ghcr.io/hotio/prowlarr", Config: "/config", Owner: recipe.ImageOwnerPUID, Env: arr("PROWLARR")},
	}

	got := make(map[string]*recipe.Image)

	for _, r := range c.List() {
		if r.Source.Image == nil {
			continue
		}

		got[r.Name] = r.Source.Image

		// The download stays what an install takes unless it is told
		// otherwise, and a container needs what runs one. Deluge has no
		// download yet, and its build is on the host alone.
		switch r.Name {
		case "deluge":
			assert.Equal(t, recipe.SourceBuild, r.Source.Default, r.Name)
			assert.NotContains(t, r.Needs(""), recipe.CapabilityContainerRuntime, r.Name)
		default:
			assert.Equal(t, recipe.SourcePrebuilt, r.Source.Default, r.Name)
			assert.NotContains(t, r.Needs(""), recipe.CapabilityContainerRuntime, r.Name)
		}

		assert.Contains(t, r.Needs(recipe.SourceImage), recipe.CapabilityContainerRuntime, r.Name)

		// Every version the lock pins runs from either source, on both
		// arches and for each value of a variant. swizzin tags an image of
		// rTorrent's newest version alone.
		for n, version := range r.Lock.Versions {
			if r.Name == "rtorrent" && n > 0 {
				continue
			}

			for _, artifact := range version.Prebuilt {
				_, ok := version.Image(artifact.Arch, artifact.Variants)
				assert.True(t, ok, "%s %s has no %s image for %v", r.Name, version.Version, artifact.Arch, artifact.Variants)
			}

			for _, image := range version.Images {
				assert.Equal(t, []string{"amd64", "arm64"}, image.Arch, "%s %s", r.Name, version.Version)
			}
		}
	}

	assert.Equal(t, want, got)

	// Prowlarr's hook runs on the machine for either source, with tools the
	// image has no say in.
	prowlarr, err := c.FindByName("prowlarr")
	require.NoError(t, err)
	assert.Equal(t, []string{"curl", "jq"}, prowlarr.Hooks.Packages())
	assert.Equal(t, []string{"ca-certificates"}, prowlarr.Apt.Packages)
}

// A download from the builds repo is the output of `brrito build` on the
// recipe's own build, so the recipe has to keep that build beside it: the
// lock offers both, and the archive holds the build's programs at the same
// paths. Each release of the builds repo is one version of one recipe.
func TestCatalog_BuildsRepo(t *testing.T) {
	const releases = "https://github.com/autobrr/brrito-builds/releases/download/"

	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	published := make(map[string][]string)

	for _, r := range c.List() {
		for _, version := range r.Lock.Versions {
			for _, artifact := range version.Prebuilt {
				if !strings.HasPrefix(artifact.URL, releases) {
					continue
				}

				published[r.Name] = append(published[r.Name], version.Version+" "+artifact.Arch)

				assert.Equal(t, recipe.FormatTarGz, r.Source.Prebuilt.Format, r.Name)
				require.NotNil(t, r.Source.Build, "%s has a download of a build it does not have", r.Name)
				assert.Equal(t, r.Source.Build.Bins, r.Source.Prebuilt.Bins, r.Name)

				_, ok := version.Build(artifact.Variants)
				assert.True(t, ok, "%s %s has a download and no build", r.Name, version.Version)

				tag, file, ok := strings.Cut(strings.TrimPrefix(artifact.URL, releases), "/")
				require.True(t, ok, artifact.URL)
				assert.Regexp(t, `^`+r.Name+`-`+strings.ReplaceAll(version.Version, ".", `\.`)+`-[1-9][0-9]*$`, tag, artifact.URL)
				assert.Equal(t, r.Name+"-"+version.Version+"-"+artifact.Arch+".tar.gz", file, artifact.URL)
			}
		}
	}

	// The builds repo publishes for both arches, and only the recipes whose
	// upstream.toml says so: the bot bumps no download of theirs from
	// upstream. Read as a rule, so a bump of the lock needs no edit here.
	assert.NotEmpty(t, published)

	for name, artifacts := range published {
		r, err := c.FindByName(name)
		require.NoError(t, err)

		dir, err := fs.Sub(recipes.FS, name)
		require.NoError(t, err)

		up, err := upstream.Parse(dir, r)
		require.NoError(t, err, name)
		assert.NotNil(t, up.Publish, "%s has downloads from the builds repo, and its upstream.toml has no publish", name)

		for _, version := range r.Lock.Versions {
			if !slices.ContainsFunc(artifacts, func(a string) bool { return strings.HasPrefix(a, version.Version+" ") }) {
				continue
			}

			assert.Subset(t, artifacts, []string{version.Version + " amd64", version.Version + " arm64"}, name)
		}
	}
}
