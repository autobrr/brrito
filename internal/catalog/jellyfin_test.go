package catalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func jellyfinRecipe(t *testing.T) *recipe.Recipe {
	t.Helper()

	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("jellyfin")
	require.NoError(t, err)

	return r
}

func TestCatalog_Jellyfin(t *testing.T) {
	r := jellyfinRecipe(t)

	values := map[string]string{
		recipe.VarBin:             "/var/lib/brrito/instances/ze0s/jellyfin/current/bin",
		recipe.VarFiles:           "/var/lib/brrito/instances/ze0s/jellyfin/current/files",
		recipe.VarExtra("ffmpeg"): "/var/lib/brrito/instances/ze0s/jellyfin/current/extra/ffmpeg",
		recipe.VarConfigDir:       "/home/ze0s/.config/jellyfin",
		recipe.VarOwner:           "ze0s",
		recipe.VarInstance:        "jellyfin",
		recipe.VarBaseURL:         "/jellyfin",
		recipe.VarRoutePath:       "/jellyfin/",
		"inputs.host":             "127.0.0.1",
		"inputs.port":             "8096",
		"secrets.webui_password":  "pass\"word",
	}

	// The service and the container start the same script, with the paths
	// each source has.
	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/bin/sh /home/ze0s/.config/jellyfin/brrito-start.sh"+
		" /var/lib/brrito/instances/ze0s/jellyfin/current/bin/jellyfin"+
		" /var/lib/brrito/instances/ze0s/jellyfin/current/files/jellyfin/jellyfin-web"+
		" /var/lib/brrito/instances/ze0s/jellyfin/current/extra/ffmpeg/ffmpeg"+
		" /home/ze0s/.config/jellyfin 127.0.0.1 8096 /jellyfin/", exec)

	// What Jellyfin keeps in its home goes with the instance, as in the image.
	assert.Equal(t, map[string]string{"HOME": "{{config_dir}}"}, r.Service.Env)
	assert.Equal(t, map[string]string{"HOME": "{{config_dir}}", "XDG_CACHE_HOME": "{{config_dir}}/.cache"}, r.Source.Image.Env)

	assert.Equal(t, []string{"jellyfin/jellyfin"}, r.Source.Prebuilt.Bins)
	assert.Equal(t, []string{"ffmpeg"}, r.Source.ExtraNames())
	assert.Equal(t, recipe.FormatTarXz, r.Source.Prebuilt.Extra["ffmpeg"].Format)

	// Behind nginx Jellyfin answers under its base URL, health check
	// included, which the script sets in network.xml.
	health, err := recipe.Render(r.Health.HTTP, values)
	require.NoError(t, err)
	assert.Equal(t, "/jellyfin/Branding/Configuration", health)
	assert.Equal(t, &recipe.Route{Port: "{{inputs.port}}"}, r.Route)
	assert.Empty(t, r.Requires, "Jellyfin runs without nginx")

	require.Len(t, r.Files, 1)
	assert.Equal(t, recipe.FileModeManaged, r.Files[0].Mode)
	assert.Equal(t, recipe.FileFormatText, r.Files[0].Format)

	hook := r.Hooks.PostInstall
	require.NotNil(t, hook)

	hookEnv := make(map[string]string, len(hook.Env))

	for name, text := range hook.Env {
		hookEnv[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{
		"PORT":     "8096",
		"BASE":     "/jellyfin",
		"USERNAME": "ze0s",
		"PASSWORD": "pass\"word",
	}, hookEnv)
}

// The owner and the password the hook is run with.
const (
	jellyfinOwner    = "ze0s"
	jellyfinPassword = `it's a "pass" \word`
	jellyfinToken    = "0123456789abcdef0123456789abcdef"
)

// fakeJellyfin answers the calls of the hook as Jellyfin 12.4 does, under
// base, and records the requests that change something. Its first user is
// named root until the wizard renames it.
type fakeJellyfin struct {
	mu       sync.Mutex
	base     string
	complete bool
	name     string
	password string
	// devices are the sessions Jellyfin has, by device id.
	devices []string
	users   []string
	keys    int
	posted  []string
}

