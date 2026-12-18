//go:build e2e

// Package e2e runs brrito on real machines. Each test launches a throwaway Incus
// instance, pushes the binary under test into it and drives it there.
//
// `make e2e` fills in the environment the suite reads:
//
//	BRRITO_E2E_BINARY  path to the brrito binary under test, required
//	BRRITO_E2E_IMAGE   Incus image to launch, images:debian/13 when unset
//	BRRITO_E2E_VM      1 launches a virtual machine in place of a system container
//	BRRITO_E2E_RUNTIME native, container or build runs the tests of that runtime alone
//	BRRITO_E2E_BUILDER host or container is the builder a test that compiles uses
//	BRRITO_E2E_KEEP    1 keeps the instance of a failed test for inspection
package e2e

import (
	"cmp"
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	envBinary  = "BRRITO_E2E_BINARY"
	envImage   = "BRRITO_E2E_IMAGE"
	envVM      = "BRRITO_E2E_VM"
	envRuntime = "BRRITO_E2E_RUNTIME"
	envKeep    = "BRRITO_E2E_KEEP"

	// The runtimes a run can be held to. A test is of the container runtime
	// when its machine runs containers, and of the build runtime when it
	// compiles an app, which takes longer than every other test together.
	runtimeNative    = "native"
	runtimeContainer = "container"
	runtimeBuild     = "build"

	defaultImage = "images:debian/13"

	// `make e2e-clean` finds leftover instances by this prefix.
	instancePrefix = "brrito-e2e-"

	// Covers an image download and a VM boot on a CI runner without KVM to spare.
	launchTimeout = 10 * time.Minute
	deleteTimeout = time.Minute
	// An instance has booted before its network is up.
	onlineTimeout = 2 * time.Minute
	// Covers a package index and one small package from a slow mirror.
	packageTimeout = 5 * time.Minute

	brritoPath = "/usr/local/bin/brrito"

	// caBundle holds every CA certificate the machine trusts, once the
	// ca-certificates package is installed.
	caBundle = "/etc/ssl/certs/ca-certificates.crt"
)

// launch returns a booted instance with the binary under test installed as
// brrito. The instance is deleted when the test ends.
func launch(t *testing.T) *incus.Instance {
	t.Helper()

	only(t, runtimeNative)

	return launchWith(t, incus.LaunchOptions{})
}

// launchNesting is launch for a test that runs containers in the instance.
func launchNesting(t *testing.T) *incus.Instance {
	t.Helper()

	only(t, runtimeContainer)

	return launchWith(t, incus.LaunchOptions{Nesting: true})
}

// launchPeer returns a second instance for a test to reach its first one
// from, as another machine on the same network. It is part of whichever
// runtime's test asks for it.
func launchPeer(t *testing.T) *incus.Instance {
	t.Helper()

	return launchWith(t, incus.LaunchOptions{})
}

// only skips the test when the run is held to another runtime. The tests of
// all three do not fit in the time one CI job has, so CI runs each in a job
// of its own.
func only(t *testing.T, runtime string) {
	t.Helper()

	held := os.Getenv(envRuntime)
	require.Contains(t, []string{"", runtimeNative, runtimeContainer, runtimeBuild}, held, "%s names no runtime", envRuntime)

	if held != "" && held != runtime {
		t.Skipf("%s=%s leaves out a test of the %s runtime", envRuntime, held, runtime)
	}
}

// launchWith is launch with options beyond the ones every test gets from the
// environment: the image, the name and whether it is a virtual machine.
func launchWith(t *testing.T, opts incus.LaunchOptions) *incus.Instance {
	t.Helper()

	binary := os.Getenv(envBinary)
	require.NotEmpty(t, binary, "%s must point at the brrito binary under test", envBinary)

	ctx, cancel := context.WithTimeout(t.Context(), launchTimeout)
	defer cancel()

	opts.Image = cmp.Or(os.Getenv(envImage), defaultImage)
	opts.Name = instancePrefix + strings.ToLower(rand.Text()[:8])
	opts.VM = os.Getenv(envVM) == "1"

	instance, err := incus.NewClient().Launch(ctx, opts)
	require.NoError(t, err)

	t.Cleanup(func() {
		if t.Failed() && os.Getenv(envKeep) == "1" {
			t.Logf("keeping instance %s", instance.Name)

			return
		}

		// t.Context() is canceled before cleanups run.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), deleteTimeout)
		defer cancel()

		assert.NoError(t, instance.Delete(ctx))
	})

	require.NoError(t, instance.WaitReady(ctx))
	require.NoError(t, instance.PushFile(ctx, binary, brritoPath, 0o755))

	return instance
}

// connected waits until the instance reaches the internet. An instance has
// booted before its network is up.
func connected(t *testing.T, instance *incus.Instance) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), onlineTimeout)
	defer cancel()

	// bash opens the connection itself, so the image needs no curl.
	const connect = "exec 3<>/dev/tcp/github.com/443"

	for {
		_, err := instance.Exec(ctx, "timeout", "5", "bash", "-c", connect)
		if err == nil {
			return
		}

		select {
		case <-ctx.Done():
			require.NoError(t, err, "instance %s never got online", instance.Name)
		case <-time.After(time.Second):
		}
	}
}

// online waits until the instance reaches the internet and trusts what it
// finds there, which a test that downloads a release needs. A minimal image
// may come without the certificates a TLS download is checked against.
// TestNoCACertificates is the test that starts without them.
func online(t *testing.T, instance *incus.Instance) {
	t.Helper()

	connected(t, instance)

	if _, err := instance.Exec(t.Context(), "test", "-s", caBundle); err == nil {
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), packageTimeout)
	defer cancel()

	_, err := instance.Exec(ctx, "sh", "-c", "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install --yes ca-certificates")
	require.NoError(t, err)
}
