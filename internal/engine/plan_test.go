package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"testing"

	"github.com/autobrr/bale/internal/catalog"
	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/internal/resource"
	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/internal/store"
	"github.com/autobrr/bale/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var demoRequest = Request{Recipe: "demo", Owner: "ze0s"}

// summary lists a plan's steps one per line, which reads better in a failed
// assertion than the structs do.
func summary(plan *Plan) []string {
	lines := make([]string, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		lines = append(lines, step.Action.String()+" "+step.Kind+" "+step.ID)
	}

	return lines
}

func sum(content string) string {
	hash := sha256.Sum256([]byte(content))

	return hex.EncodeToString(hash[:])
}

// recordedDemo is a demo instance as an earlier apply would have left it in
// state, on other values than the recipe's defaults.
func recordedDemo() *state.Instance {
	return &state.Instance{
		Owner:   "ze0s",
		Name:    "demo",
		Recipe:  "demo",
		Source:  "prebuilt",
		Version: "1.0.0",
		Inputs:  map[string]string{"host": "0.0.0.0", "port": "7474", "peer_port": "51413"},
	}
}

func TestPlan_NewInstance(t *testing.T) {
	e, _, _ := newEngine(t)

	plan, err := e.Plan(t.Context(), demoRequest)
	require.NoError(t, err)

	assert.Equal(t, state.Instance{
		Owner:   "ze0s",
		Name:    "demo",
		Recipe:  "demo",
		Source:  "prebuilt",
		Version: "2.0.0",
		// peer_port has no default, so it got the first free port.
		Inputs: map[string]string{"host": "127.0.0.1", "port": "7474", "peer_port": "10000"},
	}, plan.Instance)

	assert.Equal(t, []string{
		"create artifact /var/lib/bale/instances/ze0s/demo/current",
		"create dir /home/ze0s/.config/demo",
		"create dir /home/ze0s/.config/demo/logs",
		"create file /home/ze0s/.config/demo/config.toml",
		"create file /home/ze0s/.config/demo/managed.conf",
		"create unit bale-demo.service",
	}, summary(plan))

	assert.Equal(t, "http://127.0.0.1:7474/healthz", plan.Health)
	assert.True(t, plan.Changes())

	artifact, ok := plan.Steps[0].resource.(*resource.Artifact)
	require.True(t, ok)
	assert.Equal(t, "https://example.com/demo_2.0.0_linux_x86_64.tar.gz", artifact.URL)
	assert.Equal(t, testStoreDir+"/demo/"+store.Artifact{Version: "2.0.0", SHA256: testSHA256, Bins: []string{"demo"}}.ID(), artifact.Dir)

	owner := resource.Owner{UID: 1000, GID: 1000}

	dir, ok := plan.Steps[1].resource.(*resource.Dir)
	require.True(t, ok)
	assert.Equal(t, resource.Perm(0o700), dir.Perm)
	assert.Equal(t, owner, dir.Owner)

	// A directory whose recipe names no permission gets the usual one.
	logs, ok := plan.Steps[2].resource.(*resource.Dir)
	require.True(t, ok)
	assert.Equal(t, resource.Perm(0o755), logs.Perm)

	config, ok := plan.Steps[3].resource.(*resource.File)
	require.True(t, ok)
	assert.Equal(t, resource.ModeSeed, config.Mode)
	assert.Equal(t, resource.Perm(0o600), config.Perm)
	assert.Equal(t, owner, config.Owner)
	assert.Equal(t, sum("host = \"127.0.0.1\"\nport = 7474\n"), config.SHA256)

	managed, ok := plan.Steps[4].resource.(*resource.File)
	require.True(t, ok)
	assert.Equal(t, resource.ModeManaged, managed.Mode)
	assert.Equal(t, resource.Perm(0o644), managed.Perm)
	assert.Equal(t, sum("peer_port=10000\n"), managed.SHA256)
}

