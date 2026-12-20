package engine

import (
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	boxRepository = "registry.example.com/demo/demo"
	boxDigest2    = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	boxDigest3    = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	boxImage2     = boxRepository + ":2.0.0@" + boxDigest2
	boxImage3     = boxRepository + ":3.0.0@" + boxDigest3
	boxPinned2    = boxRepository + "@" + boxDigest2
	boxPinned3    = boxRepository + "@" + boxDigest3

	boxUnitDir  = "/etc/containers/systemd"
	boxUnitPath = boxUnitDir + "/brrito-demo.container"
)

var (
	boxRequest = Request{Recipe: "demo", Owner: "ze0s", Source: recipe.SourceImage}
	podKey     = state.Key{Name: "podman"}
)

// boxSource is the demo app's image. Its arguments and environment hold
// what a unit file reads as its own syntax.
const boxSource = `
[source.image]
image  = "registry.example.com/demo/demo"
config = "/config"
owner  = "user"
exec   = ["--config=/config", "--port={{inputs.port}}", "--motd=a b"]

[source.image.env]
DEMO_HOST   = "{{inputs.host}}"
DEMO_HOME   = "{{data_root}}"
DEMO_BANNER = 'say "hi" to C:\demo, 100% of the $time'
`

// boxLock has a version that is out as an image alone, one that is out as
// both, and one from before the app had an image.
const boxLock = `
schema = 1

[[version]]
version = "3.0.0"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "registry.example.com/demo/demo:3.0.0"
digest = "` + boxDigest3 + `"

[[version]]
version = "2.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/demo_2.0.0_linux_x86_64.tar.gz"
sha256 = "` + testSHA256 + `"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "registry.example.com/demo/demo:2.0.0"
digest = "` + boxDigest2 + `"

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/demo_1.0.0_linux_x86_64.tar.gz"
sha256 = "` + testSHA256 + `"
`

// podRecipe is what runs a container, from the distro's package.
const podRecipe = `
schema      = 1
name        = "podman"
description = "Container runtime"
provides    = ["container-runtime"]

[source]
default = "package"

[source.package]
name = "podman"
`

// boxUnit is the Quadlet file of the demo app on its defaults, at a version.
func boxUnit(version, digest string) string {
	return `# Written by brrito. A change made here is undone by the next apply.
[Unit]
Description=A demo app, 100%% made up (demo)
After=network-online.target
Wants=network-online.target

[Container]
Image=registry.example.com/demo/demo:` + version + `@` + digest + `
ContainerName=brrito-demo
Network=host
User=1000
Group=1000
Volume=/home/ze0s/.config/demo:/config
Volume=/home/ze0s:/home/ze0s:rslave
Environment="DEMO_BANNER=say \"hi\" to C:\\demo, 100%% of the $$time"
Environment="DEMO_HOME=/home/ze0s"
Environment="DEMO_HOST=127.0.0.1"
Exec="--config=/config" "--port=7474" "--motd=a b"
PodmanArgs=--stop-timeout=90

[Service]
Restart=always
RestartSec=5
TimeoutStopSec=100

[Install]
WantedBy=multi-user.target
`
}

// boxRecipe is the demo recipe with an image beside its download, which
// stays the default.
func boxRecipe(t *testing.T) string {
	t.Helper()

	const afterBins = "bins = [\"demo\"]\n"
	require.Contains(t, demoRecipe, afterBins)

	return strings.Replace(demoRecipe, afterBins, afterBins+boxSource, 1)
}

func boxCatalog(t *testing.T, recipeTOML, lock string) *catalog.Catalog {
	t.Helper()

	return podCatalog(t, recipeTOML, lock, podRecipe)
}

// podCatalog is boxCatalog with a recipe of the test's own for Podman.
func podCatalog(t *testing.T, recipeTOML, lock, pod string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":            {Data: []byte(recipeTOML)},
		"demo/versions.lock":          {Data: []byte(lock)},
		"demo/templates/config.toml":  {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
		"podman/recipe.toml":          {Data: []byte(pod)},
	})
	require.NoError(t, err)

	return c
}

// bareBoxEngine returns an engine whose demo recipe has an image, on a
// machine whose mirrors offer Podman and whose registry has the images.
func bareBoxEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	e.recipes = boxCatalog(t, boxRecipe(t), boxLock)
	healthy(f)

	f.AddMirrorPackage("podman")
	f.OfferImage(boxImage2)
	f.OfferImage(boxImage3)

	return e, f, repo
}

// boxEngine is bareBoxEngine with Podman installed through its recipe.
func boxEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := bareBoxEngine(t)

	_, err := e.Install(t.Context(), Request{Recipe: "podman"})
	require.NoError(t, err)

	return e, f, repo
}

// boxInstalled is boxEngine with the demo app in a container, on a version.
func boxInstalled(t *testing.T, version string) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := boxEngine(t)

	req := boxRequest
	req.Version = version

	_, err := e.Install(t.Context(), req)
	require.NoError(t, err)

	return e, f, repo
}

