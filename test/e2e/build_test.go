//go:build e2e

package e2e

import (
	"cmp"
	"encoding/json/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	envBuilder = "BRRITO_E2E_BUILDER"

	builtName    = "qbittorrent-built"
	builtPatches = "/etc/brrito/patches/" + builtName
	builtPatch   = builtPatches + "/version.patch"
	storeDir     = "/opt/brrito/store/qbittorrent"

	// A virtual machine that compiles gets what a GitHub runner has to
	// give. Incus would hand it one CPU and 1GiB.
	buildCPUs   = 4
	buildMemory = "12GiB"

	// patchMark is what the sample patch adds to the output of --version.
	patchMark = "patched by brrito e2e"
)

// versionPatch is a patch as a user makes one, diff -u of one file of
// qBittorrent's source, which changes what --version prints. It applies to
// every version the lock pins.
const versionPatch = `--- a/src/app/main.cpp
+++ b/src/app/main.cpp
@@ -134,5 +134,5 @@
     void displayVersion()
     {
-        printf("%s %s\n", qUtf8Printable(qApp->applicationName()), QBT_VERSION);
+        printf("%s %s (` + patchMark + `)\n", qUtf8Printable(qApp->applicationName()), QBT_VERSION);
     }
 #endif
`

// stalePatch is versionPatch after upstream moved on: a line of its context
// is no longer what the source has.
var stalePatch = strings.Replace(versionPatch, " void displayVersion()", " void printVersion()", 1)

// builtStatus is the part of `brrito status` that says how an instance was
// built.
type builtStatus struct {
	Source  string `json:"source"`
	Version string `json:"version"`
	Build   *struct {
		Builder string   `json:"builder"`
		Patches []string `json:"patches"`
	} `json:"build"`
}

// builtRun is what tells one run of one program of an instance from the
// next: the build in the store, the program's hash, the unit's run, its
// main process, and what brrito recorded of the instance.
type builtRun struct {
	Dir        string
	SHA256     string
	Invocation string
	PID        string
	State      string
}

func runOf(t *testing.T, instance *incus.Instance, name string) builtRun {
	t.Helper()

	return runOfProgram(t, instance, name, "bin/qbittorrent-nox")
}

// runOfProgram is runOf for an instance of any app, whose program is bin in
// its build.
func runOfProgram(t *testing.T, instance *incus.Instance, name, bin string) builtRun {
	t.Helper()

	dir := "/var/lib/brrito/instances/" + owner + "/" + name
	unit := "systemctl show brrito-" + name + ".service --value --property="

	return builtRun{
		Dir:        sh(t, instance, "readlink "+dir+"/current"),
		SHA256:     strings.Fields(sh(t, instance, "sha256sum "+dir+"/current/"+bin))[0],
		Invocation: sh(t, instance, unit+"InvocationID"),
		PID:        sh(t, instance, unit+"MainPID"),
		State:      sh(t, instance, "sha256sum <"+dir+"/state.json"),
	}
}

// reports returns what the program an instance runs prints for --version.
// It asks the process itself which program it is, so the answer is of what
// runs and not of what a link names. Even --version makes qBittorrent write
// into the home of whoever runs it, so it gets one of its own.
func reports(t *testing.T, instance *incus.Instance, name string) string {
	t.Helper()

	return sh(t, instance, `
pid=$(systemctl show brrito-`+name+`.service --value --property=MainPID)
home=$(mktemp -d)
HOME="$home" "$(readlink "/proc/$pid/exe")" --version
rm -rf "$home"
`)
}

// buildMachine returns a machine a build of an app runs on with the builder,
// online and with the owner on it.
//
// The host builder shuts its script in a unit of systemd's, and systemd in
// a system container leaves part of that out on most releases, so a run
// that compiles on the host is one in a virtual machine. The container
// builder needs Podman, and a container that may run containers.
func buildMachine(t *testing.T, builder string) *incus.Instance {
	t.Helper()

	only(t, runtimeBuild)

	instance := launchWith(t, incus.LaunchOptions{
		Nesting: builder == recipe.BuilderContainer,
		CPUs:    buildCPUs,
		Memory:  buildMemory,
	})
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	return instance
}

