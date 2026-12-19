//go:build e2e

package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/require"
)

const (
	// buildTimeout covers compiling a test binary on a cold build cache.
	buildTimeout = 5 * time.Minute

	hostSuitePath  = "/root/host.test"
	buildSuitePath = "/root/build.test"
)

// TestHostApt runs the host's apt conformance suite as root on the machine
// under test. The engine's tests install packages on a fake apt, and this
// holds the fake to what apt and dpkg do on each distro the e2e launches.
func TestHostApt(t *testing.T) {
	t.Parallel()

	// The machine comes first: a run that leaves the test out builds no
	// suite.
	instance := launch(t)
	online(t, instance)

	suite := buildSuite(t, "github.com/autobrr/brrito/internal/host")

	require.NoError(t, instance.PushFile(t.Context(), suite, hostSuitePath, 0o755))

	t.Log(sh(t, instance, "BRRITO_TEST_APT=1 "+hostSuitePath+" -test.run '^TestConformance_Apt$' -test.v"))
}

// TestHostUsers runs the host's user conformance suite as root on the
// machine under test. The engine's tests make system users on a fake, and
// this holds the fake to what useradd and userdel do on each distro the
// e2e launches.
func TestHostUsers(t *testing.T) {
	t.Parallel()

	instance := launch(t)

	suite := buildSuite(t, "github.com/autobrr/brrito/internal/host")

	require.NoError(t, instance.PushFile(t.Context(), suite, hostSuitePath, 0o755))

	t.Log(sh(t, instance, "BRRITO_TEST_USERS=1 "+hostSuitePath+" -test.run '^TestConformance_SystemUser$' -test.v"))
}

// TestHostIsolated runs the host's suite of RunIsolated as root on the
// machine under test. The engine's tests build on a fake, and this holds the
// fake to what systemd does with a transient unit of a user of its own, on
// each distro the e2e launches: the sandbox, the work directory handed over
// and back, and a unit stopped when its context ends.
//
// A system container gets nesting, which lets systemd 249 and 252 make the
// sandbox. systemd 255 and newer still leave part of it out in one, and
// there the run has to refuse, which is all this checks. A virtual machine
// runs the whole suite on every release.
func TestHostIsolated(t *testing.T) {
	// Not parallel: TestConformance_Isolated_Canceled stops a unit two
	// seconds in and needs it to have started by then, which a machine that
	// shares the runner may not manage.

	only(t, runtimeNative)

	instance := launchWith(t, incus.LaunchOptions{Nesting: true})

	suite := buildSuite(t, "github.com/autobrr/brrito/internal/host")

	require.NoError(t, instance.PushFile(t.Context(), suite, hostSuitePath, 0o755))

	probe := sh(t, instance, "BRRITO_TEST_SYSTEMD=1 BRRITO_TEST_SYSTEMD_REFUSE=1 "+hostSuitePath+" -test.run '^TestLocal_RunIsolated_Sandbox$' -test.v")
	ranOnMachine(t, probe, "TestLocal_RunIsolated_Sandbox")

	if strings.Contains(probe, "and the run refused") {
		require.NotEqual(t, "1", os.Getenv(envVM), "systemd did not isolate the unit in a virtual machine: %s", probe)
		t.Logf("systemd leaves part of the sandbox out in this container, and the run refused: %s", probe)

		return
	}

	output := sh(t, instance, "BRRITO_TEST_SYSTEMD=1 "+hostSuitePath+" -test.run '^(TestConformance_Isolated|TestLocal_RunIsolated_(Sandbox|Leftover|NotIsolated)|TestLocal_EndIsolated_Leftover)' -test.v")
	t.Log(output)
	ranOnMachine(t, output,
		"TestConformance_Isolated/local",
		"TestConformance_Isolated_Exit/local",
		"TestConformance_Isolated_Canceled/canceled/local",
		"TestConformance_Isolated_Canceled/deadline/local",
		"TestConformance_Isolated_Refused/local",
		"TestLocal_RunIsolated_Sandbox",
		"TestLocal_RunIsolated_Leftover",
		"TestLocal_RunIsolated_NotIsolated",
		"TestLocal_EndIsolated_Leftover",
	)

	// A whole build on the host builder, where systemd isolates its unit:
	// sources unpacked, a patch applied by the release's GNU patch, a
	// package from apt handed back, and a script that installs a program.
	builds := buildSuite(t, "github.com/autobrr/brrito/internal/build")

	require.NoError(t, instance.PushFile(t.Context(), builds, buildSuitePath, 0o755))

	output = sh(t, instance, "BRRITO_TEST_SYSTEMD=1 "+buildSuitePath+" -test.run '^TestLocal_Build_Host$' -test.v")
	t.Log(output)
	ranOnMachine(t, output, "TestLocal_Build_Host")
}

// TestHostIsolatedUnnested runs a build's unit in a system container with
// no nesting, as a seedbox in an LXC container may be. systemd there leaves
// out PrivateNetwork on some releases and TemporaryFileSystem on others,
// and starts the unit anyway, so the run has to be isolated or refused.
func TestHostIsolatedUnnested(t *testing.T) {
	t.Parallel()

	instance := launch(t)

	suite := buildSuite(t, "github.com/autobrr/brrito/internal/host")

	require.NoError(t, instance.PushFile(t.Context(), suite, hostSuitePath, 0o755))

	output := sh(t, instance, "BRRITO_TEST_SYSTEMD=1 BRRITO_TEST_SYSTEMD_REFUSE=1 "+hostSuitePath+" -test.run '^TestLocal_RunIsolated_Sandbox$' -test.v")
	t.Log(output)
	ranOnMachine(t, output, "TestLocal_RunIsolated_Sandbox")
}

// buildSuite compiles the tests of a package into a static binary, which
// runs on every distro.
func buildSuite(t *testing.T, pkg string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), buildTimeout)
	defer cancel()

	out := filepath.Join(t.TempDir(), filepath.Base(pkg)+".test")

	cmd := exec.CommandContext(ctx, "go", "test", "-c", "-o", out, pkg)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")

	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)

	return out
}