func TestInstall_Image(t *testing.T) {
	e, f, repo := boxEngine(t)

	plan, err := e.Plan(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.Equal(t, recipe.SourceImage, plan.Instance.Source)
	assert.Equal(t, "3.0.0", plan.Instance.Version, "the newest version with an image")
	assert.Equal(t, []string{
		"create image " + boxPinned3,
		"create dir " + demoConfig,
		"create dir " + demoConfig + "/logs",
		"create file " + demoConfig + "/config.toml",
		"create file " + demoConfig + "/managed.conf",
		"create unit " + demoUnit,
	}, summary(plan))

	_, err = e.Install(t.Context(), boxRequest)
	require.NoError(t, err)

	// The pull names the image as the unit's file does.
	assert.Equal(t, []string{boxImage3}, f.Pulls())
	assert.Equal(t, boxUnit("3.0.0", boxDigest3), readFile(t, f, boxUnitPath))

	unit := unitOn(t, f, demoUnit)
	assert.Equal(t, host.UnitActive, unit.Active)
	assert.True(t, unit.Enabled, "the file's [Install] has the unit start at boot")

	// The app's files are in the owner's home, as a native install has
	// them, and nothing of a download is on the machine.
	assert.Equal(t, demoHome(), picture(t, f, testHome))
	assert.Empty(t, picture(t, f, testStoreDir))
	assert.Empty(t, picture(t, f, demoUnitPath, demoLink))

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, recipe.SourceImage, instance.Source)
	assert.Equal(t, "3.0.0", instance.Version)
	assert.NotContains(t, instance.Inputs, recipe.SetDataRoot, "the owner's home is the default")
	assert.Equal(t, []string{
		"image " + boxPinned3,
		"dir " + demoConfig,
		"dir " + demoConfig + "/logs",
		"file " + demoConfig + "/config.toml",
		"file " + demoConfig + "/managed.conf",
		"unit " + demoUnit,
	}, recorded(t, repo))

	// A second apply finds nothing to do, and a check nothing wrong.
	plan, err = e.Install(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Len(t, f.Pulls(), 1)

	// It keeps its source without being told.
	plan, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
	assert.Equal(t, recipe.SourceImage, plan.Instance.Source)
	assert.False(t, plan.Changes())

	report, err := e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, report.Changes())
}

// An app in a container needs what runs one, and says which recipe has it.
func TestInstall_Image_NeedsPodman(t *testing.T) {
	e, f, repo := bareBoxEngine(t)

	_, err := e.Install(t.Context(), boxRequest)
	require.EqualError(t, err, "recipe demo requires container-runtime, which nothing installed provides to ze0s/demo: install podman first")
	assert.True(t, errors.IsInvalid(err))
	assert.Empty(t, f.Pulls())

	// The download needs none.
	_, err = e.Plan(t.Context(), demoRequest)
	require.NoError(t, err)

	// A run that installs Podman first plans the app before Podman is
	// there, when the machine has no image to find.
	req := boxRequest
	req.Provided = []string{recipe.CapabilityContainerRuntime}

	plan, err := e.Plan(t.Context(), req)
	require.NoError(t, err)
	assert.Contains(t, summary(plan), "create image "+boxPinned3)

	_, err = e.Install(t.Context(), Request{Recipe: "podman"})
	require.NoError(t, err)

	_, err = e.Install(t.Context(), boxRequest)
	require.NoError(t, err)

	// Podman stays for as long as an app runs in a container.
	err = e.Remove(t.Context(), podKey, false)
	require.EqualError(t, err, "could not remove instance: podman: ze0s/demo requires container-runtime, which podman alone provides: remove ze0s/demo first")
	assert.True(t, errors.IsInvalid(err))

	err = e.Remove(t.Context(), demoKey, false)
	require.NoError(t, err)

	err = e.Remove(t.Context(), podKey, false)
	require.NoError(t, err)

	_, err = repo.FindByKey(podKey)
	require.ErrorIs(t, err, state.ErrNotFound)
}

// A native instance beside one in a container holds Podman no longer than
// the container does.
func TestRemove_Image_NativeBeside(t *testing.T) {
	e, _, _ := boxInstalled(t, "")

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Name: "native", Set: map[string]string{"port": "7475"}})
	require.NoError(t, err)

	err = e.Remove(t.Context(), demoKey, false)
	require.NoError(t, err)

	err = e.Remove(t.Context(), podKey, false)
	require.NoError(t, err)
}

func TestRemove_Image(t *testing.T) {
	e, f, repo := boxInstalled(t, "")

	err := e.Remove(t.Context(), demoKey, false)
	require.NoError(t, err)

	// The unit and its file go, the app's own config stays, and so does
	// the image, which another instance may run.
	assert.Empty(t, picture(t, f, boxUnitPath))
	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)

	kept := demoHome()
	delete(kept, demoConfig+"/managed.conf")
	assert.Equal(t, kept, picture(t, f, testHome))

	exists, err := f.ImageExists(t.Context(), boxImage3)
	require.NoError(t, err)
	assert.True(t, exists)

	_, err = repo.FindByKey(demoKey)
	require.ErrorIs(t, err, state.ErrNotFound)

	// A purge takes the config as well.
	_, err = e.Install(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.Len(t, f.Pulls(), 1, "the image was there")

	err = e.Remove(t.Context(), demoKey, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		testHome:              "dir 0755 1000:1000",
		testHome + "/.config": "dir 0755 1000:1000",
	}, picture(t, f, testHome))
}