func (f *fakeJellyfin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	path, ok := strings.CutPrefix(req.URL.Path, f.base)
	if !ok {
		w.WriteHeader(http.StatusNotFound)

		return
	}

	if req.Method == http.MethodPost {
		f.posted = append(f.posted, path)
	}

	signedIn := strings.Contains(req.Header.Get("Authorization"), `Token="`+jellyfinToken+`"`)

	// The wizard's endpoints are open until it is finished, and the rest of
	// these need an administrator's session.
	switch {
	case strings.HasPrefix(path, "/Startup/") && f.complete && !signedIn,
		(path == "/Users" || path == "/Devices" || path == "/Auth/Keys" || path == "/Sessions/Logout") && !signedIn:
		w.WriteHeader(http.StatusUnauthorized)

		return
	}

	switch {
	case req.Method == http.MethodGet && path == "/System/Info/Public":
		_ = json.NewEncoder(w).Encode(map[string]any{"ServerName": "box", "Version": "12.4.0", "StartupWizardCompleted": f.complete})
	case req.Method == http.MethodGet && path == "/Startup/User":
		_ = json.NewEncoder(w).Encode(map[string]any{"Name": f.name})
	case req.Method == http.MethodPost && path == "/Startup/User":
		if f.password != "" {
			w.WriteHeader(http.StatusForbidden)

			return
		}

		var user struct{ Name, Password string }

		_ = json.NewDecoder(req.Body).Decode(&user)
		f.name, f.password = user.Name, user.Password
		w.WriteHeader(http.StatusNoContent)
	case req.Method == http.MethodPost && path == "/Startup/Complete":
		f.complete = true
		w.WriteHeader(http.StatusNoContent)
	case req.Method == http.MethodPost && path == "/Users/AuthenticateByName":
		var login struct{ Username, Pw string }

		_ = json.NewDecoder(req.Body).Decode(&login)
		if login.Username != f.name || login.Pw != f.password {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		f.devices = append(f.devices, "brrito-post-install")
		_ = json.NewEncoder(w).Encode(map[string]any{"AccessToken": jellyfinToken, "User": map[string]any{"Name": f.name}})
	case req.Method == http.MethodPost && path == "/Sessions/Logout":
		f.devices = slices.DeleteFunc(f.devices, func(id string) bool { return id == "brrito-post-install" })
		w.WriteHeader(http.StatusNoContent)
	case req.Method == http.MethodGet && path == "/Users":
		users := []map[string]any{{"Name": f.name}}
		for _, name := range f.users {
			users = append(users, map[string]any{"Name": name})
		}

		_ = json.NewEncoder(w).Encode(users)
	case req.Method == http.MethodGet && path == "/Devices":
		items := make([]map[string]any, 0, len(f.devices))
		for _, id := range f.devices {
			items = append(items, map[string]any{"Id": id})
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"Items": items, "TotalRecordCount": len(items)})
	case req.Method == http.MethodGet && path == "/Auth/Keys":
		_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}, "TotalRecordCount": f.keys})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func runJellyfinHook(t *testing.T, fake *fakeJellyfin) (string, error) {
	t.Helper()

	for _, tool := range []string{"curl", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}

	srv := httptest.NewServer(fake)
	defer srv.Close()

	r := jellyfinRecipe(t)

	cmd := exec.CommandContext(t.Context(), bash, "-c", r.Scripts[r.Hooks.PostInstall.Script])
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"PORT=" + strings.TrimPrefix(srv.URL, "http://127.0.0.1:"),
		"BASE=" + fake.base,
		"USERNAME=" + jellyfinOwner,
		"PASSWORD=" + jellyfinPassword,
	}

	out, err := cmd.CombinedOutput()

	// Close waits for the handlers, which wrote what the test reads.
	srv.Close()

	return string(out), err
}

