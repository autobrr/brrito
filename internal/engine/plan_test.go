package engine

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/recipes"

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

// digestOf is the digest of one recipe of a catalog.
func digestOf(t *testing.T, finder recipeFinder, name string) string {
	t.Helper()

	r, err := finder.FindByName(name)
	require.NoError(t, err)
	require.NotEmpty(t, r.Digest)

	return r.Digest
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
		Owner:        "ze0s",
		Name:         "demo",
		Recipe:       "demo",
		RecipeDigest: digestOf(t, e.recipes, "demo"),
		LockOrigin:   recipe.LockEmbedded,
		Source:       "prebuilt",
		Version:      "2.0.0",
		// peer_port has no default, so it got the first free port.
		Inputs: map[string]string{"host": "127.0.0.1", "port": "7474", "peer_port": "10000"},
	}, plan.Instance)

	assert.Equal(t, []string{
		"none package ca-certificates",
		"create artifact /var/lib/brrito/instances/ze0s/demo/current",
		"create dir /home/ze0s/.config/demo",
		"create dir /home/ze0s/.config/demo/logs",
		"create file /home/ze0s/.config/demo/config.toml",
		"create file /home/ze0s/.config/demo/managed.conf",
		"create unit brrito-demo.service",
	}, summary(plan))

	assert.Equal(t, "http://127.0.0.1:7474/healthz", plan.Health)
	assert.True(t, plan.Changes())

	artifact, ok := plan.Steps[1].resource.(*resource.Artifact)
	require.True(t, ok)
	assert.Equal(t, "https://example.com/demo_2.0.0_linux_x86_64.tar.gz", artifact.URL)
	assert.Equal(t, testStoreDir+"/demo/"+store.Artifact{Version: "2.0.0", SHA256: testSHA256, Format: store.FormatTarGz, Bins: []string{"demo"}}.ID(), artifact.Dir)

	owner := resource.Owner{UID: 1000, GID: 1000}

	dir, ok := plan.Steps[2].resource.(*resource.Dir)
	require.True(t, ok)
	assert.Equal(t, resource.Perm(0o700), dir.Perm)
	assert.Equal(t, owner, dir.Owner)

	// A directory whose recipe names no permission gets the usual one.
	logs, ok := plan.Steps[3].resource.(*resource.Dir)
	require.True(t, ok)
	assert.Equal(t, resource.Perm(0o755), logs.Perm)

	config, ok := plan.Steps[4].resource.(*resource.File)
	require.True(t, ok)
	assert.Equal(t, resource.ModeSeed, config.Mode)
	assert.Equal(t, resource.Perm(0o600), config.Perm)
	assert.Equal(t, owner, config.Owner)
	assert.Equal(t, sum("host = \"127.0.0.1\"\nport = 7474\n"), config.SHA256)

	managed, ok := plan.Steps[5].resource.(*resource.File)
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
	assert.Equal(t, `# Written by brrito. A change made here is undone by the next apply.
[Unit]
Description=A demo app, 100%% made up (demo)
After=network-online.target
Wants=network-online.target

[Service]
Type=exec
User=ze0s
Environment="DEMO_BANNER=say \"hi\" to C:\\demo, 100%% of the time"
Environment="DEMO_HOST=127.0.0.1"
ExecStart=/var/lib/brrito/instances/ze0s/demo/current/bin/demo --config=/home/ze0s/.config/demo --port=7474
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
`, text)
}

// An input is text from whoever runs brrito, and it lands in a file systemd
// reads as root. Nothing in it may end its value or start a setting.
func TestPlan_UnitText_InputStaysOneValue(t *testing.T) {
	e, _, _ := newEngine(t)

	// A line break never gets as far as the unit.
	_, err := e.resolve(t.Context(), Request{
		Recipe: "demo",
		Owner:  "ze0s",
		Set:    map[string]string{"host": "0.0.0.0\nExecStartPre=/bin/evil"},
	})
	require.EqualError(t, err, "invalid value for input 'host': value has a control character, such as a line break or a tab, at byte 7")

	i, err := e.resolve(t.Context(), Request{
		Recipe: "demo",
		Owner:  "ze0s",
		Set:    map[string]string{"host": "0.0.0.0\" EVIL=1 ExecStartPre=/bin/evil %h \\"},
	})
	require.NoError(t, err)

	text, err := i.unitText()
	require.NoError(t, err)

	assert.Contains(t, text, `
Environment="DEMO_HOST=0.0.0.0\" EVIL=1 ExecStartPre=/bin/evil %%h \\"
ExecStart=`)

	// State from before brrito refused line breaks could still hold one, and
	// the unit keeps it to one line.
	i.values[recipe.VarInput("host")] = "0.0.0.0\nExecStartPre=/bin/evil"

	text, err = i.unitText()
	require.NoError(t, err)
	assert.Contains(t, text, "\nEnvironment=\"DEMO_HOST=0.0.0.0 ExecStartPre=/bin/evil\"\nExecStart=")
}