// The source is a choice made at the install. The way to another is a
// remove, which keeps the config directory.
func TestInstall_Image_SourceStays(t *testing.T) {
	e, f, _ := boxInstalled(t, "")

	_, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Source: recipe.SourcePrebuilt})
	require.EqualError(t, err, "instance ze0s/demo runs from the recipe's image source, and brrito moves no instance to another: remove it and install it with --source prebuilt, which keeps its config directory")
	assert.True(t, errors.IsInvalid(err))

	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Source: "build"})
	require.EqualError(t, err, "recipe demo has no source 'build': it has prebuilt and image")
	assert.True(t, errors.IsInvalid(err))

	_, err = e.Plan(t.Context(), Request{Recipe: "podman", Source: recipe.SourceImage})
	require.EqualError(t, err, "recipe podman has no source 'image': it has package")

	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", URL: "https://example.com/demo.tar.gz", SHA256: testSHA256})
	require.EqualError(t, err, "instance ze0s/demo runs from an image, which the recipe's lock pins, and takes no url or sha256")
	assert.True(t, errors.IsInvalid(err))

	// A native instance stays native.
	native := Request{Recipe: "demo", Owner: "ze0s", Name: "native", Set: map[string]string{"port": "7475"}}

	_, err = e.Install(t.Context(), native)
	require.NoError(t, err)

	native.Source = recipe.SourceImage

	_, err = e.Plan(t.Context(), native)
	require.EqualError(t, err, "instance ze0s/native runs from the recipe's prebuilt source, and brrito moves no instance to another: remove it and install it with --source image, which keeps its config directory")

	// The move itself: the config the app wrote is there for the container.
	require.NoError(t, f.WriteFile(demoConfig+"/config.toml", []byte("host = \"10.0.0.1\"\n"), 0o600))

	err = e.Remove(t.Context(), demoKey, false)
	require.NoError(t, err)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Source: recipe.SourcePrebuilt})
	require.NoError(t, err)
	assert.Equal(t, "host = \"10.0.0.1\"\n", readFile(t, f, demoConfig+"/config.toml"))
	assert.Empty(t, picture(t, f, boxUnitPath))
	assert.NotEmpty(t, picture(t, f, demoUnitPath))
}

func TestInstall_Image_Versions(t *testing.T) {
	e, f, repo := boxInstalled(t, "2.0.0")

	assert.Equal(t, boxUnit("2.0.0", boxDigest2), readFile(t, f, boxUnitPath))

	// A pin holds the instance back, and the plan says from what.
	req := boxRequest
	req.Version = "2.0.0"

	plan, err := e.Plan(t.Context(), req)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Equal(t, "3.0.0", plan.HeldFrom)

	// A version from before the app had an image has none to run.
	req.Version = "1.0.0"

	_, err = e.Plan(t.Context(), req)
	require.EqualError(t, err, "recipe demo has no amd64 image of version 1.0.0: the newest version with one is 3.0.0")
	assert.True(t, errors.IsInvalid(err))

	started := f.Unit(demoUnit).Starts

	plan, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", plan.Running)
	assert.Equal(t, "3.0.0", plan.Instance.Version)
	assert.Equal(t, []string{
		"create image " + boxPinned3,
		"none dir " + demoConfig,
		"none dir " + demoConfig + "/logs",
		"none file " + demoConfig + "/config.toml",
		"none file " + demoConfig + "/managed.conf",
		"update unit " + demoUnit,
		"keep image " + boxPinned2,
	}, summary(plan))

	assert.Equal(t, []string{boxImage2, boxImage3}, f.Pulls())
	assert.Equal(t, boxUnit("3.0.0", boxDigest3), readFile(t, f, boxUnitPath))
	assert.Equal(t, started+1, f.Unit(demoUnit).Starts)
	assert.Equal(t, boxUnit("3.0.0", boxDigest3), f.Unit(demoUnit).Started, "the unit runs the file it has")

	// The image it left stays on the machine and leaves the instance.
	exists, err := f.ImageExists(t.Context(), boxImage2)
	require.NoError(t, err)
	assert.True(t, exists)
	assert.NotContains(t, recorded(t, repo), "image "+boxPinned2)
	assert.Contains(t, recorded(t, repo), "image "+boxPinned3)
}

// An instance stays on an image its lock no longer lists, as one stays on a
// download: state keeps what it runs.
func TestInstall_Image_LockMoved(t *testing.T) {
	e, f, _ := boxInstalled(t, "2.0.0")

	e.recipes = boxCatalog(t, boxRecipe(t), strings.ReplaceAll(boxLock, "2.0.0", "2.1.0"))

	plan, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "2.0.0"})
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Equal(t, boxUnit("2.0.0", boxDigest2), readFile(t, f, boxUnitPath))

	report, err := e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, report.Changes())
}

