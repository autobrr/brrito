//go:build e2e

package e2e

import (
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	podmanState = "/var/lib/brrito/instances/@machine/podman/state.json"

	// ownUnit is a container the machine's admin runs, which brrito has no
	// part in. Its name keeps clear of brrito-, which brrito's own start with.
	ownUnit      = "own-autobrr.service"
	ownContainer = "/etc/containers/systemd/own-autobrr.container"
	ownHealth    = "/api/healthz/liveness"
	ownPort      = "7474"
	ownImage     = "ghcr.io/autobrr/autobrr:v1.92.0@sha256:31e3bddf14c9e9ade98610b3f105626dbc67e99b9574e03f3c3866dac01f5fb4"
)

// ownQuadlet is the admin's container: autobrr from its project's image,
// pinned by digest as a lock pins one, on Podman's own network with its port
// published on the machine. That takes the network backend and the firewall
// tool the recipe lists, and the pull takes the CA certificates. The pull is
// part of the start, so the start gets the time a pull can take.
const ownQuadlet = `[Container]
Image=` + ownImage + `
Environment=AUTOBRR__HOST=0.0.0.0
Volume=/srv/own-autobrr:/config
PublishPort=127.0.0.1:` + ownPort + `:7474

[Service]
TimeoutStartSec=600
`

// ownAnswers reports the status code the admin's container answers its
// health check with, 000 when it gave none within a minute. A read gives up
// after a few seconds, so a port that takes the connection and stays silent
// counts as no answer.
func ownAnswers(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	code := sh(t, instance, `
for try in $(seq 60); do
  if exec 3<>/dev/tcp/127.0.0.1/`+ownPort+`; then
    printf 'GET `+ownHealth+` HTTP/1.0\r\nHost: localhost\r\n\r\n' >&3
    read -r -t 5 _ code _ <&3
    exec 3<&-
    if [ "$code" = 200 ]; then echo "$code"; exit 0; fi
  fi 2>/dev/null
  sleep 1
done
echo "${code:-000}"
`)
	if code != "200" {
		t.Log(ownJournal(t, instance))
	}

	return code
}

// ownJournal says what systemd and Podman hold of the admin's container, for
// a failure to print.
func ownJournal(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	return sh(t, instance, "systemctl status "+ownUnit+" --no-pager --lines=0; journalctl --unit "+ownUnit+" --no-pager --lines=60; podman ps --all; true")
}

// ownRun names the run of the admin's container: the container's ID, which a
// restart changes, since Quadlet makes a new container at every start.
func ownRun(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	id := sh(t, instance, "podman ps --no-trunc --filter name=^systemd-own-autobrr$ --format '{{.ID}}'")
	require.NotEmpty(t, id, "the container of %s runs", ownUnit)

	return id
}

