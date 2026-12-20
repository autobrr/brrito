package recipetest

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testWeb = `schema      = 1
name        = "web"
description = "A web app"

[inputs.port]
type    = "port"
default = 8080

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["web"]

[source.image]
image  = "ghcr.io/example/web"
config = "/config"
owner  = "user"

[service]
exec = "{{bin}}/web"

[health]
http = "/health"
port = "{{inputs.port}}"

[route]
port = "{{inputs.port}}"
`

	testWebLock = `schema = 1

[[version]]
version = "2.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/2.0.0/web.tar.gz"
sha256 = "2222222222222222222222222222222222222222222222222222222222222222"

[[version.image]]
arch   = ["amd64"]
image  = "ghcr.io/example/web:2.0.0"
digest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/1.0.0/web.tar.gz"
sha256 = "1111111111111111111111111111111111111111111111111111111111111111"

[[version.image]]
arch   = ["amd64"]
image  = "ghcr.io/example/web:1.0.0"
digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
`
)

func testCatalog(t *testing.T, more fstest.MapFS) *catalog.Catalog {
	t.Helper()

	fsys := fstest.MapFS{
		"web/recipe.toml":   {Data: []byte(testWeb)},
		"web/versions.lock": {Data: []byte(testWebLock)},
	}

	// The proxy and what runs containers are the shipped ones.
	for _, name := range []string{"nginx", "podman"} {
		require.NoError(t, fs.WalkDir(recipes.FS, name, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}

			data, err := fs.ReadFile(recipes.FS, path)
			fsys[path] = &fstest.MapFile{Data: data}

			return err
		}))
	}

	maps.Copy(fsys, more)

	c, err := catalog.NewCatalog(fsys)
	require.NoError(t, err)

	return c
}

// fakeMachine stands in for a machine with brrito on it. It keeps what an
// install, an upgrade, a remove and a repair do to the instances, the unit
// files and the paths a listing finds, and answers brrito's commands as
// brrito does, as far as the steps read them.
type fakeMachine struct {
	t *testing.T

	release   string
	instances map[string]*fakeInstance
	// paths are what a listing of the machine finds.
	paths []string
	// held is set when brrito.toml pins the instance's version.
	held bool

	// fail answers a command whose line has the key in it with the value,
	// as its stderr and exit 1.
	fail map[string]string
	// leave keeps a path in place that the purge would take.
	leave string
	// stale keeps the run of the unit across a restart.
	stale bool
	// changes has the apply change something.
	changes bool
	// digest is the recipe the state names, the test catalog's web when
	// it is empty.
	digest string
	// staleDigest has the state name another revision of the recipe.
	staleDigest bool
	// loginAgain has the proxy ask for its login again when it gets it.
	loginAgain bool
	// madeAtApply is a path the apply that routes the app makes.
	madeAtApply string

	calls []string
}

type fakeInstance struct {
	version string
	unit    string
	file    bool
	run     int
	source  string
}

func newFakeMachine(t *testing.T) *fakeMachine {
	return &fakeMachine{
		t:         t,
		release:   "debian-13",
		instances: map[string]*fakeInstance{},
		paths:     []string{"/etc", "/home", "/home/seedbox"},
		fail:      map[string]string{},
	}
}

func (m *fakeMachine) Exec(_ context.Context, command ...string) (incus.Result, error) {
	line := strings.Join(command, " ")
	m.calls = append(m.calls, line)

	for key, stderr := range m.fail {
		if strings.Contains(line, key) {
			return m.exit(1, "", stderr)
		}
	}

	switch command[0] {
	case "bash":
		return m.script(command[2], command[4:])
	case "brrito":
		return m.brrito(command[1:])
	case "rm":
		for _, instance := range m.instances {
			if unitFile(instance) == command[1] {
				instance.file = false
			}
		}

		return incus.Result{}, nil
	case "test":
		return m.test(command[1:])
	}

	m.t.Fatalf("the fake runs no %s", line)

	return incus.Result{}, nil
}