func TestInstall_Image_DataRoot(t *testing.T) {
	e, f, repo := boxEngine(t)

	const media = "/mnt/media"

	require.NoError(t, f.MkdirAll(media, 0o755))
	require.NoError(t, f.MkdirAll(testHome+"/has space", 0o755))
	require.NoError(t, f.WriteFile("/mnt/file", nil, 0o644))

	set := func(root string) Request {
		req := boxRequest
		req.Set = map[string]string{recipe.SetDataRoot: root}

		return req
	}

	for root, wantErr := range map[string]string{
		"/mnt/nothing":          "data_root '/mnt/nothing' is not there: make the directory first",
		"/mnt/file":             "data_root '/mnt/file' is not a directory",
		"media":                 "data_root 'media' must be an absolute path of letters, digits, dots, underscores and hyphens, with no '..' in it and no slash at its end",
		testHome + "/has space": "data_root '/home/ze0s/has space' must be an absolute path of letters, digits, dots, underscores and hyphens, with no '..' in it and no slash at its end",
		"/mnt/media:ro":         "data_root '/mnt/media:ro' must be an absolute path of letters, digits, dots, underscores and hyphens, with no '..' in it and no slash at its end",
		"/":                     "data_root '/' must be an absolute path of letters, digits, dots, underscores and hyphens, with no '..' in it and no slash at its end",
		"/usr":                  "data_root '/usr' is a directory every image has files of its own in",
		"/proc/1":               "data_root '/proc/1' is in /proc, which the container runtime fills",
		"/config":               "data_root '/config' and /config, where the image keeps the app's config, would be mounted one over the other",
		"/config/data":          "data_root '/config/data' and /config, where the image keeps the app's config, would be mounted one over the other",
	} {
		_, err := e.Plan(t.Context(), set(root))
		require.EqualError(t, err, wantErr, root)
		assert.True(t, errors.IsInvalid(err), root)
	}

	_, err := e.Install(t.Context(), set(media))
	require.NoError(t, err)

	want := strings.NewReplacer(
		"Volume=/home/ze0s:/home/ze0s:rslave\n", "Volume=/mnt/media:/mnt/media:rslave\n",
		"DEMO_HOME=/home/ze0s", "DEMO_HOME=/mnt/media",
	).Replace(boxUnit("3.0.0", boxDigest3))
	assert.Equal(t, want, readFile(t, f, boxUnitPath))

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, media, instance.Inputs[recipe.SetDataRoot])

	// It stays without being set again, and is no input a file can use.
	plan, err := e.Install(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Equal(t, media, plan.Instance.Inputs[recipe.SetDataRoot])

	// Setting it to the home is going back to the default.
	plan, err = e.Install(t.Context(), set(testHome))
	require.NoError(t, err)
	assert.Equal(t, []string{"update unit " + demoUnit}, changing(plan))
	assert.Equal(t, boxUnit("3.0.0", boxDigest3), readFile(t, f, boxUnitPath))

	instance, err = repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.NotContains(t, instance.Inputs, recipe.SetDataRoot)

	// A native instance has no container to mount it in.
	native := Request{Recipe: "demo", Owner: "ze0s", Name: "native", Set: map[string]string{recipe.SetDataRoot: media}}

	_, err = e.Plan(t.Context(), native)
	require.EqualError(t, err, "data_root is where a container sees its owner's data, and instance ze0s/native runs on the machine itself")
	assert.True(t, errors.IsInvalid(err))
}

// changing lists the steps of a plan that change something.
func changing(plan *Plan) []string {
	var lines []string

	for _, step := range plan.Steps {
		if step.Action != ActionNone {
			lines = append(lines, step.Action.String()+" "+step.Kind+" "+step.ID)
		}
	}

	return lines
}

// A home whose path a volume cannot name runs no container, and says so
// before anything is written.
func TestInstall_Image_HomeNotMountable(t *testing.T) {
	e, f, _ := boxEngine(t)

	f.AddUser(host.User{Name: "odd", UID: 1001, GID: 1001, Home: "/home/odd one"})
	require.NoError(t, f.MkdirAll("/home/odd one", 0o755))

	_, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "odd", Source: recipe.SourceImage})
	require.EqualError(t, err, "instance odd/demo cannot run in a container: its config directory '/home/odd one/.config/demo' must be an absolute path of letters, digits, dots, underscores and hyphens, with no '..' in it and no slash at its end")
	assert.True(t, errors.IsInvalid(err))

	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "odd"})
	require.NoError(t, err, "the download has no volume to name")
}

// An image that switches user itself starts as its image has it, and is
// told who to become.
func TestInstall_Image_PUID(t *testing.T) {
	e, f, _ := boxEngine(t)

	recipeTOML := strings.Replace(boxRecipe(t), `owner  = "user"`, `owner  = "puid"`, 1)
	e.recipes = boxCatalog(t, recipeTOML, boxLock)

	_, err := e.Install(t.Context(), boxRequest)
	require.NoError(t, err)

	unit := readFile(t, f, boxUnitPath)
	assert.NotContains(t, unit, "User=")
	assert.NotContains(t, unit, "Group=")
	assert.Contains(t, unit, "Network=host\nVolume=/home/ze0s/.config/demo:/config\n")
	assert.Contains(t, unit, "Volume=/home/ze0s:/home/ze0s:rslave\nEnvironment=PUID=1000\nEnvironment=PGID=1000\nEnvironment=\"DEMO_BANNER=")
}

// An input's value reaches the program as it is, or the install is refused:
// it never becomes a line of the unit's file.
func TestInstall_Image_Values(t *testing.T) {
	e, f, _ := boxEngine(t)

	set := func(host string) Request {
		req := boxRequest
		req.Set = map[string]string{"host": host}

		return req
	}

	_, err := e.Install(t.Context(), set(`a "b" \c %d $e;`))
	require.NoError(t, err)
	assert.Contains(t, readFile(t, f, boxUnitPath), `Environment="DEMO_HOST=a \"b\" \\c %%d $$e;"`+"\n")

	_, err = e.Plan(t.Context(), set("a\nPodmanArgs=--privileged"))
	require.EqualError(t, err, "invalid value for input 'host': value has a control character, such as a line break or a tab, at byte 1")
	assert.True(t, errors.IsInvalid(err))

	// An argument that comes out as nothing, or as the one word systemd
	// reads as the end of a command, is refused.
	recipeTOML := strings.Replace(boxRecipe(t), `"--motd=a b"`, `"{{inputs.host}}"`, 1)
	e.recipes = boxCatalog(t, recipeTOML, boxLock)

	for _, value := range []string{"", ";"} {
		_, err = e.Plan(t.Context(), set(value))
		require.EqualError(t, err, "source.image exec argument 3 of recipe demo comes out as '"+value+"', which a unit file cannot pass", value)
		assert.True(t, errors.IsInvalid(err), value)
	}
}