// A recipe without an environment gets the unit it always got.
func TestPlan_UnitText_NoEnvironment(t *testing.T) {
	e, _, _ := newEngine(t)

	i, err := e.resolve(t.Context(), demoRequest)
	require.NoError(t, err)

	i.recipe.Service.Env = nil

	text, err := i.unitText()
	require.NoError(t, err)
	assert.Contains(t, text, "\nUser=ze0s\nExecStart=/var/lib/brrito/")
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
		"none package ca-certificates",
		"create artifact /var/lib/brrito/instances/ze0s/demo-racing/current",
		"create dir /home/ze0s/.config/demo-racing",
		"create dir /home/ze0s/.config/demo-racing/logs",
		"create file /home/ze0s/.config/demo-racing/config.toml",
		"create file /home/ze0s/.config/demo-racing/managed.conf",
		"create unit brrito-demo-racing.service",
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

			plan, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: tt.inputs})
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
		"none package ca-certificates",
		"create artifact /var/lib/brrito/instances/ze0s/demo/current",
		"create dir /home/ze0s/.config/demo",
		"create dir /home/ze0s/.config/demo/logs",
		"create file /home/ze0s/.config/demo/config.toml",
		"create file /home/ze0s/.config/demo/managed.conf",
		"create unit brrito-demo.service",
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
		Set:     map[string]string{"host": "127.0.0.1", "port": "7474"},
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
			request: Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"prot": "7474"}},
			wantErr: "recipe demo has no input or variant 'prot'",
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
			wantErr: "recipe demo has no arm64 download of version 1.0.0",
		},
		{
			name:    "required_input",
			request: Request{Recipe: "required", Owner: "ze0s"},
			wantErr: "input 'token' has no default and needs a value",
		},
		{
			// brrito writes as root, so an input must not pick the place.
			name:    "path_out_of_config_dir",
			request: Request{Recipe: "required", Owner: "ze0s", Set: map[string]string{"token": "../../../../etc/cron.d"}},
			wantErr: "leads out of the config directory: /etc/cron.d/config.toml",
		},
		{
			// The config directory of another instance starts with the same
			// text, and is still not this one's.
			name:    "path_into_a_sibling",
			request: Request{Recipe: "required", Owner: "ze0s", Set: map[string]string{"token": "../required-two"}},
			wantErr: "leads out of the config directory: /home/ze0s/.config/required-two/config.toml",
		},
		{
			name: "other_recipe_has_the_name",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				require.NoError(t, repo.Store(recordedDemo()))
			},
			request: Request{Recipe: "required", Owner: "ze0s", Name: "demo", Set: map[string]string{"token": "abc"}},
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
			wantErr: "state holds a resource of kind 'route', which this brrito does not know",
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
		{
			// brrito works as root, so it would write into the directory it
			// runs in.
			name: "owner_without_home",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				f.AddUser(host.User{Name: "nohome", UID: 1001, GID: 1001})
			},
			request: Request{Recipe: "demo", Owner: "nohome"},
			wantErr: "owner nohome has the home directory '', and an instance needs one of its own",
		},
		{
			name: "owner_with_a_relative_home",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				f.AddUser(host.User{Name: "relative", UID: 1001, GID: 1001, Home: "home/relative"})
			},
			request: Request{Recipe: "demo", Owner: "relative"},
			wantErr: "owner relative has the home directory 'home/relative'",
		},
		{
			name: "owner_home_is_the_root_directory",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				f.AddUser(host.User{Name: "daemon", UID: 1, GID: 1, Home: "/"})
			},
			request: Request{Recipe: "demo", Owner: "daemon"},
			wantErr: "owner daemon has the home directory '/'",
		},
		{
			// Only the version the instance runs comes from state.
			name: "unlisted_version_asked",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				require.NoError(t, repo.Store(runningUnlisted()))
			},
			request: Request{Recipe: "demo", Owner: "ze0s", Version: "0.8.0"},
			wantErr: "recipe demo has no version 0.8.0",
		},
		{
			name: "running_version_unlisted_and_not_on_record",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				recorded := runningUnlisted()
				recorded.Resources = nil
				require.NoError(t, repo.Store(recorded))
			},
			request: demoRequest,
			wantErr: "instance ze0s/demo runs demo 0.9.0, which the recipe no longer lists: install a version it lists, such as 2.0.0",
		},
		{
			// An artifact of another version on record says nothing about
			// where this one came from.
			name: "running_version_unlisted_and_another_on_record",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				recorded := runningUnlisted()
				recorded.Version = "0.9.1"
				require.NoError(t, repo.Store(recorded))
			},
			request: demoRequest,
			wantErr: "instance ze0s/demo runs demo 0.9.1, which the recipe no longer lists",
		},
		{
			name: "running_build_missing_and_not_on_record",
			prepare: func(t *testing.T, e *Engine, f *host.Fake, repo *state.Repo) {
				e.arch = "arm64"
				require.NoError(t, repo.Store(recordedDemo()))
			},
			request: demoRequest,
			wantErr: "recipe demo has no arm64 download of version 1.0.0",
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

// runningUnlisted is a demo instance on a version its lock no longer lists,
// with the artifact as an earlier apply recorded it.
func runningUnlisted() *state.Instance {
	recorded := recordedDemo()
	recorded.Version = "0.9.0"
	recorded.Resources = []state.Resource{{
		Kind: "artifact",
		ID:   "/var/lib/brrito/instances/ze0s/demo/current",
		Attrs: jsontext.Value(`{"app":"demo","version":"0.9.0","url":"https://example.com/demo_0.9.0.tar.gz",` +
			`"sha256":"` + testSHA256 + `","bins":["demo","democtl"],"dir":"/opt/brrito/store/demo/0.9.0"}`),
	}}

	return recorded
}

// A later brrito may no longer list the version an instance runs. The
// instance can still be changed, repaired and checked on it, from what state
// keeps of where it came from.
func TestPlan_VersionLeftTheLock(t *testing.T) {
	tests := []struct {
		name    string
		version string
		arch    string
	}{
		{name: "not_asked"},
		{name: "asked_as_it_runs", version: "0.9.0"},
		{name: "on_another_arch", arch: "arm64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, repo := newEngine(t)
			e.arch = cmp.Or(tt.arch, e.arch)
			require.NoError(t, repo.Store(runningUnlisted()))

			plan, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: tt.version, Set: map[string]string{"host": "127.0.0.1"}})
			require.NoError(t, err)
			assert.Equal(t, "0.9.0", plan.Instance.Version)
			assert.Equal(t, "127.0.0.1", plan.Instance.Inputs["host"])

			artifact, ok := plan.Steps[1].resource.(*resource.Artifact)
			require.True(t, ok)
			assert.Equal(t, "https://example.com/demo_0.9.0.tar.gz", artifact.URL)
			assert.Equal(t, testSHA256, artifact.SHA256)
			assert.Equal(t, []string{"demo", "democtl"}, artifact.Bins)
		})
	}
}

