package cli

import (
	"testing"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --source image runs the app in a container, and the instance's entry
// keeps the choice.
func TestInstall_Source(t *testing.T) {
	a, f := newTestApp(t)

	_, err := run(t, a, "install", "boxed", "--owner", "ze0s", "--source", "image")
	require.EqualError(t, err, "recipe boxed requires container-runtime, which nothing installed provides to ze0s/boxed: install podman first")
	assert.True(t, errors.IsInvalid(err))

	mustRun(t, a, "install", "podman")

	out := mustRun(t, a, "install", "boxed", "--owner", "ze0s", "--source", "image", "--dry-run")
	assert.Contains(t, out, "create image registry.example.com/demo/boxed@sha256:2222222222222222222222222222222222222222222222222222222222222222\n")
	assert.Contains(t, out, "create unit brrito-boxed.service\n")
	assert.NotContains(t, out, "artifact")

	out = mustRun(t, a, "install", "boxed", "--owner", "ze0s", "--source", "image", "--set", "data_root="+testHome)
	assert.Contains(t, out, "ze0s/boxed 2.0.0 is installed\n")
	assert.Equal(t, []string{testBoxedImage}, f.Pulls())
	assert.Contains(t, readFile(t, f, testBoxedUnit), "Image="+testBoxedImage+"\n")
	assert.Equal(t, host.UnitActive, f.Unit("brrito-boxed.service").Active)

	assert.Equal(t, []desired.Instance{
		{Recipe: "podman"},
		{Recipe: "boxed", Owner: "ze0s", Source: "image", Set: map[string]string{"data_root": testHome}},
	}, readDesired(t, f))

	assert.Equal(t, `Instance: ze0s/boxed
Recipe:   boxed
Source:   image
Version:  2.0.0
Unit:     brrito-boxed.service, active, enabled
Health:   healthy at http://127.0.0.1:7494/healthz
Inputs:
  port = 7494
`, mustRun(t, a, "status", "boxed"))

	// The entry keeps the source, so an install that names none stays on it
	// and an apply finds nothing to do.
	assert.Equal(t, "wait up to 1m for http://127.0.0.1:7494/healthz\nze0s/boxed 2.0.0 is up to date\n", mustRun(t, a, "install", "boxed", "--owner", "ze0s"))
	assert.Contains(t, mustRun(t, a, "apply"), "ze0s/boxed 2.0.0 is up to date\n")

	_, err = run(t, a, "install", "boxed", "--owner", "ze0s", "--source", "prebuilt")
	require.EqualError(t, err, "instance ze0s/boxed runs from the recipe's image source, and brrito moves no instance to another: remove it and install it with --source prebuilt, which keeps its config directory")
	assert.True(t, errors.IsInvalid(err))

	_, err = run(t, a, "install", "demo", "--owner", "ze0s", "--source", "image")
	require.ErrorContains(t, err, "recipe demo has no source 'image': it has prebuilt")
	assert.True(t, errors.IsInvalid(err))

	// Podman stays while the container needs it.
	_, err = run(t, a, "remove", "podman")
	require.ErrorContains(t, err, "ze0s/boxed requires container-runtime, which podman alone provides: remove ze0s/boxed first")

	mustRun(t, a, "remove", "boxed")
	mustRun(t, a, "remove", "podman")
	assert.Empty(t, listed(t, a))
}

// A file that lists an app in a container ahead of Podman still installs
// Podman first, and the download beside it needs none.
func TestApply_Source(t *testing.T) {
	a, f := newTestApp(t)

	const file = `schema = 1

[[instance]]
recipe = "boxed"
owner = "ze0s"
source = "image"

[[instance]]
recipe = "boxed"
name = "second"
owner = "ze0s"

[instance.set]
port = "7475"

[[instance]]
recipe = "podman"
`

	writeDesired(t, f, desiredPath, file)

	out := mustRun(t, a, "apply", "--dry-run")
	assert.IsIncreasing(t, order(t, out, "podman\n", "ze0s/boxed 2.0.0\n"))

	out = mustRun(t, a, "apply")
	assert.IsIncreasing(t, order(t, out, "podman is installed\n", "ze0s/boxed 2.0.0 is installed\n"))
	assert.Contains(t, out, "ze0s/second 2.0.0 is installed\n")
	assert.Equal(t, file, readFile(t, f, desiredPath))

	assert.Contains(t, readFile(t, f, testBoxedUnit), "Image="+testBoxedImage+"\n")
	assert.Contains(t, readFile(t, f, testUnitDir+"/brrito-second.service"), "ExecStart=")

	// A file made from the machine says which instance runs from the image.
	require.NoError(t, f.Remove(desiredPath))
	mustRun(t, a, "apply")

	assert.ElementsMatch(t, []desired.Instance{
		{Recipe: "podman"},
		{Recipe: "boxed", Owner: "ze0s", Source: "image"},
		{Recipe: "boxed", Name: "second", Owner: "ze0s", Set: map[string]string{"port": "7475"}},
	}, readDesired(t, f))

	// An entry cannot move an instance to the other source.
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"podman\"\n\n[[instance]]\nrecipe = \"boxed\"\nowner = \"ze0s\"\nsource = \"prebuilt\"\n\n[[instance]]\nrecipe = \"boxed\"\nname = \"second\"\nowner = \"ze0s\"\n\n[instance.set]\nport = \"7475\"\n")

	_, err := run(t, a, "apply")
	require.ErrorContains(t, err, "instance ze0s/boxed runs from the recipe's image source, and brrito moves no instance to another")
}

// The order of an apply goes by what an instance runs from, which its entry
// need not say: an app in a container comes after Podman and leaves before
// it.
func TestApply_Source_Order(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "podman")
	mustRun(t, a, "install", "boxed", "--owner", "ze0s", "--source", "image")

	// The entry names no source, and stands ahead of Podman.
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"boxed\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"podman\"\n")

	out := mustRun(t, a, "apply")
	assert.IsIncreasing(t, order(t, out, "podman is up to date\n", "ze0s/boxed 2.0.0 is up to date\n"))

	// A file that drops both removes the app first.
	writeDesired(t, f, desiredPath, "schema = 1\n")

	out = mustRun(t, a, "apply", "--dry-run")
	assert.IsIncreasing(t, order(t, out, "remove ze0s/boxed\n", "remove podman\n"))

	mustRun(t, a, "apply")
	assert.Empty(t, listed(t, a))
}