// What the machine lost comes back with a repair: the image, the unit's
// file, and a file someone edited.
func TestRepair_Image(t *testing.T) {
	e, f, _ := boxInstalled(t, "")

	f.DropImage(boxImage3)

	report, err := e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, []string{"create image " + boxPinned3}, changing(report))

	_, err = e.Repair(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Len(t, f.Pulls(), 2)

	require.NoError(t, f.WriteFile(boxUnitPath, []byte(strings.Replace(boxUnit("3.0.0", boxDigest3), "Network=host", "Network=bridge", 1)), 0o644))

	report, err = e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, []string{"update unit " + demoUnit}, changing(report))

	_, err = e.Repair(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, boxUnit("3.0.0", boxDigest3), readFile(t, f, boxUnitPath))

	require.NoError(t, f.Remove(boxUnitPath))

	_, err = e.Repair(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, boxUnit("3.0.0", boxDigest3), readFile(t, f, boxUnitPath))
	assert.Equal(t, host.UnitActive, unitOn(t, f, demoUnit).Active)

	report, err = e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, report.Changes())
}

// An install whose app never answers leaves the machine as it was, but for
// the image, which is in the storage for the next try.
func TestInstall_Image_RolledBack(t *testing.T) {
	e, f, repo := boxEngine(t)
	unhealthy(e, f)

	_, err := e.Install(t.Context(), boxRequest)
	require.Error(t, err)

	assert.Equal(t, emptyHome(), picture(t, f, testHome))
	assert.Empty(t, picture(t, f, boxUnitPath))
	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)

	_, err = repo.FindByKey(demoKey)
	require.ErrorIs(t, err, state.ErrNotFound)

	exists, err := f.ImageExists(t.Context(), boxImage3)
	require.NoError(t, err)
	assert.True(t, exists)
}

// A registry that is down fails the install before anything of the app is
// on the machine, and an upgrade before the app is stopped.
func TestInstall_Image_PullFails(t *testing.T) {
	e, f, _ := boxInstalled(t, "2.0.0")

	f.FailPulls(syscall.ECONNREFUSED)

	started := f.Unit(demoUnit).Starts

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorIs(t, err, syscall.ECONNREFUSED)
	require.ErrorContains(t, err, "could not fetch image: "+boxPinned3)

	assert.Equal(t, boxUnit("2.0.0", boxDigest2), readFile(t, f, boxUnitPath))
	assert.Equal(t, started, f.Unit(demoUnit).Starts)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

	f.FailPulls(nil)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, boxUnit("3.0.0", boxDigest3), readFile(t, f, boxUnitPath))
}

// boxDataEngine has the demo app in a container on its second version, with
// data files and a database of its own.
func boxDataEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := boxEngine(t)
	e.recipes = boxCatalog(t, boxRecipe(t)+`
[data]
files = ["{{config_dir}}/demo.db", "{{config_dir}}/demo.db-wal", "{{config_dir}}/notes/notes.db"]
`, boxLock)

	req := boxRequest
	req.Version = "2.0.0"

	_, err := e.Install(t.Context(), req)
	require.NoError(t, err)

	require.NoError(t, f.WriteFile(demoDB, []byte("schema 2"), 0o640))
	require.NoError(t, f.Chown(demoDB, 1000, 1000))

	return e, f, repo
}

// boxMigrating makes the demo app move its database on when it runs the
// third version's image, and then answer or not.
func boxMigrating(f *host.Fake, answers bool) {
	f.OnHTTP(func(string) (int, error) {
		if f.Unit(demoUnit).Active != host.UnitActive {
			return 0, syscall.ECONNREFUSED
		}

		if resource.QuadletImage([]byte(f.Unit(demoUnit).Started)) == boxImage3 {
			_ = f.WriteFile(demoDB, []byte("schema 3"), 0o600)
			_ = f.WriteFile(demoWAL, []byte("pages"), 0o600)
		}

		if !answers {
			return 500, nil
		}

		return 200, nil
	})
}

// A change of image copies the data files first, with the app down, as a
// change of download does.
func TestUpgrade_Image_KeepsData(t *testing.T) {
	e, f, _ := boxDataEngine(t)
	boxMigrating(f, true)

	watch := &copyWatch{Fake: f}
	e.host = watch

	events := listen(e)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)

	assert.Equal(t, []bool{false}, watch.running)
	assert.Equal(t, []string{
		"step keep data " + demoData,
		"step_done keep data " + demoData,
		"step create image " + boxPinned3,
		"step_done create image " + boxPinned3,
	}, (*events)[:4])

	assert.Equal(t, "schema 3", readFile(t, f, demoDB))

	for _, gone := range []string{demoData, demoJournal} {
		_, err = f.Stat(gone)
		require.ErrorIs(t, err, syscall.ENOENT)
	}

	// At the newest version nothing is copied and nothing stopped.
	plan, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Len(t, watch.running, 1)
}

// A change that keeps the image copies nothing.
func TestInstall_Image_Change_KeepsNoData(t *testing.T) {
	e, f, _ := boxDataEngine(t)

	watch := &copyWatch{Fake: f}
	e.host = watch

	req := Request{Recipe: "demo", Owner: "ze0s", Version: "2.0.0", Set: map[string]string{"host": "0.0.0.0"}}

	plan, err := e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Contains(t, changing(plan), "update unit "+demoUnit)
	assert.Empty(t, watch.running)
}