// An instance whose recipe left the catalog keeps its state, and nothing
// says which of its inputs are ports. It does not stop other installs.
func TestPlan_OtherRecipeGone(t *testing.T) {
	e, _, repo := newEngine(t)

	gone := recordedDemo()
	gone.Name = "gone"
	gone.Recipe = "gone"
	require.NoError(t, repo.Store(gone))

	_, err := e.Plan(t.Context(), demoRequest)
	require.NoError(t, err)
}

// Only another instance's port inputs hold ports, whatever its other inputs
// look like.
func TestPlan_OtherInstanceStringInput(t *testing.T) {
	e, _, repo := newEngine(t)

	first := recordedDemo()
	first.Inputs = map[string]string{"host": "7475", "port": "7474", "peer_port": "10000"}
	require.NoError(t, repo.Store(first))

	plan, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "demo-two"})
	require.NoError(t, err)
	assert.Equal(t, "7475", plan.Instance.Inputs["port"])
}

func TestPlan_Changes(t *testing.T) {
	assert.False(t, (&Plan{}).Changes())
	assert.False(t, (&Plan{Steps: []Step{{Action: ActionNone}, {Action: ActionNone}}}).Changes())
	assert.True(t, (&Plan{Steps: []Step{{Action: ActionNone}, {Action: ActionDelete}}}).Changes())
}

