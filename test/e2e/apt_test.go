//go:build e2e

package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	// buildTimeout covers compiling a test binary on a cold build cache.
	buildTimeout = 5 * time.Minute

	hostSuitePath = "/root/host.test"
)

// TestHostApt runs the host's apt conformance suite as root on the machine
// under test. The engine's tests install packages on a fake apt, and this
// holds the fake to what apt and dpkg do on each distro the e2e launches.
func TestHostApt(t *testing.T) {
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
	instance := launch(t)

	suite := buildSuite(t, "github.com/autobrr/brrito/internal/host")

	require.NoError(t, instance.PushFile(t.Context(), suite, hostSuitePath, 0o755))

	t.Log(sh(t, instance, "BRRITO_TEST_USERS=1 "+hostSuitePath+" -test.run '^TestConformance_SystemUser$' -test.v"))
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