func (m *fakeMachine) exit(code int, stdout, stderr string) (incus.Result, error) {
	res := incus.Result{Stdout: stdout, Stderr: stderr, ExitCode: code}
	if code == 0 {
		return res, nil
	}

	return res, errors.New("command exited %d: %s", code, stderr)
}

func unitFile(instance *fakeInstance) string {
	if instance.source == recipe.SourceImage {
		return "/etc/containers/systemd/" + strings.TrimSuffix(instance.unit, ".service") + ".container"
	}

	return "/etc/systemd/system/" + instance.unit
}

func (m *fakeMachine) script(script string, args []string) (incus.Result, error) {
	switch {
	case strings.Contains(script, "/dev/tcp/github.com"), strings.Contains(script, "ca-certificates"),
		strings.Contains(script, "podman info"), strings.Contains(script, `[ ! -e "$1/data" ]`),
		strings.Contains(script, "/etc/hosts"):
		return incus.Result{}, nil
	case strings.Contains(script, "os-release"):
		return incus.Result{Stdout: m.release + "\namd64\n"}, nil
	case strings.Contains(script, "useradd"):
		return incus.Result{Stdout: "/home/" + args[0] + "\n"}, nil
	case strings.Contains(script, "find /etc"):
		return incus.Result{Stdout: strings.Join(m.paths, "\n") + "\n"}, nil
	case strings.Contains(script, "InvocationID"):
		for _, instance := range m.instances {
			if instance.unit == args[0] {
				return incus.Result{Stdout: fmt.Sprintf("run-%d\n", instance.run)}, nil
			}
		}
	case strings.Contains(script, "/dev/tcp/127.0.0.1/80"):
		proxy := "HTTP/1.1 401 Unauthorized\n Basic realm=\"brrito\"\n"
		if m.loginAgain || !strings.Contains(args[1], basicAuth(proxyUser, "secret")) {
			return incus.Result{Stdout: proxy}, nil
		}

		return incus.Result{Stdout: "HTTP/1.1 200 OK\n"}, nil
	case strings.Contains(script, "state.json"):
		digest := m.digest
		if digest == "" {
			r, err := testCatalog(m.t, nil).FindByName("web")
			require.NoError(m.t, err)

			digest = r.Digest
		}

		if m.staleDigest {
			digest = "sha256:0"
		}

		return incus.Result{Stdout: `{"recipe_digest":"` + digest + `","lock_origin":"` + recipe.LockEmbedded + `"}` + "\n"}, nil
	case strings.Contains(script, "list-units"):
		return incus.Result{}, nil
	}

	m.t.Fatalf("the fake runs no script %s", script)

	return incus.Result{}, nil
}

func (m *fakeMachine) test(args []string) (incus.Result, error) {
	exists := func(name string) bool {
		for _, instance := range m.instances {
			if unitFile(instance) == name {
				return instance.file
			}
		}

		return slices.Contains(m.paths, name)
	}

	switch {
	case args[0] == "!" && exists(args[2]):
		return m.exit(1, "", "")
	case args[0] != "!" && !exists(args[1]):
		return m.exit(1, "", "")
	}

	return incus.Result{}, nil
}