// An upgrade the app never answers after goes back to the image it ran,
// with the data files as that version left them.
func TestUpgrade_Image_RolledBack_RestoresData(t *testing.T) {
	e, f, repo := boxDataEngine(t)
	boxMigrating(f, false)
	e.healthTimeout = 20 * time.Millisecond

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.Error(t, err)

	assert.Equal(t, "schema 2", readFile(t, f, demoDB))

	_, err = f.Stat(demoWAL)
	require.ErrorIs(t, err, syscall.ENOENT)

	assert.Equal(t, boxUnit("2.0.0", boxDigest2), readFile(t, f, boxUnitPath))
	assert.Equal(t, boxUnit("2.0.0", boxDigest2), f.Unit(demoUnit).Started)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", instance.Version)

	for _, gone := range []string{demoData, demoJournal} {
		_, err = f.Stat(gone)
		require.ErrorIs(t, err, syscall.ENOENT)
	}
}

// An upgrade that fails after someone deleted the unit file under the
// container cannot start the container it undoes: the only file there is
// the one the upgrade wrote, which names the new image. The undo says so,
// and leaves the journal and state for the next apply.
func TestUpgrade_Image_UnitFileDeleted_RolledBack(t *testing.T) {
	e, f, repo := boxInstalled(t, "2.0.0")

	require.NoError(t, f.Remove(boxUnitPath))
	require.NoError(t, f.ReloadUnits(t.Context()))

	unhealthy(e, f)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorContains(t, err, "did not become healthy")
	require.ErrorContains(t, err, "could not undo the failed apply of instance: ze0s/demo: could not restore unit: "+demoUnit+": it ran without its file, and the file in its place may name another image, so it is left stopped")

	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)

	_, err = f.Stat(boxUnitPath)
	require.ErrorIs(t, err, syscall.ENOENT)

	_, err = f.Stat(demoJournal)
	require.NoError(t, err)

	_, err = repo.FindByKey(demoKey)
	require.NoError(t, err)
}

// dyingUnit is a machine on which brrito dies as it writes a unit's file:
// right after the write, or before it.
type dyingUnit struct {
	*host.Fake

	path   string
	before bool
}

func (h *dyingUnit) WriteFile(name string, data []byte, perm fs.FileMode) error {
	if name == h.path && h.before {
		panic("killed")
	}

	err := h.Fake.WriteFile(name, data, perm)

	if name == h.path {
		panic("killed")
	}

	return err
}

// An upgrade that was killed after the unit's file named the new image left
// the copy and the journal. The next apply keeps that copy, which is from
// before the app ever ran the new image, and puts it back when it fails.
func TestUpgrade_Image_Killed(t *testing.T) {
	roots := []string{testHome, boxUnitDir, testStateDir}

	killed := func(t *testing.T) (*Engine, *host.Fake, map[string]string) {
		t.Helper()

		e, f, _ := boxDataEngine(t)
		recipes := e.recipes

		before := picture(t, f, roots...)

		e.host = &dyingUnit{Fake: f, path: boxUnitPath}

		assert.PanicsWithValue(t, "killed", func() {
			_, _ = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
		})

		// The app is down, its unit names the new image, and its database
		// is still the old one. Someone starts it, and it migrates.
		assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)
		assert.Equal(t, boxUnit("3.0.0", boxDigest3), readFile(t, f, boxUnitPath))
		require.NoError(t, f.WriteFile(demoDB, []byte("schema 3"), 0o600))
		require.NoError(t, f.Chown(demoDB, 1000, 1000))

		e, _, _ = withEngine(t, f)
		e.recipes = recipes

		return e, f, before
	}

	t.Run("next_apply_fails", func(t *testing.T) {
		e, f, before := killed(t)
		unhealthy(e, f)

		_, err := e.Repair(t.Context(), demoKey)
		require.Error(t, err)

		assert.Equal(t, before, picture(t, f, roots...))
	})

	// An install of the version before is the undo by another name, and
	// starts that version on the files it left.
	t.Run("next_apply_goes_back", func(t *testing.T) {
		e, f, before := killed(t)
		healthy(f)

		started := f.Unit(demoUnit).Starts

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "2.0.0"})
		require.NoError(t, err)

		assert.Equal(t, before, picture(t, f, roots...))
		assert.Equal(t, started+1, f.Unit(demoUnit).Starts)
		assert.Equal(t, boxUnit("2.0.0", boxDigest2), f.Unit(demoUnit).Started)
	})

	t.Run("next_apply_finishes", func(t *testing.T) {
		e, f, _ := killed(t)
		healthy(f)

		_, err := e.Repair(t.Context(), demoKey)
		require.NoError(t, err)

		instance, err := e.state.FindByKey(demoKey)
		require.NoError(t, err)
		assert.Equal(t, "3.0.0", instance.Version)
		assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
		assert.Equal(t, "schema 3", readFile(t, f, demoDB))

		for _, gone := range []string{demoData, demoJournal} {
			_, err = f.Stat(gone)
			require.ErrorIs(t, err, syscall.ENOENT)
		}
	})
}