// The hook makes the owner Jellyfin's first user, with the password as it
// is, finishes the wizard, and checks as the owner that no one else got in,
// under the base URL when there is one. Its session ends with it.
func TestJellyfinHook(t *testing.T) {
	for _, base := range []string{"", "/jellyfin"} {
		t.Run("base_"+strings.TrimPrefix(base, "/"), func(t *testing.T) {
			fake := &fakeJellyfin{base: base, name: "root"}

			out, err := runJellyfinHook(t, fake)
			require.NoError(t, err, out)

			assert.True(t, fake.complete)
			assert.Equal(t, jellyfinOwner, fake.name)
			assert.Equal(t, jellyfinPassword, fake.password)
			assert.Equal(t, []string{"/Startup/User", "/Startup/Complete", "/Users/AuthenticateByName", "/Sessions/Logout"}, fake.posted)
			assert.Empty(t, fake.devices)
		})
	}
}

// A wizard that is finished is the owner's when the owner can sign in, as
// an install over the config of an earlier instance is, and its users stay
// as they are.
func TestJellyfinHook_Finished(t *testing.T) {
	fake := &fakeJellyfin{complete: true, name: jellyfinOwner, password: jellyfinPassword, users: []string{"kid"}}

	out, err := runJellyfinHook(t, fake)
	require.NoError(t, err, out)

	assert.Equal(t, []string{"/Users/AuthenticateByName", "/Sessions/Logout"}, fake.posted)
	assert.Empty(t, fake.devices)
}

// A wizard someone else finished, or a first user someone else gave a
// password, is theirs, and the install fails. So does a password changed in
// Jellyfin, which the message says how to give.
func TestJellyfinHook_Taken(t *testing.T) {
	tests := []struct {
		name string
		fake *fakeJellyfin
	}{
		{name: "finished", fake: &fakeJellyfin{complete: true, name: "mallory", password: "theirs"}},
		{name: "password_set", fake: &fakeJellyfin{name: "root", password: "theirs"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runJellyfinHook(t, tt.fake)
			require.Error(t, err)
			assert.Contains(t, out, "the owner ze0s cannot sign in to Jellyfin with the password brrito has")
			assert.Contains(t, out, "give it to brrito as the secret webui_password")
			assert.NotContains(t, out, jellyfinPassword)
		})
	}
}

// A run that set the owner's password and stopped before the end is taken
// up again: the first user is the owner's.
func TestJellyfinHook_Again(t *testing.T) {
	fake := &fakeJellyfin{name: jellyfinOwner, password: jellyfinPassword}

	out, err := runJellyfinHook(t, fake)
	require.NoError(t, err, out)

	assert.True(t, fake.complete)
	assert.Empty(t, fake.devices)
}

// Whoever signed in before the owner had a password keeps their session
// past the wizard, as does a user or an API key they made, and the
// install fails.
func TestJellyfinHook_Intruder(t *testing.T) {
	tests := []struct {
		name string
		fake *fakeJellyfin
		want string
	}{
		{name: "session", fake: &fakeJellyfin{name: "root", devices: []string{"their-phone"}}, want: "0 other users, 1 other signed-in devices and 0 API keys"},
		{name: "user", fake: &fakeJellyfin{name: "root", users: []string{"mallory"}}, want: "1 other users, 0 other signed-in devices and 0 API keys"},
		{name: "key", fake: &fakeJellyfin{name: "root", keys: 1}, want: "0 other users, 0 other signed-in devices and 1 API keys"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runJellyfinHook(t, tt.fake)
			require.Error(t, err)
			assert.Contains(t, out, "someone reached Jellyfin before its first user had a password: it has "+tt.want)
		})
	}
}

// runJellyfinStart runs the start script with a jellyfin that prints its
// arguments, and returns them and the network.xml it left.
func runJellyfinStart(t *testing.T, config, host, port, base string) (string, string) {
	t.Helper()

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}

	r := jellyfinRecipe(t)

	script := filepath.Join(t.TempDir(), "brrito-start.sh")
	require.NoError(t, os.WriteFile(script, []byte(r.Templates[r.Files[0].Template]), 0o600))

	jellyfin := filepath.Join(t.TempDir(), "jellyfin")
	require.NoError(t, os.WriteFile(jellyfin, []byte("#!/bin/sh\necho \"$@\"\n"), 0o700)) //nolint:gosec // G306: a program the test runs.

	out, err := exec.CommandContext(t.Context(), sh, script, jellyfin, "/web", "/ffmpeg", config, host, port, base).CombinedOutput()
	require.NoError(t, err, string(out))

	network, err := os.ReadFile(filepath.Join(config, "config", "network.xml"))
	require.NoError(t, err)

	entries, err := os.ReadDir(filepath.Join(config, "config"))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "the script leaves no file of its own")

	return string(out), string(network)
}