func TestPlan_UnitText(t *testing.T) {
	e, _, _ := newEngine(t)

	i, err := e.resolve(t.Context(), demoRequest)
	require.NoError(t, err)

	text, err := i.unitText()
	require.NoError(t, err)

	// The description holds a percent sign, which systemd would read as the
	// start of a specifier if it were not doubled. The environment goes in
	// name order, each variable quoted as one value.
	assert.Equal(t, `# Written by bale. A change made here is undone by the next apply.
[Unit]
Description=A demo app, 100%% made up (demo)
After=network-online.target
Wants=network-online.target

[Service]
Type=exec
User=ze0s
Environment="DEMO_BANNER=say \"hi\" to C:\\demo, 100%% of the time"
Environment="DEMO_HOST=127.0.0.1"
ExecStart=/var/lib/bale/instances/ze0s/demo/current/bin/demo --config=/home/ze0s/.config/demo --port=7474
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
`, text)
}

// An input is text from whoever runs bale, and it lands in a file systemd
// reads as root. Nothing in it may end its value or start a setting.
func TestPlan_UnitText_InputStaysOneValue(t *testing.T) {
	e, _, _ := newEngine(t)

	i, err := e.resolve(t.Context(), Request{
		Recipe: "demo",
		Owner:  "ze0s",
		Inputs: map[string]string{"host": "0.0.0.0\" EVIL=1\nExecStartPre=/bin/evil %h \\"},
	})
	require.NoError(t, err)

	text, err := i.unitText()
	require.NoError(t, err)

	assert.Contains(t, text, `
Environment="DEMO_HOST=0.0.0.0\" EVIL=1 ExecStartPre=/bin/evil %%h \\"
ExecStart=`)
}

// A recipe without an environment gets the unit it always got.
func TestPlan_UnitText_NoEnvironment(t *testing.T) {
	e, _, _ := newEngine(t)

	i, err := e.resolve(t.Context(), demoRequest)
	require.NoError(t, err)

	i.recipe.Service.Env = nil

	text, err := i.unitText()
	require.NoError(t, err)
	assert.Contains(t, text, "\nUser=ze0s\nExecStart=/var/lib/bale/")
	assert.NotContains(t, text, "Environment")
}

func TestPlan_SecondInstance(t *testing.T) {
	e, _, repo := newEngine(t)

	first := recordedDemo()
	first.Inputs = map[string]string{"host": "127.0.0.1", "port": "7474", "peer_port": "10000"}
	require.NoError(t, repo.Store(first))

	plan, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "demo-racing"})
	require.NoError(t, err)

	// Nothing of the second instance shares a name with the first, and it
	// got ports of its own without being told any.
	assert.Equal(t, []string{
		"create artifact /var/lib/bale/instances/ze0s/demo-racing/current",
		"create dir /home/ze0s/.config/demo-racing",
		"create dir /home/ze0s/.config/demo-racing/logs",
		"create file /home/ze0s/.config/demo-racing/config.toml",
		"create file /home/ze0s/.config/demo-racing/managed.conf",
		"create unit bale-demo-racing.service",
	}, summary(plan))
	assert.Equal(t, map[string]string{"host": "127.0.0.1", "port": "7475", "peer_port": "10001"}, plan.Instance.Inputs)
	assert.Equal(t, "http://127.0.0.1:7475/healthz", plan.Health)
}