// A port an instance keeps is its own while the app is stopped too, when no
// probe can see it.
func TestPlan_KeptPorts(t *testing.T) {
	tests := []struct {
		name     string
		recorded map[string]string
		inputs   map[string]string
		want     map[string]string
		wantErr  string
	}{
		{
			name:    "other_input_asks_for_it",
			inputs:  map[string]string{"peer_port": "7474"},
			wantErr: "input 'peer_port' is port 7474, which is in use",
		},
		{
			name:    "other_input_asks_for_it_and_it_is_asked_as_it_is",
			inputs:  map[string]string{"peer_port": "7474", "port": "7474"},
			wantErr: "input 'peer_port' is port 7474, which is in use",
		},
		{
			// Both move, so neither keeps a port.
			name:   "swap",
			inputs: map[string]string{"port": "51413", "peer_port": "7474"},
			want:   map[string]string{"port": "51413", "peer_port": "7474"},
		},
		{
			// A newer recipe brought peer_port, whose search starts where
			// port already is.
			name:     "new_input_searches_past_it",
			recorded: map[string]string{"host": "0.0.0.0", "port": "10000"},
			want:     map[string]string{"port": "10000", "peer_port": "10001"},
		},
		{
			// host is no port, whatever its value looks like.
			name:     "string_input_keeps_no_port",
			recorded: map[string]string{"host": "10001", "port": "10000"},
			want:     map[string]string{"host": "10001", "port": "10000", "peer_port": "10001"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, repo := newEngine(t)

			recorded := recordedDemo()
			if tt.recorded != nil {
				recorded.Inputs = tt.recorded
			}

			require.NoError(t, repo.Store(recorded))

			plan, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: tt.inputs})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)

			if _, ok := tt.want["host"]; !ok {
				tt.want["host"] = "0.0.0.0"
			}

			assert.Equal(t, tt.want, plan.Instance.Inputs)
		})
	}
}