// An upgrade that was killed before the unit's file changed left a copy
// too, and the app on the old image. It may run that for weeks. The copy is
// then no longer what to return to: the next apply drops it, and one that
// changes the image takes a new one.
func TestUpgrade_Image_Killed_BeforeTheUnit(t *testing.T) {
	e, f, _ := boxDataEngine(t)
	recipes := e.recipes

	e.host = &dyingUnit{Fake: f, path: boxUnitPath, before: true}

	assert.PanicsWithValue(t, "killed", func() {
		_, _ = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	})

	assert.Equal(t, "schema 2", readFile(t, f, demoData+"/0"))

	_, err := f.Stat(demoJournal)
	require.NoError(t, err)

	// Someone starts the app, on the old image, and it writes.
	require.NoError(t, f.StartUnit(t.Context(), demoUnit))
	require.NoError(t, f.WriteFile(demoDB, []byte("schema 2, and a week of work"), 0o640))
	require.NoError(t, f.Chown(demoDB, 1000, 1000))

	e, _, _ = withEngine(t, f)
	e.recipes = recipes

	before := picture(t, f, testHome)

	boxMigrating(f, false)
	e.healthTimeout = 20 * time.Millisecond

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorContains(t, err, "did not become healthy")
	assert.Equal(t, before, picture(t, f, testHome))
	assert.Equal(t, boxUnit("2.0.0", boxDigest2), readFile(t, f, boxUnitPath))
}

// A hook runs on the machine whatever the app runs from, so the packages
// its script calls are installed for a container too, which gets none of
// what apt lists for the program.
func TestInstall_Image_HookPackages(t *testing.T) {
	e, f, _ := boxEngine(t)

	recipeTOML := strings.Replace(boxRecipe(t), "[source]\n", "[apt]\npackages = [\"libdemo1\"]\n\n[source]\n", 1) + `
[hooks.post_install]
script   = "hooks/set-login.sh"
packages = ["curl", "jq"]
`

	c, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":            {Data: []byte(recipeTOML)},
		"demo/versions.lock":          {Data: []byte(boxLock)},
		"demo/templates/config.toml":  {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
		"demo/hooks/set-login.sh":     {Data: []byte(hookScript)},
		"podman/recipe.toml":          {Data: []byte(podRecipe)},
	})
	require.NoError(t, err)

	e.recipes = c

	for _, name := range []string{"libdemo1", "curl", "jq"} {
		f.AddMirrorPackage(name)
	}

	plan, err := e.Install(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.Equal(t, []string{"create package curl", "create package jq", "create image " + boxPinned3}, summary(plan)[:3])
	assert.Equal(t, "run hook post_install", summary(plan)[len(plan.Steps)-1])
	assert.Len(t, hookRuns(f), 1)

	// The download gets the program's packages, then the hook's.
	native := Request{Recipe: "demo", Owner: "ze0s", Name: "native", Set: map[string]string{"port": "7475"}}

	plan, err = e.Plan(t.Context(), native)
	require.NoError(t, err)
	assert.Equal(t, []string{"none package ca-certificates", "create package libdemo1", "none package curl", "none package jq"}, summary(plan)[:4])
}