func (m *fakeMachine) brrito(args []string) (incus.Result, error) {
	var name string
	if len(args) > 1 {
		name = args[1]
	}

	instance := m.instances[name]

	switch args[0] {
	case "install":
		version := ""
		if i := slices.Index(args, "--version"); i >= 0 {
			version = args[i+1]
			m.held = version != recipe.Latest
		}

		source := recipe.SourcePrebuilt
		if i := slices.Index(args, "--source"); i >= 0 {
			source = args[i+1]
		}

		if instance != nil {
			return incus.Result{Stdout: "seedbox/" + name + " is up to date\n"}, nil
		}

		unit := "brrito-" + name + ".service"
		if name == "nginx" || name == "podman" {
			unit = name + ".service"
		}

		m.instances[name] = &fakeInstance{version: or(version, "2.0.0"), unit: unit, file: true, run: 1, source: source}
		m.paths = append(m.paths, "/home/seedbox/.config/"+name, "/var/lib/brrito/instances/seedbox/"+name)

		if name == "nginx" {
			m.paths = append(m.paths, "/etc/nginx")

			return incus.Result{Stdout: "nginx is installed\nbrrito apply routes web through nginx\n"}, nil
		}

		return incus.Result{Stdout: name + " is installed\n"}, nil
	case "status":
		if instance == nil {
			return m.exit(2, "", "no instance "+name)
		}

		out, err := json.Marshal(map[string]any{
			"name": name, "version": instance.version, "unit": instance.unit, "enabled": true, "active": "active",
			"health": map[string]any{"ok": true},
		})
		require.NoError(m.t, err)

		return incus.Result{Stdout: string(out) + "\n"}, nil
	case "upgrade":
		key := "seedbox/" + name

		switch {
		case m.held:
			return incus.Result{Stdout: key + " is up to date on 1.0.0\n" + key + " is held from 2.0.0 by its version in /etc/brrito/brrito.toml\n"}, nil
		case instance.version == "1.0.0":
			instance.version = "2.0.0"
			instance.run++

			return incus.Result{Stdout: key + " is moved from 1.0.0 to 2.0.0\n"}, nil
		}

		return incus.Result{Stdout: key + " is up to date on 2.0.0\n"}, nil
	case "doctor":
		if len(args) > 1 && instance != nil && !instance.file {
			return m.exit(1, "", "found problems")
		}

		if slices.Contains(args, "--output=json") {
			return incus.Result{Stdout: `[{"name":"` + name + `","route":"/` + name + `/"}]` + "\n"}, nil
		}

		return incus.Result{}, nil
	case "secret":
		return incus.Result{Stdout: "secret\n"}, nil
	case "restart":
		if !m.stale {
			instance.run++
		}

		return incus.Result{Stdout: "seedbox/" + name + " is restarted\n"}, nil
	case "repair":
		instance.file = true

		return incus.Result{}, nil
	case "apply":
		switch {
		case slices.Contains(args, "--dry-run"):
			var out strings.Builder

			for _, n := range slices.Sorted(maps.Keys(m.instances)) {
				label := "seedbox/" + n + " " + m.instances[n].version
				if n == "nginx" {
					label = n
				}

				if m.changes && n == "web" {
					fmt.Fprintf(&out, "%s\n  update unit brrito-web.service\n", label)
				} else {
					fmt.Fprintf(&out, "%s is up to date\n", label)
				}
			}

			return incus.Result{Stdout: out.String()}, nil
		case slices.Contains(args, "--output=json"):
			out := `{"type":"health_wait","owner":"seedbox","name":"web","url":"http://127.0.0.1:8080/health"}` + "\n"
			if m.changes {
				out += `{"type":"step","owner":"seedbox","name":"web","action":"update","kind":"unit","id":"brrito-web.service"}` + "\n"
			}

			return incus.Result{Stdout: out}, nil
		}

		m.paths = append(m.paths, "/etc/nginx/brrito/routes/web.conf")
		if m.madeAtApply != "" {
			m.paths = append(m.paths, m.madeAtApply)
		}

		return incus.Result{Stdout: "seedbox/web is up to date\nweb is served at /web/\n"}, nil
	case "remove":
		delete(m.instances, name)

		m.paths = slices.DeleteFunc(m.paths, func(p string) bool {
			return p == "/var/lib/brrito/instances/seedbox/"+name || p == "/etc/nginx/brrito/routes/"+name+".conf" ||
				slices.Contains(args, "--purge") && p == "/home/seedbox/.config/"+name && p != m.leave
		})

		return incus.Result{Stdout: "seedbox/" + name + " is removed\n"}, nil
	case "list":
		list := make([]map[string]string, 0, len(m.instances))
		for _, n := range slices.Sorted(maps.Keys(m.instances)) {
			list = append(list, map[string]string{"name": n})
		}

		out, err := json.Marshal(list)
		require.NoError(m.t, err)

		return incus.Result{Stdout: string(out)}, nil
	}

	m.t.Fatalf("the fake runs no brrito %s", strings.Join(args, " "))

	return incus.Result{}, nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

// steps hears the steps of a test.
type steps struct {
	started []string
	ended   []StepResult
}

func (s *steps) StepStarted(name string)     { s.started = append(s.started, name) }
func (s *steps) StepEnded(result StepResult) { s.ended = append(s.ended, result) }

func (s *steps) outcomes() map[string]Outcome {
	got := make(map[string]Outcome, len(s.ended))
	for _, result := range s.ended {
		got[result.Name] = result.Outcome
	}

	return got
}

func runTest(t *testing.T, m *fakeMachine, source string) (Result, *steps, error) {
	t.Helper()

	c := testCatalog(t, nil)

	r, err := c.FindByName("web")
	require.NoError(t, err)

	test := New(r, c, m, Options{Source: source})
	test.routeWait = time.Second

	heard := &steps{}
	result, err := test.Run(t.Context(), heard)

	return result, heard, err
}

func TestRun(t *testing.T) {
	m := newFakeMachine(t)

	result, heard, err := runTest(t, m, "")
	require.NoError(t, err)

	assert.Equal(t, Steps(), heard.started)
	require.Len(t, result.Steps, len(Steps()))

	for _, s := range result.Steps {
		assert.Equal(t, Passed, s.Outcome, "%s: %s", s.Name, s.Detail)
	}

	assert.Equal(t, "web", result.Recipe)
	assert.Equal(t, "prebuilt", result.Source)
	assert.Equal(t, "debian-13", result.Release)
	assert.Equal(t, "amd64", result.Arch)
	assert.Empty(t, result.Skipped)

	details := make(map[string]string, len(result.Steps))
	for _, s := range result.Steps {
		details[s.Name] = s.Detail
	}

	assert.Equal(t, map[string]string{
		StepMachine:    "debian-13 amd64, owner seedbox",
		StepInstall:    "web 1.0.0 from prebuilt",
		StepUpgrade:    "1.0.0 to 2.0.0",
		StepRoute:      "/web/ behind nginx: 401 without the login, 200 with it",
		StepRestart:    "a new run of brrito-web.service",
		StepRepair:     "doctor found /etc/systemd/system/brrito-web.service gone, and repair put it back",
		StepIdempotent: "brrito apply changed nothing",
		StepRemove:     "remove kept /home/seedbox/.config/web, and a purge of a second install left nothing",
	}, details)

	// The install is held at the version before, and the upgrade lets go
	// of it with an install of the newest.
	assert.Contains(t, m.calls, "brrito install web --owner seedbox --version 1.0.0")
	assert.Contains(t, m.calls, "brrito install web --owner seedbox --version latest")
	assert.Contains(t, m.calls, "brrito install nginx")
	assert.Contains(t, m.calls, "rm /etc/systemd/system/brrito-web.service")
	assert.Contains(t, m.calls, "brrito remove web --purge")
}

// A recipe from a directory runs every brrito command with the flag that
// lays it over the catalog.
func TestRun_Brrito(t *testing.T) {
	m := newFakeMachine(t)
	c := testCatalog(t, nil)

	r, err := c.FindByName("web")
	require.NoError(t, err)

	flagged := &fakeFlagged{fakeMachine: m}

	_, err = New(r, c, flagged, Options{Brrito: []string{"brrito", "--recipe-dir", "/x/web"}}).Run(t.Context(), &steps{})
	require.NoError(t, err)

	assert.Positive(t, flagged.brrito)
	assert.Zero(t, flagged.unflagged, "a brrito command ran without the flag")
}

// fakeFlagged counts the brrito commands that ran with the overlay flag,
// and passes them on without it.
type fakeFlagged struct {
	*fakeMachine

	brrito, unflagged int
}

func (f *fakeFlagged) Exec(ctx context.Context, command ...string) (incus.Result, error) {
	if command[0] == "brrito" {
		if len(command) > 2 && command[1] == "--recipe-dir" && command[2] == "/x/web" {
			f.brrito++
			command = append([]string{"brrito"}, command[3:]...)
		} else {
			f.unflagged++
		}
	}

	return f.fakeMachine.Exec(ctx, command...)
}

func TestRun_Image(t *testing.T) {
	m := newFakeMachine(t)
	// The registry is unreachable in the fake when /etc/hosts points it at
	// the machine, and the upgrade exits 1.
	m.fail["upgrade web"] = ""

	result, _, err := runTest(t, m, recipe.SourceImage)
	require.Error(t, err)

	// The fake fails every upgrade, and the first is the one that has to
	// say the pin holds.
	failed, ok := result.Failed()
	require.True(t, ok)
	assert.Equal(t, StepUpgrade, failed.Name)

	assert.Contains(t, m.calls, "brrito install podman")
	assert.Contains(t, m.calls, "brrito install web --owner seedbox --source image --version 1.0.0")
	assert.Equal(t, "debian-13 amd64, owner seedbox, podman", result.Steps[0].Detail)
}

// A release that has no Podman for the image skips the test, and runs no
// step after the machine.
func TestRun_Image_NoRuntime(t *testing.T) {
	m := newFakeMachine(t)
	m.release = "debian-12"

	result, heard, err := runTest(t, m, recipe.SourceImage)
	require.NoError(t, err)

	assert.Equal(t, "podman does not install on debian-12, so nothing runs the image: it ships Podman 4.3, and brrito runs containers through Quadlet, which came with Podman 4.4", result.Skipped)
	assert.Equal(t, []string{StepMachine}, heard.started)
	assert.Equal(t, map[string]Outcome{StepMachine: Skipped}, heard.outcomes())
	assert.NotContains(t, m.calls, "brrito install podman")
}

func TestRun_Fails(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(m *fakeMachine)
		wantStep string
		wantErr  string
	}{
		{
			name:     "install",
			setup:    func(m *fakeMachine) { m.fail["install web"] = "port 8080 is in use" },
			wantStep: StepInstall,
			wantErr:  "port 8080 is in use",
		},
		{
			name:     "restart_same_run",
			setup:    func(m *fakeMachine) { m.stale = true },
			wantStep: StepRestart,
			wantErr:  "unit brrito-web.service runs the run it ran before the restart",
		},
		{
			name:     "apply_changes",
			setup:    func(m *fakeMachine) { m.changes = true },
			wantStep: StepIdempotent,
			wantErr:  "brrito apply --dry-run would change something",
		},
		{
			name:     "purge_leaves_config",
			setup:    func(m *fakeMachine) { m.leave = "/home/seedbox/.config/web" },
			wantStep: StepRemove,
			wantErr:  "brrito remove --purge left /home/seedbox/.config/web",
		},
		{
			name:     "stale_digest",
			setup:    func(m *fakeMachine) { m.staleDigest = true },
			wantStep: StepUpgrade,
			wantErr:  "the state of web names recipe sha256:0",
		},
		{
			name:     "route_login_again",
			setup:    func(m *fakeMachine) { m.loginAgain = true },
			wantStep: StepRoute,
			wantErr:  `/web/ answered 401 (Basic realm="brrito") with the login of nginx`,
		},
		{
			// What the app makes while the apply restarts it is the app's,
			// and nothing of the proxy's.
			name:     "app_leaves_at_apply",
			setup:    func(m *fakeMachine) { m.madeAtApply = "/home/seedbox/Downloads" },
			wantStep: StepRemove,
			wantErr:  "the purge left /home/seedbox/Downloads",
		},
		{
			name:     "route_open",
			setup:    func(m *fakeMachine) { m.fail["/dev/tcp/127.0.0.1/80"] = "connection refused" },
			wantStep: StepRoute,
			wantErr:  "connection refused",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newFakeMachine(t)
			tt.setup(m)

			result, heard, err := runTest(t, m, "")
			require.Error(t, err)
			assert.ErrorContains(t, err, "recipe web failed its "+tt.wantStep+" step")
			assert.ErrorContains(t, err, tt.wantErr)

			failed, ok := result.Failed()
			require.True(t, ok)
			assert.Equal(t, tt.wantStep, failed.Name)

			// The first step that fails ends the test.
			assert.Equal(t, tt.wantStep, heard.started[len(heard.started)-1])
			assert.Equal(t, failed, result.Steps[len(result.Steps)-1])
		})
	}
}