// Two of a recipe's paths can render to one when an input is in them. Each
// resource would undo the other on every apply.
func TestPlan_PathsMeet(t *testing.T) {
	const paths = `
schema      = 1
name        = "paths"
description = "An app with an input in its paths"

[inputs.sub]
type = "string"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["paths"]

[[dir]]
path = "{{config_dir}}"
perm = "0700"

[[dir]]
path = "{{config_dir}}/{{inputs.sub}}"

[[file]]
path     = "{{config_dir}}/settings.conf"
template = "templates/settings.conf"
format   = "qt-ini"
mode     = "managed"
`

	tests := []struct {
		name    string
		sub     string
		wantErr string
	}{
		{name: "apart", sub: "data"},
		{name: "dir_on_dir", sub: "", wantErr: "paths '{{config_dir}}' and '{{config_dir}}/{{inputs.sub}}' of recipe paths both lead to /home/ze0s/.config/paths"},
		{name: "dir_on_dir_by_dots", sub: "data/..", wantErr: "both lead to /home/ze0s/.config/paths"},
		{name: "file_on_dir", sub: "settings.conf", wantErr: "paths '{{config_dir}}/{{inputs.sub}}' and '{{config_dir}}/settings.conf' of recipe paths both lead to /home/ze0s/.config/paths/settings.conf"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _ := newEngine(t)

			c, err := catalog.NewCatalog(fstest.MapFS{
				"paths/recipe.toml":             {Data: []byte(paths)},
				"paths/versions.lock":           {Data: []byte(demoLock)},
				"paths/templates/settings.conf": {Data: []byte("x\n")},
			})
			require.NoError(t, err)

			e.recipes = c

			_, err = e.Plan(t.Context(), Request{Recipe: "paths", Owner: "ze0s", Set: map[string]string{"sub": tt.sub}})
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// Every value goes into the command line as itself, whatever it holds. The
// arguments of this line were run on systemd 262, and the program got the
// home as it is written here, tab included, and --port=7474.
func TestPlan_UnitText_ExecValues(t *testing.T) {
	e, f, _ := newEngine(t)
	f.AddUser(host.User{Name: "odd$", UID: 1001, GID: 1001, Home: "/home/odd dir/$HOME 100% \"q\" 'a';b\\c\t"})

	i, err := e.resolve(t.Context(), Request{Recipe: "demo", Owner: "odd$"})
	require.NoError(t, err)

	text, err := i.unitText()
	require.NoError(t, err)

	// The program's path keeps its $, which systemd does not expand there.
	assert.Contains(t, text, "\nExecStart=/var/lib/brrito/instances/odd$/demo/current/bin/demo"+
		` --config=/home/odd\sdir/$$HOME\s100%%\s\"q\"\s\'a\'\x3bb\\c\x09/.config/demo --port=7474`+"\n")
}

// The recipe writes the command line in systemd's syntax, so its own % is
// doubled, and a space inside an expression does not end the program's word.
func TestPlan_UnitText_ExecTemplate(t *testing.T) {
	e, f, _ := newEngine(t)
	f.AddUser(host.User{Name: "odd$", UID: 1001, GID: 1001, Home: "/home/odd"})

	i, err := e.resolve(t.Context(), Request{Recipe: "demo", Owner: "odd$"})
	require.NoError(t, err)

	i.recipe.Service.Exec = "{{ bin }}/demo --log-format=100%s {{ inputs.port }}"

	text, err := i.unitText()
	require.NoError(t, err)
	assert.Contains(t, text, "\nExecStart=/var/lib/brrito/instances/odd$/demo/current/bin/demo --log-format=100%%s 7474\n")
}

// TestPlan_ShippedRecipes plans a first install of every recipe brrito ships,
// so a recipe the planner cannot handle fails here and not on a user's box.
func TestPlan_ShippedRecipes(t *testing.T) {
	shipped, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	for _, r := range shipped.List() {
		// A recipe with apt packages names some for each release, and one
		// can name releases it does not install on.
		releases := []string{"debian-13"}
		if r.Apt != nil || len(r.Unsupported) > 0 {
			releases = recipe.Releases
		}

		// An app that comes as a package is the machine's, and has no owner.
		req := Request{Recipe: r.Name, Owner: "ze0s"}
		if r.Machine() {
			req.Owner = ""
		}

		for _, arch := range []string{"amd64", "arm64"} {
			for _, release := range releases {
				t.Run(r.Name+"_"+arch+"_"+release, func(t *testing.T) {
					e, f, repo := newEngine(t)
					e.recipes = shipped
					e.arch = arch

					// An app that drives another names an instance of it,
					// which its owner has by then.
					for _, input := range r.Inputs {
						if input.Type != recipe.InputTypeInstance {
							continue
						}

						name, _ := input.DefaultString()

						provider := slices.IndexFunc(shipped.List(), func(other *recipe.Recipe) bool {
							return slices.Contains(other.Provides, input.Provides)
						})
						require.GreaterOrEqual(t, provider, 0, "no shipped recipe provides %s", input.Provides)

						require.NoError(t, repo.Store(&state.Instance{Owner: req.Owner, Name: name, Recipe: shipped.List()[provider].Name}))
					}

					// A recipe whose default is its build plans one, which
					// nothing compiles here.
					cache := testStateDir + "/cache"
					e.SetBuilder(build.NewBuilder(f, store.NewStore(f, nil, testStoreDir, cache), cache+"/build", testStateDir+"/builds"), testPatchesDir)

					// Debian and Ubuntu have the user from the start, for
					// whichever web server comes.
					f.AddUser(host.User{Name: "www-data", UID: 33, GID: 33, Home: "/var/www"})

					id, version, _ := strings.Cut(release, "-")
					require.NoError(t, f.WriteFile(osRelease, []byte("ID="+id+"\nVERSION_ID=\""+version+"\"\n"), 0o644))

					plan, err := e.Plan(t.Context(), req)

					if reason, ok := r.Unsupported[release]; ok {
						require.EqualError(t, err, "recipe "+r.Name+" does not install on "+release+": "+reason)

						return
					}

					require.NoError(t, err)
					assert.True(t, plan.Changes())
					assert.NotEmpty(t, plan.Steps)
				})
			}
		}
	}
}