// An image whose entrypoint is the app starts the recipe's script through
// an entrypoint of the recipe's, with the arguments after it.
func TestInstall_Image_Entrypoint(t *testing.T) {
	e, f, _ := boxEngine(t)

	recipeTOML := strings.Replace(boxRecipe(t), `owner  = "user"`, "owner  = \"user\"\nentrypoint = \"/bin/sh\"", 1)
	e.recipes = boxCatalog(t, recipeTOML, boxLock)

	_, err := e.Install(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.Contains(t, readFile(t, f, boxUnitPath), "Exec=\"--config=/config\" \"--port=7474\" \"--motd=a b\"\nPodmanArgs=--entrypoint=/bin/sh\nPodmanArgs=--stop-timeout=90\n")
}

// A recipe can have the container see the config directory at the path it
// has on the machine, so that a path the app keeps means the same from
// either source.
func TestInstall_Image_ConfigAtItsPath(t *testing.T) {
	e, f, _ := boxEngine(t)

	recipeTOML := strings.NewReplacer(
		`config = "/config"`, `config = "{{config_dir}}"`,
		`"--config=/config"`, `"--config={{config_dir}}"`,
	).Replace(boxRecipe(t))
	e.recipes = boxCatalog(t, recipeTOML, boxLock)

	_, err := e.Install(t.Context(), boxRequest)
	require.NoError(t, err)

	unit := readFile(t, f, boxUnitPath)
	// The config directory is in the data root, and there through its mount:
	// one of its own would make a move between the two a copy.
	assert.Contains(t, unit, "Network=host\nUser=1000\nGroup=1000\nVolume=/home/ze0s:/home/ze0s:rslave\n")
	assert.Contains(t, unit, `Exec="--config=/home/ze0s/.config/demo" "--port=7474"`)

	// A data root elsewhere leaves the config directory a mount of its own.
	require.NoError(t, f.MkdirAll("/mnt/media", 0o755))

	req := boxRequest
	req.Set = map[string]string{recipe.SetDataRoot: "/mnt/media"}

	_, err = e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Contains(t, readFile(t, f, boxUnitPath), "Volume=/home/ze0s/.config/demo:/home/ze0s/.config/demo\nVolume=/mnt/media:/mnt/media:rslave\n")
}

// On a release whose Podman is too old, the refusal says so, and says what
// the app does install from. The advice to install Podman, or to remove a
// running instance and install it from the image, would lead nowhere.
func TestInstall_Image_NoRuntimeOnRelease(t *testing.T) {
	const (
		oldPod  = podRecipe + "\n[unsupported]\ndebian-12 = \"it ships Podman 4.3\"\n"
		refusal = "which nothing installed provides to ze0s/demo: recipe podman does not install on debian-12: it ships Podman 4.3: " +
			"demo installs here from its prebuilt source, without --source image"
	)

	e, f, _ := bareBoxEngine(t)
	e.recipes = podCatalog(t, boxRecipe(t), boxLock, oldPod)

	require.NoError(t, f.WriteFile(osRelease, []byte(debian12), 0o644))

	_, err := e.Plan(t.Context(), boxRequest)
	require.EqualError(t, err, "recipe demo requires container-runtime, "+refusal)
	assert.True(t, errors.IsInvalid(err))

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	_, err = e.Plan(t.Context(), boxRequest)
	require.EqualError(t, err, "recipe demo requires container-runtime from its image source, "+refusal)
	assert.True(t, errors.IsInvalid(err))

	// Where Podman installs, the way to the image is a remove and an
	// install, and the install then asks for Podman.
	require.NoError(t, f.WriteFile(osRelease, []byte(ubuntu24), 0o644))

	_, err = e.Plan(t.Context(), boxRequest)
	require.ErrorContains(t, err, "remove it and install it with --source image")
}

// A recipe that dropped its image leaves an instance from it with nothing to
// run. It is refused as that, whether or not the request names the image as
// its entry in brrito.toml does, and can still be removed.
func TestInstall_Image_KindDropped(t *testing.T) {
	const wantErr = "instance ze0s/demo runs from the image source, which recipe demo no longer has: remove it and install it again, which keeps its config directory"

	_, f, repo := boxInstalled(t, "")

	e, _, _ := withEngine(t, f)

	for name, req := range map[string]Request{"asked": boxRequest, "not_asked": demoRequest} {
		_, err := e.Plan(t.Context(), req)
		require.EqualError(t, err, wantErr, name)
		assert.True(t, errors.IsInvalid(err), name)
	}

	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	_, err := repo.FindByKey(demoKey)
	require.Error(t, err)

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
}

// State from before brrito ran containers names no kind of source. Such an
// instance is of a download, whatever the recipe's default has become, and
// holds no Podman back.
func TestRemove_Image_OldState(t *testing.T) {
	e, f, repo := boxEngine(t)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	recorded, err := repo.FindByKey(demoKey)
	require.NoError(t, err)

	recorded.Source = ""
	require.NoError(t, repo.Store(recorded))

	e, _, _ = withEngine(t, f)
	e.recipes = boxCatalog(t, strings.Replace(boxRecipe(t), `default = "prebuilt"`, `default = "image"`, 1), boxLock)

	plan, err := e.Plan(t.Context(), demoRequest)
	require.NoError(t, err)
	assert.Equal(t, recipe.SourcePrebuilt, plan.Instance.Source)

	require.NoError(t, e.Remove(t.Context(), podKey, false))
}

// The container takes the machine's time zone, when the machine has one.
// Podman fails the start of a container told to take a zone that is not
// there.
func TestInstall_Image_Timezone(t *testing.T) {
	const zone = "/usr/share/zoneinfo/Europe/Stockholm"

	e, f, _ := boxEngine(t)

	_, err := e.Install(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.Equal(t, boxUnit("3.0.0", boxDigest3), readFile(t, f, boxUnitPath))

	// A link that leads nowhere, as on a machine without the zone files.
	require.NoError(t, f.Symlink(zone, localtime))

	plan, err := e.Plan(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.Empty(t, changing(plan))

	require.NoError(t, f.MkdirAll("/usr/share/zoneinfo/Europe", 0o755))
	require.NoError(t, f.WriteFile(zone, []byte("TZif"), 0o644))

	_, err = e.Install(t.Context(), boxRequest)
	require.NoError(t, err)

	want := strings.Replace(boxUnit("3.0.0", boxDigest3), "Network=host\n", "Network=host\nTimezone=local\n", 1)
	assert.Equal(t, want, readFile(t, f, boxUnitPath))
}

// An owner whose home is not there has no data root, which nobody set.
func TestInstall_Image_NoHome(t *testing.T) {
	e, f, _ := boxEngine(t)

	f.AddUser(host.User{Name: "nobody", UID: 65534, GID: 65534, Home: "/nonexistent"})

	_, err := e.Plan(t.Context(), Request{Recipe: "demo", Owner: "nobody", Source: recipe.SourceImage})
	require.EqualError(t, err, "the home of nobody, '/nonexistent', is not there, and a container sees its owner's data in it: make the directory, or set data_root to another")
	assert.True(t, errors.IsInvalid(err))
}

// The image's config directory and the data root cannot hold one another,
// whichever of the two is the outer one.
func TestInstall_Image_DataRoot_HoldsConfig(t *testing.T) {
	e, f, _ := boxEngine(t)
	e.recipes = boxCatalog(t, strings.NewReplacer(
		`config = "/config"`, `config = "/mnt/media/config"`,
		`"--config=/config"`, `"--config=/mnt/media/config"`,
	).Replace(boxRecipe(t)), boxLock)

	require.NoError(t, f.MkdirAll("/mnt/media", 0o755))

	req := boxRequest
	req.Set = map[string]string{recipe.SetDataRoot: "/mnt/media"}

	_, err := e.Plan(t.Context(), req)
	require.EqualError(t, err, "data_root '/mnt/media' and /mnt/media/config, where the image keeps the app's config, would be mounted one over the other")
}

// A pull that fails ahead of a change that keeps data fails before the app
// is stopped for the copy.
func TestUpgrade_Image_PullFails_KeepsRunning(t *testing.T) {
	e, f, _ := boxDataEngine(t)

	f.FailPulls(syscall.ECONNREFUSED)

	started := f.Unit(demoUnit).Starts

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorIs(t, err, syscall.ECONNREFUSED)

	assert.Equal(t, started, f.Unit(demoUnit).Starts)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
	assert.Equal(t, boxUnit("2.0.0", boxDigest2), readFile(t, f, boxUnitPath))
}