func TestPlan_Ports(t *testing.T) {
	tests := []struct {
		name     string
		occupied []int
		inputs   map[string]string
		want     map[string]string
		wantErr  string
	}{
		{
			name: "defaults",
			want: map[string]string{"port": "7474", "peer_port": "10000"},
		},
		{
			name:     "preferred_in_use",
			occupied: []int{7474, 7475, 10000},
			want:     map[string]string{"port": "7476", "peer_port": "10001"},
		},
		{
			name:   "asked",
			inputs: map[string]string{"port": "8080", "peer_port": "51413"},
			want:   map[string]string{"port": "8080", "peer_port": "51413"},
		},
		{
			// peer_port comes first by name, and port may not take the same.
			name:    "asked_twice",
			inputs:  map[string]string{"port": "10000", "peer_port": "10000"},
			wantErr: "input 'port' is port 10000, which is in use",
		},
		{
			name:   "asked_takes_the_other_default",
			inputs: map[string]string{"peer_port": "7474"},
			want:   map[string]string{"port": "7475", "peer_port": "7474"},
		},
		{
			// A port the user named is never swapped for another.
			name:     "asked_in_use",
			occupied: []int{8080},
			inputs:   map[string]string{"port": "8080"},
			wantErr:  "input 'port' is port 8080, which is in use",
		},
		{
			name:    "asked_needs_root",
			inputs:  map[string]string{"port": "80"},
			wantErr: "input 'port' is '80' and has to be a port from 1024 to 65535",
		},
		{
			name:    "asked_too_high",
			inputs:  map[string]string{"port": "70000"},
			wantErr: "input 'port' is '70000' and has to be a port from 1024 to 65535",
		},
		{
			name:    "asked_no_number",
			inputs:  map[string]string{"port": "http"},
			wantErr: "input 'port' is 'http' and has to be a port from 1024 to 65535",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := newEngine(t)

			for _, port := range tt.occupied {
				f.OccupyPort(port)
			}

			plan, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Inputs: tt.inputs})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)

			tt.want["host"] = "127.0.0.1"
			assert.Equal(t, tt.want, plan.Instance.Inputs)
		})
	}
}

func TestPlan_Recorded(t *testing.T) {
	e, f, repo := newEngine(t)

	recorded := recordedDemo()
	recorded.Resources = []state.Resource{
		{Kind: "dir", ID: "/home/ze0s/.config/demo", Attrs: jsontext.Value(`{"perm":"0700","owner":{"uid":1000,"gid":1000}}`)},
		// Two files an older recipe wrote and this one no longer does.
		{Kind: "file", ID: "/home/ze0s/.config/demo/old.conf", Attrs: jsontext.Value(`{"mode":"managed","perm":"0644","owner":{"uid":1000,"gid":1000},"sha256":"abc"}`)},
		{Kind: "file", ID: "/home/ze0s/.config/demo/older.conf", Attrs: jsontext.Value(`{"mode":"managed","perm":"0644","owner":{"uid":1000,"gid":1000},"sha256":"abc"}`)},
	}
	require.NoError(t, repo.Store(recorded))

	// The instance runs, so its own ports are in use.
	f.OccupyPort(7474)
	f.OccupyPort(51413)

	plan, err := e.Plan(t.Context(), demoRequest)
	require.NoError(t, err)

	// Nothing the request left out moved off what was recorded: not the
	// version, though a newer one exists, and not the ports.
	assert.Equal(t, "1.0.0", plan.Instance.Version)
	assert.Equal(t, map[string]string{"host": "0.0.0.0", "port": "7474", "peer_port": "51413"}, plan.Instance.Inputs)

	assert.Equal(t, []string{
		"create artifact /var/lib/bale/instances/ze0s/demo/current",
		"create dir /home/ze0s/.config/demo",
		"create dir /home/ze0s/.config/demo/logs",
		"create file /home/ze0s/.config/demo/config.toml",
		"create file /home/ze0s/.config/demo/managed.conf",
		"create unit bale-demo.service",
		// What is no longer asked for goes last, the newest first.
		"delete file /home/ze0s/.config/demo/older.conf",
		"delete file /home/ze0s/.config/demo/old.conf",
	}, summary(plan))

	// A request still overrides what was recorded, and naming the port the
	// instance already has is not a conflict with itself.
	plan, err = e.Plan(t.Context(), Request{
		Recipe:  "demo",
		Owner:   "ze0s",
		Version: "2.0.0",
		Inputs:  map[string]string{"host": "127.0.0.1", "port": "7474"},
	})
	require.NoError(t, err)

	assert.Equal(t, "2.0.0", plan.Instance.Version)
	assert.Equal(t, map[string]string{"host": "127.0.0.1", "port": "7474", "peer_port": "51413"}, plan.Instance.Inputs)
}