// An app with a login of its own has none of the proxy's in front of it,
// and answers its own 401 through it.
func TestRun_OwnLogin(t *testing.T) {
	c := testCatalog(t, fstest.MapFS{
		"web/recipe.toml": {Data: []byte(strings.Replace(testWeb, "[route]\n", "[route]\nown_login = true\n", 1))},
	})

	r, err := c.FindByName("web")
	require.NoError(t, err)

	m := newFakeMachine(t)
	m.digest = r.Digest

	result, err := New(r, c, m, Options{}).Run(t.Context(), &steps{})
	require.NoError(t, err)
	assert.Equal(t, "/web/ behind nginx, which leaves the login to the app: 401 without it", result.Steps[3].Detail)
	assert.NotContains(t, m.calls, "brrito secret nginx password")
}

// With the registry unreachable the upgrade has to fail on the pull, and
// not for another reason.
func TestUnreachable(t *testing.T) {
	for name, tt := range map[string]struct {
		stderr  string
		wantErr string
	}{
		"pull":  {stderr: "Error: could not pull image: ghcr.io/example/web:2.0.0: dial tcp 127.0.0.1:443: connection refused"},
		"other": {stderr: "Error: could not read /etc/brrito/brrito.toml", wantErr: "brrito upgrade failed with ghcr.io unreachable, but not on the pull"},
	} {
		t.Run(name, func(t *testing.T) {
			c := testCatalog(t, nil)

			r, err := c.FindByName("web")
			require.NoError(t, err)

			m := newFakeMachine(t)
			m.instances["web"] = &fakeInstance{version: "1.0.0", unit: "brrito-web.service", file: true, run: 1, source: recipe.SourceImage}
			m.fail["upgrade web"] = tt.stderr

			test := New(r, c, m, Options{Source: recipe.SourceImage})
			test.previous = "1.0.0"

			err = test.unreachable(t.Context())
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A build readies the first builder that runs on the release: the
// container builder with Podman, and the host builder where Podman does
// not install. A release neither runs on skips.
func TestPrepare_Build(t *testing.T) {
	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName("qbittorrent")
	require.NoError(t, err)

	m := newFakeMachine(t)

	detail, err := New(r, c, m, Options{Source: recipe.SourceBuild}).prepare(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "debian-13 amd64, owner seedbox, the container builder on podman", detail)
	assert.Contains(t, m.calls, "brrito install podman")

	m = newFakeMachine(t)
	m.release = "debian-12"

	_, err = New(r, c, m, Options{Source: recipe.SourceBuild}).prepare(t.Context())
	require.EqualError(t, err, "no builder of qbittorrent runs on debian-12: "+
		"the container builder needs podman, which does not install on debian-12: it ships Podman 4.3, and brrito runs containers through Quadlet, which came with Podman 4.4; "+
		"the host builder does not run on debian-12: it ships Qt 6.4 and Boost 1.74, and qBittorrent needs Qt 6.6 and Boost 1.76")
	assert.NotContains(t, m.calls, "brrito install podman")
}

func TestRun_UnknownSource(t *testing.T) {
	_, heard, err := runTest(t, newFakeMachine(t), recipe.SourceBuild)
	require.EqualError(t, err, "recipe web has no build source, only prebuilt, image")
	assert.True(t, errors.IsInvalid(err))
	assert.Empty(t, heard.started)
}

// A recipe the release refuses skips the test.
func TestRun_Unsupported(t *testing.T) {
	c := testCatalog(t, nil)

	r, err := c.FindByName("podman")
	require.NoError(t, err)

	m := newFakeMachine(t)
	m.release = "debian-12"

	result, err := New(r, c, m, Options{}).Run(t.Context(), &steps{})
	require.NoError(t, err)
	assert.Equal(t, "recipe podman does not install on debian-12: it ships Podman 4.3, and brrito runs containers through Quadlet, which came with Podman 4.4", result.Skipped)
}

// A lock with one version has nothing to upgrade from, and a recipe with
// no route nothing to route.
func TestRun_SkipsWhatDoesNotApply(t *testing.T) {
	lock, _, _ := strings.Cut(testWebLock, "[[version]]\nversion = \"1.0.0\"")
	c := testCatalog(t, fstest.MapFS{
		"web/recipe.toml":   {Data: []byte(strings.Replace(testWeb, "[route]\nport = \"{{inputs.port}}\"\n", "", 1))},
		"web/versions.lock": {Data: []byte(lock)},
	})

	r, err := c.FindByName("web")
	require.NoError(t, err)

	m := newFakeMachine(t)
	heard := &steps{}

	result, err := New(r, c, m, Options{}).Run(t.Context(), heard)
	require.NoError(t, err)

	assert.Equal(t, map[string]Outcome{
		StepMachine: Passed, StepInstall: Passed, StepUpgrade: Skipped, StepRoute: Skipped,
		StepRestart: Passed, StepRepair: Passed, StepIdempotent: Passed, StepRemove: Passed,
	}, heard.outcomes())
	assert.Equal(t, "the lock has one version of the prebuilt source for amd64, so there is nothing to move from", result.Steps[2].Detail)
	assert.Equal(t, "the recipe has no [route]", result.Steps[3].Detail)

	// The install takes the newest without a pin.
	assert.Contains(t, m.calls, "brrito install web --owner seedbox")
	assert.NotContains(t, m.calls, "brrito install nginx")
}

func TestInstalls(t *testing.T) {
	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	find := func(name string) *recipe.Recipe {
		r, err := c.FindByName(name)
		require.NoError(t, err)

		return r
	}

	assert.Equal(t, []string{"sonarr", "nginx"}, Installs(find("sonarr"), c, recipe.SourcePrebuilt))
	assert.Equal(t, []string{"sonarr", "podman", "nginx"}, Installs(find("sonarr"), c, recipe.SourceImage))
	assert.Equal(t, []string{"rutorrent", "rtorrent", "nginx"}, Installs(find("rutorrent"), c, recipe.SourcePrebuilt))
	assert.Equal(t, []string{"rtorrent"}, Installs(find("rtorrent"), c, recipe.SourcePrebuilt))
	assert.Equal(t, []string{"qbittorrent", "podman", "nginx"}, Installs(find("qbittorrent"), c, recipe.SourceBuild))
	// A proxy is routed behind none.
	assert.Equal(t, []string{"caddy"}, Installs(find("caddy"), c, recipe.SourcePrebuilt))

	assert.Equal(t, []string{"sonarr"}, About(find("sonarr"), c))
	assert.Equal(t, []string{"rutorrent", "rtorrent"}, About(find("rutorrent"), c))
}

func TestUpToDate(t *testing.T) {
	require.NoError(t, upToDate("nginx is up to date\nseedbox/web 2.0.0 is up to date\n", "seedbox/web"))

	require.EqualError(t, upToDate("nginx is up to date\n", "seedbox/web"), "brrito apply --dry-run does not list seedbox/web:\nnginx is up to date\n")
	require.ErrorContains(t, upToDate("seedbox/web 2.0.0\n  update unit brrito-web.service\n", "seedbox/web"), "brrito apply --dry-run would change something")
	// Another instance whose name starts with the app's is not the app.
	require.ErrorContains(t, upToDate("seedbox/web2 2.0.0 is up to date\n", "seedbox/web"), "does not list seedbox/web")
}

// An apply whose dry run changes nothing can still act, as an apply that
// restarts the app does.
func TestChanges(t *testing.T) {
	changed, err := changes(`{"type":"health_wait","owner":"seedbox","name":"web","url":"http://127.0.0.1:8080/health"}
{"type":"healthy","owner":"seedbox","name":"web","url":"http://127.0.0.1:8080/health"}
`)
	require.NoError(t, err)
	assert.Empty(t, changed)

	changed, err = changes(`{"type":"step","owner":"seedbox","name":"web","action":"update","kind":"unit","id":"brrito-web.service"}
{"type":"step_done","owner":"seedbox","name":"web","action":"update","kind":"unit","id":"brrito-web.service"}
{"type":"restart","owner":"seedbox","name":"web","kind":"unit","id":"brrito-web.service"}
`)
	require.NoError(t, err)
	assert.Equal(t, []string{"web update unit brrito-web.service", "web restart unit brrito-web.service"}, changed)

	_, err = changes("web is up to date\n")
	require.Error(t, err)
}

func TestBeside(t *testing.T) {
	c := testCatalog(t, nil)

	r, err := c.FindByName("web")
	require.NoError(t, err)

	test := New(r, c, newFakeMachine(t), Options{})
	test.ownerHome = "/home/seedbox"

	for name, want := range map[string]bool{
		"/opt/brrito/store/web":                                          true,
		"/var/lib/brrito/cache":                                          true,
		"/var/lib/brrito/instances":                                      true,
		"/var/lib/brrito/instances/seedbox/web":                          false,
		"/var/lib/brrito/secrets":                                        true,
		"/var/lib/brrito/secrets/seedbox/web.json":                       false,
		"/etc/brrito/brrito.toml":                                        true,
		"/etc/php/8.4/fpm/php.ini":                                       true,
		"/etc/nginx/brrito/routes/web.conf":                              false,
		"/etc/nginx/conf.d/brrito.conf":                                  true,
		"/etc/web/config.toml":                                           false,
		"/etc/cron.d/web":                                                false,
		"/etc/sudoers.d/web":                                             false,
		"/etc/webhook.conf":                                              true,
		"/etc/systemd/system/brrito-web.service":                         false,
		"/etc/systemd/system/brrito-other.service":                       false,
		"/etc/containers/systemd/brrito-web.container":                   false,
		"/etc/systemd/system/timers.target.wants/phpsessionclean.timer":  true,
		"/etc/systemd/system/multi-user.target.wants/brrito-web.service": false,
		"/home/seedbox/.config":                                          true,
		"/home/seedbox/.config/web":                                      false,
		"/usr/local/lib/python3.13":                                      true,
		"/usr/local/bin/web":                                             false,
	} {
		assert.Equal(t, want, test.beside(name), name)
	}

	// The package of a packaged recipe stays after a remove, and with it
	// what apt put in /etc.
	nginx, err := c.FindByName("nginx")
	require.NoError(t, err)

	test = New(nginx, c, newFakeMachine(t), Options{})
	assert.True(t, test.beside("/etc/nginx/nginx.conf"))
	assert.False(t, test.beside("/etc/systemd/system/brrito-nginx.service"))
}

// A purge takes nothing that was there before the install, in /etc
// either, but for brrito's own.
func TestNoStrays(t *testing.T) {
	c := testCatalog(t, nil)

	r, err := c.FindByName("web")
	require.NoError(t, err)

	test := New(r, c, newFakeMachine(t), Options{})
	test.ownerHome = "/home/seedbox"
	test.before = []string{"/etc/brrito/brrito.toml", "/etc/hosts", "/etc/php/8.4/fpm/php.ini", "/var/lib/brrito/cache"}

	require.NoError(t, test.noStrays([]string{"/etc/hosts", "/etc/php/8.4/fpm/php.ini", "/etc/php/8.4/fpm/pool.d/www.conf"}))
	require.EqualError(t, test.noStrays([]string{"/etc/brrito/brrito.toml", "/var/lib/brrito/cache", "/etc/cron.d/web"}),
		"the purge left /etc/cron.d/web; gone since the install: /etc/hosts, /etc/php/8.4/fpm/php.ini")
}