// TestQbittorrentBuild compiles qBittorrent on the machine with a patch of
// the user's and runs it as a second instance beside the download. An
// upgrade whose patch no longer applies leaves the instance as it runs, and
// one whose patch applies compiles the newer version with it.
//
// BRRITO_E2E_BUILDER names the builder, host unless set. The two builds of
// qBittorrent take about twenty minutes on the host on four CPUs, and
// more than twice that in a container, which compiles Qt as well.
func TestQbittorrentBuild(t *testing.T) {
	uses(t, "qbittorrent", machinePodman)

	// Not parallel: the compile takes the whole runner. The host builder's
	// machine is a VM of four CPUs and 12 GiB, and the container builder
	// compiles on every CPU its machine has.

	builder := cmp.Or(os.Getenv(envBuilder), recipe.BuilderHost)
	require.Contains(t, []string{recipe.BuilderHost, recipe.BuilderContainer}, builder, "%s names no builder", envBuilder)

	instance := buildMachine(t, builder)

	r := shipped(t, "qbittorrent")
	release := sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`)
	libtorrent := r.Variants["libtorrent"].Default

	switch builder {
	case recipe.BuilderHost:
		if reason, unsupported := r.Source.Build.Host.UnsupportedFor(release, map[string]string{"libtorrent": libtorrent}); unsupported {
			t.Skipf("the host build does not run on %s: %s", release, reason)
		}
	case recipe.BuilderContainer:
		if _, reason := quadlet(t, instance); reason != "" {
			t.Skipf("the container build does not run on %s: %s", release, reason)
		}

		brrito(t, instance, "install", machinePodman)
	}

	newest, previous, ok := pins(r, built)
	require.True(t, ok, "the lock has two versions with a build")

	install := []string{
		"install", "qbittorrent", "--owner", owner, "--name", builtName,
		"--source", string(built), "--set", recipe.SetBuilder + "=" + builder,
	}
	key := owner + "/" + builtName
	writePatch := func(content string) {
		sh(t, instance, "mkdir -p "+builtPatches+" && cat >"+builtPatch+" <<'EOF'\n"+content+"EOF")
	}

	step(t, "prebuilt", func(t *testing.T) {
		brrito(t, instance, "install", "qbittorrent", "--owner", owner)
		saved(t, instance, "qbittorrent")

		assertUp(t, instance, "qbittorrent")
		assertBuild(t, instance, prebuilt, "qbittorrent", newest, libtorrent)
	})

	downloaded := runOf(t, instance, "qbittorrent")
	refused := false

	step(t, "build", func(t *testing.T) {
		writePatch(versionPatch)

		start := time.Now()
		res, err := runBrrito(t, instance, slices.Concat(install, []string{"--version", previous})...)

		if strings.Contains(res.Stderr, "does not shut the host builder in") {
			// systemd in this system container leaves part of a unit's
			// sandbox out, so brrito has to refuse, say what builds, and
			// leave no instance. That is all there is to check here.
			require.NotEqual(t, "1", os.Getenv(envVM), "systemd did not isolate the build in a virtual machine: %s", res.Stderr)
			assert.Equal(t, recipe.BuilderHost, builder)
			assert.Equal(t, 1, res.ExitCode)
			assert.Contains(t, res.Stderr, "--set "+recipe.SetBuilder+"="+recipe.BuilderContainer)
			assert.NotContains(t, brrito(t, instance, "list"), builtName)

			t.Logf("systemd leaves part of the sandbox out in this container, and the build refused: %s", res.Stderr)

			refused = true

			return
		}

		require.NoError(t, err, "stdout: %s", res.Stdout)
		t.Logf("%s built %s on the %s builder and installed it in %s", release, previous, builder, time.Since(start).Round(time.Second))

		assert.Contains(t, res.Stdout, "on the "+builder+" builder")
		assert.Contains(t, res.Stdout, key+" "+previous+" libtorrent="+libtorrent+" is installed\n")
		saved(t, instance, builtName)

		// Both run, each its own program: the download says its version,
		// and the build what the patch made of it.
		assertUp(t, instance, "qbittorrent")
		assertUp(t, instance, builtName)
		assert.Equal(t, "qBittorrent v"+newest, reports(t, instance, "qbittorrent"))
		assert.Equal(t, "qBittorrent v"+previous+" ("+patchMark+")", reports(t, instance, builtName))
		assert.Equal(t, downloaded, runOf(t, instance, "qbittorrent"), "the download was touched")

		var got builtStatus
		require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "status", builtName, "--output=json")), &got))
		assert.Equal(t, string(built), got.Source)
		assert.Equal(t, previous, got.Version)

		if assert.NotNil(t, got.Build) {
			assert.Equal(t, builder, got.Build.Builder)
			assert.Equal(t, []string{"qbittorrent/version.patch"}, got.Build.Patches)
		}

		// The web UI of the build takes the password brrito made for it.
		port := status(t, instance, builtName).Inputs["webui_port"]
		assert.Equal(t, "v"+previous, webUI(t, instance, port, owner, password(t, instance, builtName)))

		program := "/var/lib/brrito/instances/" + key + "/current/bin/qbittorrent-nox"

		if builder == recipe.BuilderHost {
			// It links the release's Qt, which stays as a package of the
			// instance, and what compiled it is left for apt to take.
			assert.Contains(t, sh(t, instance, "ldd "+program), "libQt6Core.so.6")

			marks := aptMarks(t, instance, []string{"libqt6core6t64", "qt6-base-dev"})
			assert.Equal(t, "manual", marks["libqt6core6t64"])
			assert.Equal(t, "auto", marks["qt6-base-dev"])
		} else {
			// One static program, which needs nothing of the release.
			assert.Contains(t, sh(t, instance, "ldd "+program+" 2>&1 || true"), "statically linked")
		}

		brrito(t, instance, "doctor")
	})

	if refused {
		return
	}

	step(t, "stale_patch", func(t *testing.T) {
		// The version of the install holds the instance until its entry
		// allows a newer one, which changes nothing by itself.
		assert.Contains(t, brrito(t, instance, slices.Concat(install, []string{"--version", "latest"})...), "is up to date\n")

		before := runOf(t, instance, builtName)
		store := sh(t, instance, "ls "+storeDir)
		desired := sh(t, instance, "cat "+desiredPath)

		writePatch(stalePatch)

		res, err := runBrrito(t, instance, "upgrade", builtName)
		require.Error(t, err, "stdout: %s", res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stderr, "could not build qbittorrent "+newest)
		assert.Contains(t, res.Stderr, "patch version.patch does not apply to source qbittorrent: Hunk #1 FAILED")

		// Nothing of the instance changed: the program, the unit's run, the
		// link and what brrito recorded.
		assert.Equal(t, before, runOf(t, instance, builtName))
		assert.Equal(t, desired, sh(t, instance, "cat "+desiredPath))
		assert.Equal(t, previous, status(t, instance, builtName).Version)
		assert.Equal(t, "qBittorrent v"+previous+" ("+patchMark+")", reports(t, instance, builtName))
		assertUp(t, instance, builtName)

		// The patch failed before anything compiled: nothing new is in the
		// store.
		assert.Equal(t, store, sh(t, instance, "ls "+storeDir))
	})

	step(t, "upgrade", func(t *testing.T) {
		before := runOf(t, instance, builtName)

		writePatch(versionPatch)

		start := time.Now()
		out := brrito(t, instance, "upgrade", builtName)
		t.Logf("%s built %s on the %s builder and upgraded to it in %s", release, newest, builder, time.Since(start).Round(time.Second))

		assert.Contains(t, out, key+" is moved from "+previous+" to "+newest+"\n")

		assertUp(t, instance, builtName)
		assert.Equal(t, newest, status(t, instance, builtName).Version)
		assert.Equal(t, "qBittorrent v"+newest+" ("+patchMark+")", reports(t, instance, builtName))

		after := runOf(t, instance, builtName)
		assert.NotEqual(t, before.Dir, after.Dir)
		assert.NotEqual(t, before.Invocation, after.Invocation)
		// The build it left stays in the store for a move back.
		sh(t, instance, "test -d "+before.Dir)

		// The download beside it ran through all of it.
		assert.Equal(t, downloaded, runOf(t, instance, "qbittorrent"), "the download was touched")
		assert.Equal(t, "qBittorrent v"+newest, reports(t, instance, "qbittorrent"))

		brrito(t, instance, "doctor")
		assert.Contains(t, brrito(t, instance, "upgrade", builtName), key+" is up to date on "+newest+"\n")
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", builtName, "--purge")
		brrito(t, instance, "remove", "qbittorrent", "--purge")

		// The patch is the user's file, which a purge leaves.
		sh(t, instance, "test -f "+builtPatch)

		assert.Empty(t, listed(t, instance))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*'"))
	})
}