func TestPlan_Errors(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo)
		request Request
		wantErr string
		wantIs  error
	}{
		{
			name:    "unknown_recipe",
			request: Request{Recipe: "nope", Owner: "ze0s"},
			wantErr: "could not find recipe: nope",
			wantIs:  catalog.ErrNotFound,
		},
		{
			name:    "unknown_owner",
			request: Request{Recipe: "demo", Owner: "nobody-here"},
			wantErr: "could not find owner of instance: nobody-here/demo",
			wantIs:  host.ErrUserNotFound,
		},
		{
			name:    "bad_name",
			request: Request{Recipe: "demo", Owner: "ze0s", Name: "Demo Two"},
			wantErr: "Demo Two",
		},
		{
			name:    "unknown_input",
			request: Request{Recipe: "demo", Owner: "ze0s", Inputs: map[string]string{"prot": "7474"}},
			wantErr: "recipe demo has no input 'prot'",
		},
		{
			name:    "unknown_version",
			request: Request{Recipe: "demo", Owner: "ze0s", Version: "3.0.0"},
			wantErr: "recipe demo has no version 3.0.0",
		},
		{
			name: "no_build_for_arch",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				e.arch = "arm64"
			},
			request: Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"},
			wantErr: "recipe demo has no arm64 build of version 1.0.0",
		},
		{
			name:    "required_input",
			request: Request{Recipe: "required", Owner: "ze0s"},
			wantErr: "input 'token' has no default and needs a value",
		},
		{
			// bale writes as root, so an input must not pick the place.
			name:    "path_out_of_config_dir",
			request: Request{Recipe: "required", Owner: "ze0s", Inputs: map[string]string{"token": "../../../../etc/cron.d"}},
			wantErr: "leads out of the config directory: /etc/cron.d/config.toml",
		},
		{
			name: "other_recipe_has_the_name",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				require.NoError(t, repo.Store(recordedDemo()))
			},
			request: Request{Recipe: "required", Owner: "ze0s", Name: "demo", Inputs: map[string]string{"token": "abc"}},
			wantErr: "instance ze0s/demo is an install of demo and not of required",
		},
		{
			name: "unknown_resource_in_state",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				recorded := recordedDemo()
				recorded.Resources = []state.Resource{{Kind: "route", ID: "/demo/"}}
				require.NoError(t, repo.Store(recorded))
			},
			request: demoRequest,
			wantErr: "state holds a resource of kind 'route', which this bale does not know",
		},
		{
			name: "file_where_the_config_dir_goes",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				require.NoError(t, f.MkdirAll(testHome+"/.config", 0o755))
				require.NoError(t, f.WriteFile(testHome+"/.config/demo", nil, 0o644))
			},
			request: demoRequest,
			wantErr: "could not plan instance: ze0s/demo: could not use /home/ze0s/.config/demo as a directory: a file is in the way",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newEngine(t)

			if tt.prepare != nil {
				tt.prepare(t, e, f, repo)
			}

			_, err := e.Plan(t.Context(), tt.request)
			require.ErrorContains(t, err, tt.wantErr)

			if tt.wantIs != nil {
				assert.ErrorIs(t, err, tt.wantIs)
			}
		})
	}
}

// TestPlan_ShippedRecipes plans a first install of every recipe bale ships,
// so a recipe the planner cannot handle fails here and not on a user's box.
func TestPlan_ShippedRecipes(t *testing.T) {
	shipped, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	for _, r := range shipped.List() {
		for _, arch := range []string{"amd64", "arm64"} {
			t.Run(r.Name+"_"+arch, func(t *testing.T) {
				e, _, _ := newEngine(t)
				e.recipes = shipped
				e.arch = arch

				plan, err := e.Plan(t.Context(), Request{Recipe: r.Name, Owner: "ze0s"})
				require.NoError(t, err)
				assert.True(t, plan.Changes())
				assert.NotEmpty(t, plan.Steps)
			})
		}
	}
}
