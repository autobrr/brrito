//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// source is what a test installs its app from. The test of an app that has an
// image runs once per source and takes both through the same steps, which
// holds the container runtime to what the native one does.
type source string

const (
	prebuilt source = "prebuilt"
	image    source = "image"
	// built is the app compiled on the machine, which runs natively as the
	// download does. TestQbittorrentBuild and TestRtorrentBuild are its
	// tests: a compile takes too long for every app's test to run a third
	// time.
	built source = "build"
)

// machinePodman is the instance machine installs for the image source,
// which is the machine's and no owner's.
const machinePodman = "podman"

// withoutQuadlet are the releases whose Podman reads no Quadlet file. The
// recipe says the same of them, and the tests hold it to this list: a
// release it refused by mistake would skip every test that runs a container,
// and pass.
var withoutQuadlet = []string{"debian-12", "ubuntu-22.04"}

// noQuadlet is the reason the machines of this run take no container, once a
// test has found it. Every test of a run launches the same image, so a test
// that starts after it skips before it launches a machine. Tests that run in
// parallel share it, and the ones already launching find out for themselves.
var noQuadlet struct {
	sync.Mutex

	reason string
}

// quadletRefused returns the reason noQuadlet holds, empty until a test
// found one.
func quadletRefused() string {
	noQuadlet.Lock()
	defer noQuadlet.Unlock()

	return noQuadlet.reason
}

// quadlet returns the instance's release, and the reason Podman's recipe
// gives for not installing on it, which is empty for a release that runs
// containers.
func quadlet(t *testing.T, instance *incus.Instance) (release, reason string) {
	t.Helper()

	release = sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`)
	reason, refused := shipped(t, machinePodman).Unsupported[release]

	require.Equal(t, slices.Contains(withoutQuadlet, release), refused, "recipe podman on %s: '%s'", release, reason)

	return release, reason
}

// eachSource runs an app's test from its release and from its image, each
// on a machine of its own, at the same time. The test lists the Podman the
// image's machine installs, and only the image's subtest keeps it, so a run
// held to Podman leaves the release's out. A test that goes through the
// catalog lists its recipes in each source's subtest itself.
func eachSource(t *testing.T, test func(t *testing.T, src source)) {
	track(t)

	names, listed := usedBy(t)

	for _, src := range []source{prebuilt, image} {
		t.Run(string(src), func(t *testing.T) {
			switch {
			case !listed:
				track(t)
			case src == image:
				uses(t, names...)
			default:
				uses(t, slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == machinePodman })...)
			}

			t.Parallel()

			test(t, src)
		})
	}
}

// machine returns a booted instance that is online, with the owner on it and
// what an install from the source needs first: for an image, Podman. A
// release whose Podman reads no Quadlet file skips the test, and TestPodman
// checks what such a release is told.
func (s source) machine(t *testing.T) *incus.Instance {
	t.Helper()

	if s != image {
		instance := launch(t)
		online(t, instance)

		sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

		return instance
	}

	instance := containerMachine(t)
	brrito(t, instance, "install", machinePodman)

	// Podman 4.9 makes a lock under root's home at its first command, which
	// is none of an install's to leave or to take.
	sh(t, instance, "podman info >/dev/null")

	return instance
}

// containerMachine returns a booted instance that may run containers, online
// and with the owner on it, and nothing of brrito's yet. A release whose
// Podman reads no Quadlet file skips the test.
func containerMachine(t *testing.T) *incus.Instance {
	t.Helper()

	if reason := quadletRefused(); reason != "" {
		t.Skip(reason)
	}

	instance := launchNesting(t)
	// The image may come without CA certificates, which Podman's recipe
	// lists for the pull.
	connected(t, instance)

	if release, reason := quadlet(t, instance); reason != "" {
		noQuadlet.Lock()
		noQuadlet.reason = release + " has no Podman that reads a Quadlet file"
		noQuadlet.Unlock()

		t.Skip(quadletRefused())
	}

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	return instance
}

// args are the arguments of a brrito command that installs from the source.
// An install that names none takes the recipe's default for a new instance,
// which is the release.
func (s source) args(args ...string) []string {
	if s == image {
		return append(args, "--source", string(image))
	}

	return args
}

// install runs brrito install with args from the source, which has to
// succeed, and returns what it printed.
func (s source) install(t *testing.T, instance *incus.Instance, args ...string) string {
	t.Helper()

	return brrito(t, instance, s.args(append([]string{"install"}, args...)...)...)
}

// unitFile is the file brrito writes for the unit of an instance: the unit
// itself, or the Quadlet file Podman makes the unit of.
func (s source) unitFile(name string) string {
	if s == image {
		return "/etc/containers/systemd/brrito-" + name + ".container"
	}

	return "/etc/systemd/system/brrito-" + name + ".service"
}

// environment returns the variables the app of an instance was started
// with: the ones of its unit, or of its container.
func (s source) environment(t *testing.T, instance *incus.Instance, name string) string {
	t.Helper()

	if s == image {
		return sh(t, instance, "podman inspect brrito-"+name+` --format '{{join .Config.Env " "}}'`)
	}

	return sh(t, instance, "systemctl show brrito-"+name+".service --property=Environment --value")
}

// packages returns the apt packages an install of the shipped recipe name
// brings on the instance's release. An image holds what its program needs,
// and a hook runs on the machine from either source.
func (s source) packages(t *testing.T, instance *incus.Instance, name string) []string {
	t.Helper()

	if s == image {
		return shipped(t, name).Hooks.Packages()
	}

	return aptPackages(t, instance, name)
}

// listed returns the instances brrito manages, without the Podman that
// machine installed.
func listed(t *testing.T, instance *incus.Instance) []instanceStatus {
	t.Helper()

	var list []instanceStatus
	require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "list", "--output=json")), &list))

	return slices.DeleteFunc(list, func(got instanceStatus) bool {
		return got.Name == machinePodman
	})
}

// runsAs checks that every process of a program runs as user. A container's
// processes show on the machine under the user they have there, since the
// container shares the machine's users.
func runsAs(t *testing.T, instance *incus.Instance, program, user string) {
	t.Helper()

	assert.Equal(t, user, sh(t, instance, "ps -o user= -C "+program+" | sort --unique"), "user of %s", program)
}

// leave takes off the machine what machine put on it, once the test's own
// instances are removed, so that a test ends on a brrito that manages
// nothing from either source.
func (s source) leave(t *testing.T, instance *incus.Instance) {
	t.Helper()

	if s == image {
		assert.Contains(t, brrito(t, instance, "remove", machinePodman), "podman is removed")
		// A container that outlived its unit would be none of systemd's.
		assert.Empty(t, strings.TrimSpace(sh(t, instance, "podman ps --all --quiet")))
	}
}
