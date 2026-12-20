package catalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalog_Netronome(t *testing.T) {
	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("netronome")
	require.NoError(t, err)

	values := map[string]string{
		recipe.VarBin:            "/var/lib/brrito/instances/ze0s/netronome/current/bin",
		recipe.VarConfigDir:      "/home/ze0s/.config/netronome",
		recipe.VarOwner:          "ze0s",
		recipe.VarInstance:       "netronome2",
		recipe.VarBaseURL:        "/netronome2",
		recipe.VarRoutePath:      "/netronome2/",
		"inputs.host":            "0.0.0.0",
		"inputs.port":            "7576",
		"secrets.webui_password": "pass\"word",
		"secrets.session_secret": "a \"secret\" \\ picked by hand",
	}

	exec, err := recipe.Render(r.Service.Exec, values)
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/brrito/instances/ze0s/netronome/current/bin/netronome serve --config=/home/ze0s/.config/netronome/config.toml", exec)

	env := make(map[string]string, len(r.Service.Env))

	for name, text := range r.Service.Env {
		env[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{
		"NETRONOME__HOST":              "0.0.0.0",
		"NETRONOME__PORT":              "7576",
		"NETRONOME__BASE_URL":          "/netronome2",
		"NETRONOME__CHECK_FOR_UPDATES": "false",
	}, env)

	// Behind nginx netronome answers under its base URL, health check
	// included, with the login of nginx in front of all of it.
	health, err := recipe.Render(r.Health.HTTP, values)
	require.NoError(t, err)
	assert.Equal(t, "/netronome2/api/auth/status", health)
	assert.Equal(t, &recipe.Route{Port: "{{inputs.port}}"}, r.Route)
	assert.Empty(t, r.Requires, "netronome runs without nginx")

	// An owner's app gets no capability. MTR and ping do without one.
	assert.Empty(t, r.Service.Capabilities)
	assert.Equal(t, []string{"ca-certificates", "iperf3", "iputils-ping", "mtr-tiny", "traceroute"}, r.Apt.Packages)

	require.NotNil(t, r.Secrets["session_secret"].Length)
	assert.Equal(t, 64, *r.Secrets["session_secret"].Length)

	// The seeded config holds the session secret, escaped, since a secret
	// picked by hand can hold any character, and whitelists no network.
	require.Len(t, r.Files, 1)
	assert.Equal(t, recipe.FileModeSeed, r.Files[0].Mode)
	assert.Equal(t, recipe.FileFormatTOML, r.Files[0].Format)

	config, err := recipe.RenderFile(r.Templates[r.Files[0].Template], r.Files[0].Format, values)
	require.NoError(t, err)
	assert.Contains(t, config, "--name netronome2 --set port=7576\n")
	assert.Contains(t, config, `session_secret = "a \"secret\" \\ picked by hand"`+"\n")
	assert.Contains(t, config, "whitelist = []\n")

	// netronome opens the directory of its database at each start, so the
	// database is in one of its own, inside the instance's.
	assert.Contains(t, config, `path = "db/netronome.db"`+"\n")

	// The hook gets the password as it is, in its environment, and the
	// address netronome answers on.
	hook := r.Hooks.PostInstall
	require.NotNil(t, hook)

	hookEnv := make(map[string]string, len(hook.Env))

	for name, text := range hook.Env {
		hookEnv[name], err = recipe.Render(text, values)
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{
		"PORT":     "7576",
		"BASE_URL": "/netronome2",
		"USERNAME": "ze0s",
		"PASSWORD": "pass\"word",
	}, hookEnv)

	// It runs on the machine for either source, with tools the image has no
	// say in.
	assert.Equal(t, []string{"curl", "jq"}, r.Hooks.Packages())
}

// The hook signs the owner up under the base URL while netronome has no
// user, and leaves a user that is there alone.
func TestNetronomeHook(t *testing.T) {
	for _, tool := range []string{"curl", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}

	c, err := NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("netronome")
	require.NoError(t, err)

	script := r.Scripts[r.Hooks.PostInstall.Script]

	tests := []struct {
		name       string
		baseURL    string
		status     string
		register   int
		wantSignUp bool
		wantErr    string
	}{
		{name: "no_user", status: `{"hasUsers":false,"oidcConfigured":false}`, register: http.StatusCreated, wantSignUp: true},
		{name: "base_url", baseURL: "/netronome", status: `{"hasUsers":false}`, register: http.StatusCreated, wantSignUp: true},
		// A user signed up in the web UI, or by an earlier install, stays.
		{name: "user_there", status: `{"hasUsers":true}`},
		// netronome answers a refusal with a 500, such as a user signed up
		// between the two requests.
		{name: "refused", status: `{"hasUsers":false}`, register: http.StatusInternalServerError, wantSignUp: true, wantErr: `netronome refused the owner's sign-up with status 500: {"error":"request_failed","message":"registration disabled: user already exists"}`},
		{name: "no_status", status: `<html></html>`, wantErr: "with no registration status"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var signUp map[string]any

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch {
				case req.Method == http.MethodGet && req.URL.Path == tt.baseURL+"/api/auth/status":
					_, _ = w.Write([]byte(tt.status))
				case req.Method == http.MethodPost && req.URL.Path == tt.baseURL+"/api/auth/register":
					assert.Equal(t, "application/json", req.Header.Get("Content-Type"))
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&signUp))
					w.WriteHeader(tt.register)

					if tt.register >= http.StatusBadRequest {
						_, _ = w.Write([]byte(`{"error":"request_failed","message":"registration disabled: user already exists"}`))
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			cmd := exec.CommandContext(t.Context(), bash, "-c", script)
			cmd.Env = []string{
				"PATH=/usr/bin:/bin",
				"PORT=" + strings.TrimPrefix(srv.URL, "http://127.0.0.1:"),
				"BASE_URL=" + tt.baseURL,
				"USERNAME=ze0s",
				"PASSWORD=pass\"word",
			}

			out, err := cmd.CombinedOutput()

			// Close waits for the handlers, which signUp was written in.
			srv.Close()

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, string(out), tt.wantErr)
			} else {
				require.NoError(t, err, string(out))
			}

			if !tt.wantSignUp {
				assert.Nil(t, signUp)

				return
			}

			assert.Equal(t, map[string]any{"username": "ze0s", "password": "pass\"word"}, signUp)
		})
	}
}