// TestPodman installs Podman from the distro's package as the container
// runtime of the machine, runs a container of the admin's own under it, and
// removes it, which leaves the package to apt and the container alone. On a
// release whose Podman is too old, the install is refused with the reason
// and an app still installs natively.
func TestPodman(t *testing.T) {
	uses(t, append([]string{machinePodman}, imageApps...)...)
	t.Parallel()

	instance := launchNesting(t)

	// The image may come without CA certificates, which the recipe lists
	// for Podman as it would for any app.
	connected(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	if release, reason := quadlet(t, instance); reason != "" {
		podmanRefused(t, instance, release, reason)

		return
	}

	packages := append([]string{"podman"}, aptPackages(t, instance, "podman")...)
	marksBefore := aptMarks(t, instance, packages)

	// released is how apt holds the packages once brrito has let go of them:
	// for another's sake, but one that was installed by hand before brrito.
	released := func(byHand ...string) map[string]string {
		want := make(map[string]string, len(packages))

		for _, name := range packages {
			want[name] = "auto"
			if marksBefore[name] == "manual" || slices.Contains(byHand, name) {
				want[name] = "manual"
			}
		}

		return want
	}

	step(t, "dry_run", func(t *testing.T) {
		require.Equal(t, "missing", marksBefore["podman"])

		dry := brrito(t, instance, "install", "podman", "--dry-run")
		for _, name := range packages {
			if marksBefore[name] == "missing" {
				assert.Contains(t, dry, "create package "+name+"\n")
			}
		}

		assert.NotContains(t, dry, " unit ")
		assert.Equal(t, marksBefore, aptMarks(t, instance, packages))
	})

	step(t, "refused", func(t *testing.T) {
		for _, tt := range []struct {
			args    []string
			wantErr string
		}{
			{args: []string{"--owner", owner}, wantErr: "installed once for the machine, and takes no owner"},
			{args: []string{"--version", "5.4.2"}, wantErr: "takes no version, url or sha256"},
		} {
			res, err := runBrrito(t, instance, append([]string{"install", "podman"}, tt.args...)...)
			require.Error(t, err, "%v: %s", tt.args, res.Stdout)
			assert.Equal(t, 2, res.ExitCode, tt.args)
			assert.Contains(t, res.Stderr, tt.wantErr)
		}

		assert.Equal(t, marksBefore, aptMarks(t, instance, packages))
	})

	step(t, "install", func(t *testing.T) {
		out := brritoAs(t, instance, owner, "install", "podman")
		assert.Contains(t, out, "podman is installed")

		for name, mark := range aptMarks(t, instance, packages) {
			assert.Equal(t, "manual", mark, name)
		}

		// The release's Podman reads a Quadlet file, and a machine that
		// had none before takes netavark for its networks.
		sh(t, instance, "podman --version && test -x /usr/lib/systemd/system-generators/podman-system-generator")
		assert.Equal(t, "netavark", sh(t, instance, "podman info --format '{{.Host.NetworkBackend}}'"))

		got := status(t, instance, "podman")
		assert.Empty(t, got.Owner)
		assert.Empty(t, got.Version)
		assert.Empty(t, got.Unit, "Podman runs no daemon")
		assert.Nil(t, got.Health)

		sh(t, instance, "test -s "+podmanState)
		assert.Empty(t, sh(t, instance, "ls /etc/systemd/system /etc/containers/systemd 2>/dev/null | grep '^brrito-' || true"))

		desired := sh(t, instance, "cat "+desiredPath)
		assert.Contains(t, desired, "recipe = 'podman'")
		assert.NotContains(t, desired, "owner =")

		assert.Contains(t, brrito(t, instance, "install", "podman"), "podman is up to date")
		assert.Regexp(t, `(?m)^podman is up to date$`, brrito(t, instance, "apply"))
		assert.Equal(t, "podman: ok\n", brrito(t, instance, "doctor"))
		assert.Regexp(t, `(?m)^podman\s+-\s+podman\s`, brrito(t, instance, "list"))
	})

	step(t, "own_container", func(t *testing.T) {
		// What brrito installed is enough for a container under systemd,
		// with a volume and a port published on the machine.
		sh(t, instance, "mkdir -p /srv/own-autobrr /etc/containers/systemd && cat >"+ownContainer+" <<'EOF'\n"+ownQuadlet+"EOF\nsystemctl daemon-reload")

		res, err := instance.Exec(t.Context(), "systemctl", "start", ownUnit)
		if !assert.NoError(t, err, "stdout: %s", res.Stdout) {
			t.Log(ownJournal(t, instance))
			t.FailNow()
		}

		require.Equal(t, "200", ownAnswers(t, instance))

		// The port is open on the machine's loopback and nowhere else, and
		// the app wrote its files through the volume.
		assert.Equal(t, []string{"127.0.0.1:" + ownPort}, slices.DeleteFunc(listening(t, instance), func(addr string) bool {
			return !strings.HasSuffix(addr, ":"+ownPort)
		}))
		assert.NotEmpty(t, sh(t, instance, "ls -A /srv/own-autobrr"))

		// brrito has no quarrel with a container that is not its own.
		assert.Contains(t, brrito(t, instance, "install", "podman"), "podman is up to date")
		assert.Equal(t, "podman: ok\n", brrito(t, instance, "doctor"))
	})

	step(t, "remove", func(t *testing.T) {
		run := ownRun(t, instance)

		out := brrito(t, instance, "remove", "podman")
		assert.Contains(t, out, "podman is removed")

		// brrito removes no package: Podman is apt's to take with
		// autoremove, with what brrito installed beside it.
		assert.Equal(t, released(), aptMarks(t, instance, packages))

		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
		assert.NotContains(t, sh(t, instance, "cat "+desiredPath), "podman")
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/instances"))

		// The admin's container is none of brrito's: it runs on, without a
		// restart, and its file and image are where they were.
		assert.Equal(t, "active", sh(t, instance, "systemctl is-active "+ownUnit))
		assert.Equal(t, run, ownRun(t, instance))
		assert.Equal(t, "200", ownAnswers(t, instance))
		sh(t, instance, "test -s "+ownContainer+" && podman image exists "+ownImage)
	})

	step(t, "there_before_brrito", func(t *testing.T) {
		// A Podman the admin installed by hand is taken as it is, and stays
		// theirs when brrito lets go of it.
		sh(t, instance, "apt-mark manual podman >/dev/null")

		run := ownRun(t, instance)

		assert.Contains(t, brrito(t, instance, "install", "podman"), "podman is installed")
		assert.Equal(t, run, ownRun(t, instance))

		assert.Contains(t, brrito(t, instance, "remove", "podman"), "podman is removed")
		assert.Equal(t, released("podman"), aptMarks(t, instance, packages))
		assert.Equal(t, run, ownRun(t, instance))
	})
}

// imageApps are the shipped recipes that have an image.
var imageApps = []string{"autobrr", "qui", "qbittorrent", "sonarr", "radarr", "prowlarr"}

// podmanRefused checks a release whose Podman has no Quadlet: the install
// is refused before anything changes, so is every app from its image, with
// the reason and the source that does install, and an app installs natively
// as it did before.
func podmanRefused(t *testing.T, instance *incus.Instance, release, reason string) {
	t.Helper()

	wantErr := "recipe podman does not install on " + release + ": " + reason

	refused := func(wantErr string, args ...string) {
		t.Helper()

		res, err := runBrrito(t, instance, args...)
		require.Error(t, err, "%v: %s", args, res.Stdout)
		assert.Equal(t, 2, res.ExitCode, args)
		assert.Contains(t, res.Stderr, wantErr, args)
	}

	refused(wantErr, "install", "podman")
	refused(wantErr, "install", "podman", "--dry-run")

	for _, name := range imageApps {
		require.NotNil(t, shipped(t, name).Source.Image, "recipe %s has an image", name)

		refused(wantErr+": "+name+" installs here from its prebuilt source, without --source image",
			"install", name, "--owner", owner, "--source", "image")
	}

	assert.Equal(t, map[string]string{"podman": "missing"}, aptMarks(t, instance, []string{"podman"}))
	assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
	sh(t, instance, "! grep -qs -e podman -e image "+desiredPath)

	brrito(t, instance, "install", "autobrr", "--owner", owner)
	assertUp(t, instance, "autobrr")

	// An app that runs natively is not told to remove itself for a source
	// the machine cannot run.
	run := sh(t, instance, "systemctl show brrito-autobrr.service --property=InvocationID --value")

	refused(wantErr, "install", "autobrr", "--owner", owner, "--source", "image")

	assertUp(t, instance, "autobrr")
	assert.Equal(t, run, sh(t, instance, "systemctl show brrito-autobrr.service --property=InvocationID --value"))
	assert.Equal(t, "prebuilt", sh(t, instance, "brrito status autobrr | sed --quiet 's/^Source: *//p'"))
}

const (
	resourceSuitePath = "/root/resource.test"
	engineSuitePath   = "/root/engine.test"
)

// TestHostPodman runs the host's Podman conformance suite as root on a
// machine brrito installed Podman on, and then the tests of the image and of
// a container's unit. The engine's tests pull images and run containers on a
// fake Podman and a fake Quadlet, and build in a fake builder's container,
// and this holds the fake to what Podman and systemd do on each release that
// has both. Last it runs a container whose
// arguments and environment the engine quoted, which no fake can vouch for.
func TestHostPodman(t *testing.T) {
	uses(t, machinePodman)

	// Not parallel: TestConformance_Podman_StartLimit counts six starts
	// against systemd's limit of five in ten seconds, which other machines
	// on the runner could slow past the ten seconds.

	// The machine comes first: a run that leaves the test out, or a release
	// without Quadlet, then builds no suite.
	instance := image.machine(t)

	suite := buildSuite(t, "github.com/autobrr/brrito/internal/host")
	resources := buildSuite(t, "github.com/autobrr/brrito/internal/resource")
	engine := buildSuite(t, "github.com/autobrr/brrito/internal/engine")

	require.NoError(t, instance.PushFile(t.Context(), suite, hostSuitePath, 0o755))

	output := sh(t, instance, "BRRITO_TEST_PODMAN=1 "+hostSuitePath+" -test.run '^TestConformance_Podman' -test.v")
	t.Log(output)
	ranOnMachine(t, output,
		"TestConformance_Podman_Image/local",
		"TestConformance_Podman_Quadlet/local",
		"TestConformance_Podman_QuadletCheck/local",
		"TestConformance_Podman_StartLimit/local",
		"TestConformance_Podman_RunContainer/local",
		"TestConformance_Podman_RunContainer_Canceled/local",
		"TestConformance_Podman_RunContainer_Refused/local",
	)

	require.NoError(t, instance.PushFile(t.Context(), resources, resourceSuitePath, 0o755))

	output = sh(t, instance, "BRRITO_TEST_PODMAN=1 "+resourceSuitePath+" -test.run '^(TestImage|TestQuadletUnit)' -test.v")
	t.Log(output)
	ranOnMachine(t, output,
		"TestImage/local",
		"TestQuadletUnit/local",
		"TestQuadletUnit_Refused/local",
		"TestQuadletUnit_Delete_FileDeleted/not_reloaded/local",
		"TestQuadletUnit_Delete_FileDeleted/reloaded/local",
	)

	require.NoError(t, instance.PushFile(t.Context(), engine, engineSuitePath, 0o755))

	output = sh(t, instance, "BRRITO_TEST_PODMAN=1 "+engineSuitePath+" -test.run '^TestQuadletWord_Local$' -test.v")
	t.Log(output)
	ranOnMachine(t, output, "TestQuadletWord_Local")

	// A whole build on the container builder: the builder image pulled, its
	// packages fetched with a network and installed with none, and a script
	// that installs a program.
	builds := buildSuite(t, "github.com/autobrr/brrito/internal/build")

	require.NoError(t, instance.PushFile(t.Context(), builds, buildSuitePath, 0o755))

	output = sh(t, instance, "BRRITO_TEST_PODMAN=1 "+buildSuitePath+" -test.run '^TestLocal_Build_Container$' -test.v")
	t.Log(output)
	ranOnMachine(t, output, "TestLocal_Build_Container")
}

// ranOnMachine fails the test unless each named test of a suite passed, and
// none was skipped. A suite exits 0 as well when its tests skip the machine,
// or when its pattern matches no test.
func ranOnMachine(t *testing.T, output string, tests ...string) {
	t.Helper()

	assert.NotContains(t, output, "--- SKIP")

	for _, name := range tests {
		assert.Contains(t, output, "--- PASS: "+name+" (")
	}
}