// The first start makes network.xml with what brrito sets and what a
// seedbox wants of the rest.
func TestJellyfinStart_First(t *testing.T) {
	config := t.TempDir()

	args, network := runJellyfinStart(t, config, "127.0.0.1", "8096", "/")

	assert.Equal(t, "--datadir "+config+" --configdir "+config+"/config --cachedir "+config+"/cache --logdir "+config+"/log --webdir /web --ffmpeg /ffmpeg\n", args)
	assert.Equal(t, `<?xml version="1.0" encoding="utf-8"?>
<NetworkConfiguration xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">
  <BaseUrl></BaseUrl>
  <InternalHttpPort>8096</InternalHttpPort>
  <LocalNetworkAddresses>
    <string>127.0.0.1</string>
  </LocalNetworkAddresses>
  <AutoDiscovery>false</AutoDiscovery>
  <KnownProxies>
    <string>127.0.0.1</string>
  </KnownProxies>
</NetworkConfiguration>
`, network)
}

// A later start sets the three in the file Jellyfin wrote, in whichever
// form it wrote them, and keeps the rest of it.
func TestJellyfinStart_Again(t *testing.T) {
	tests := []struct {
		name     string
		elements string
	}{
		{
			name:     "set",
			elements: "  <BaseUrl>/old</BaseUrl>\n  <InternalHttpPort>8097</InternalHttpPort>\n  <LocalNetworkAddresses>\n    <string>10.0.0.1</string>\n    <string>10.0.0.2</string>\n  </LocalNetworkAddresses>\n",
		},
		{
			name:     "empty",
			elements: "  <BaseUrl />\n  <InternalHttpPort>8096</InternalHttpPort>\n  <LocalNetworkAddresses />\n",
		},
		{
			name:     "one_line",
			elements: "  <LocalNetworkAddresses><string>10.0.0.1</string></LocalNetworkAddresses>\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(config, "config"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(config, "config", "network.xml"), []byte(`<?xml version="1.0" encoding="utf-8"?>
<NetworkConfiguration xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">
`+tt.elements+`  <EnableHttps>false</EnableHttps>
  <KnownProxies>
    <string>192.168.1.1</string>
  </KnownProxies>
</NetworkConfiguration>
`), 0o600))

			_, network := runJellyfinStart(t, config, "0.0.0.0", "9000", "/media&more/")

			assert.Equal(t, `<?xml version="1.0" encoding="utf-8"?>
<NetworkConfiguration xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">
  <BaseUrl>/media&amp;more</BaseUrl>
  <InternalHttpPort>9000</InternalHttpPort>
  <LocalNetworkAddresses>
    <string>0.0.0.0</string>
  </LocalNetworkAddresses>
  <EnableHttps>false</EnableHttps>
  <KnownProxies>
    <string>192.168.1.1</string>
  </KnownProxies>
</NetworkConfiguration>
`, network)
		})
	}
}

// Jellyfin listens on every address when told one the machine does not
// have, so the script starts it on the two brrito checks health on alone.
func TestJellyfinStart_Host(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}

	r := jellyfinRecipe(t)

	script := filepath.Join(t.TempDir(), "brrito-start.sh")
	require.NoError(t, os.WriteFile(script, []byte(r.Templates[r.Files[0].Template]), 0o600))

	for _, host := range []string{"127.0.0.2", "localhost", "::1", "10.0.0.1"} {
		t.Run(host, func(t *testing.T) {
			config := t.TempDir()

			out, err := exec.CommandContext(t.Context(), sh, script, "/bin/false", "/web", "/ffmpeg", config, host, "8096", "/").CombinedOutput()
			require.Error(t, err)
			assert.Equal(t, "brrito-start.sh: Jellyfin listens on 127.0.0.1 or on every address, 0.0.0.0, and not on '"+host+"'\n", string(out))
			assert.NoFileExists(t, filepath.Join(config, "config", "network.xml"))
		})
	}
}
