package host

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// envPodmanConformance turns on the suite's run against the machine's own
// Podman and systemd, as root. It pulls an image, and starts and stops
// containers under units named brrito-conformance*.
const envPodmanConformance = "BRRITO_TEST_PODMAN"

const (
	// testImage is a small image of brrito's own makers, pinned as a lock
	// pins one: with the tag for people and the digest for Podman.
	testRepository = "ghcr.io/autobrr/autobrr"
	testDigest     = "sha256:31e3bddf14c9e9ade98610b3f105626dbc67e99b9574e03f3c3866dac01f5fb4"
	testImage      = testRepository + ":v1.92.0@" + testDigest
	// noImage is a digest no registry has.
	noImage = testRepository + "@sha256:0000000000000000000000000000000000000000000000000000000000000000"

	quadletDir = "/etc/containers/systemd"
)

// podmanMachine is the part of a host that runs containers: Podman's
// storage, and systemd with Quadlet as its generator.
//
//nolint:interfacebloat // It is what a container's unit needs of both hosts.
type podmanMachine interface {
	ImageExists(ctx context.Context, reference string) (bool, error)
	PullImage(ctx context.Context, reference string) error
	QuadletRefusal(ctx context.Context, name string) (string, error)

	UnitState(ctx context.Context, name string) (UnitState, error)
	ReloadUnits(ctx context.Context) error
	EnableUnit(ctx context.Context, name string) error
	DisableUnit(ctx context.Context, name string) error
	StartUnit(ctx context.Context, name string) error
	StopUnit(ctx context.Context, name string) error
	RestartUnit(ctx context.Context, name string) error
	ResetFailedUnit(ctx context.Context, name string) error

	MkdirAll(name string, perm fs.FileMode) error
	WriteFile(name string, data []byte, perm fs.FileMode) error
	Remove(name string) error
}

var (
	_ podmanMachine = (*Local)(nil)
	_ podmanMachine = (*Fake)(nil)
)

// conformPodman runs fn against a Fake that has Podman and a registry with
// the test's image, and against Local when asked to.
func conformPodman(t *testing.T, fn func(t *testing.T, h podmanMachine)) {
	t.Helper()

	t.Run("fake", func(t *testing.T) {
		f := NewFake()
		f.PutPackage(fakePodmanPackage, false)
		f.OfferImage(testImage)

		fn(t, f)
	})

	t.Run("local", func(t *testing.T) {
		if os.Getenv(envPodmanConformance) != "1" {
			t.Skipf("set %s=1 to pull an image and run containers on this machine", envPodmanConformance)
		}

		l := NewLocal()

		// The suite starts from a storage without the image.
		_, _ = l.Run(t.Context(), Command{Name: l.podman, Args: []string{"rmi", "--force", testImage}})

		fn(t, l)
	})
}

// quadlet is a container's file as brrito writes one, cut down to what the
// suite needs. A container on the host's network needs no firewall tool.
func quadlet(name, image string, install bool) []byte {
	text := "[Container]\nImage=" + image + "\nContainerName=" + name + "\nNetwork=host\n"

	if install {
		text += "\n[Install]\nWantedBy=multi-user.target\n"
	}

	return []byte(text)
}

func TestConformance_Podman_Image(t *testing.T) {
	conformPodman(t, func(t *testing.T, h podmanMachine) {
		ctx := t.Context()

		exists, err := h.ImageExists(ctx, testImage)
		require.NoError(t, err)
		assert.False(t, exists)

		// A pull of what no registry has fails and leaves nothing.
		require.Error(t, h.PullImage(ctx, noImage))

		exists, err = h.ImageExists(ctx, noImage)
		require.NoError(t, err)
		assert.False(t, exists)

		require.NoError(t, h.PullImage(ctx, testImage))

		exists, err = h.ImageExists(ctx, testImage)
		require.NoError(t, err)
		assert.True(t, exists)

		// Podman goes by the digest, and the tag beside it is for people.
		exists, err = h.ImageExists(ctx, testRepository+"@"+testDigest)
		require.NoError(t, err)
		assert.True(t, exists)

		exists, err = h.ImageExists(ctx, testRepository+":some-other-tag@"+testDigest)
		require.NoError(t, err)
		assert.True(t, exists)

		// A pull of what is there is no error.
		require.NoError(t, h.PullImage(ctx, testImage))
	})
}

func TestConformance_Podman_Quadlet(t *testing.T) {
	conformPodman(t, func(t *testing.T, h podmanMachine) {
		const (
			unit    = "brrito-conformance.service"
			file    = quadletDir + "/brrito-conformance.container"
			manual  = "brrito-conformance-manual.service"
			byHand  = quadletDir + "/brrito-conformance-manual.container"
			refused = "brrito-conformance-refused.service"
			noGood  = quadletDir + "/brrito-conformance-refused.container"
			absent  = "brrito-conformance-absent.service"
			nowhere = quadletDir + "/brrito-conformance-absent.container"
		)

		ctx := t.Context()

		t.Cleanup(func() {
			// The test's context is done by now.
			ctx := context.WithoutCancel(ctx)

			for _, name := range []string{unit, manual, refused, absent} {
				_ = h.StopUnit(ctx, name)
				_ = h.ResetFailedUnit(ctx, name)
			}

			for _, name := range []string{file, byHand, noGood, nowhere} {
				_ = h.Remove(name)
			}

			_ = h.ReloadUnits(ctx)
		})

		require.NoError(t, h.PullImage(ctx, testImage))
		require.NoError(t, h.MkdirAll(quadletDir, 0o755))

		state := func(name string) UnitState {
			t.Helper()

			s, err := h.UnitState(ctx, name)
			require.NoError(t, err)

			return s
		}

		// Quadlet runs when systemd reloads. Until then a new file is no
		// unit, where a new unit file is one at once.
		require.NoError(t, h.WriteFile(file, quadlet("brrito-conformance", testImage, true), 0o644))
		assert.Equal(t, UnitState{Active: UnitInactive}, state(unit))
		require.Error(t, h.StartUnit(ctx, unit))

		require.NoError(t, h.ReloadUnits(ctx))
		assert.Equal(t, UnitState{Exists: true, Enabled: true, Active: UnitInactive}, state(unit))

		refusal, err := h.QuadletRefusal(ctx, filepath.Base(file))
		require.NoError(t, err)
		assert.Empty(t, refusal)

		// The file's [Install] section is what starts the unit at boot.
		// systemctl links no generated unit, and has no link to take away.
		require.Error(t, h.EnableUnit(ctx, unit))
		require.NoError(t, h.DisableUnit(ctx, unit))
		assert.True(t, state(unit).Enabled)

		require.NoError(t, h.StartUnit(ctx, unit))

		first := state(unit)
		assert.Equal(t, UnitActive, first.Active)
		assert.NotEmpty(t, first.InvocationID)

		// A change to the file shows before the reload that acts on it.
		changed := append(quadlet("brrito-conformance", testImage, true), "# changed\n"...)
		require.NoError(t, h.WriteFile(file, changed, 0o644))
		assert.True(t, state(unit).NeedsReload)

		require.NoError(t, h.ReloadUnits(ctx))

		reloaded := state(unit)
		assert.False(t, reloaded.NeedsReload)
		assert.Equal(t, first.InvocationID, reloaded.InvocationID, "a reload restarted the container")

		require.NoError(t, h.RestartUnit(ctx, unit))

		restarted := state(unit)
		assert.Equal(t, UnitActive, restarted.Active)
		assert.NotEqual(t, first.InvocationID, restarted.InvocationID)

		// A file without [Install] is a unit that nothing starts at boot.
		require.NoError(t, h.WriteFile(byHand, quadlet("brrito-conformance-manual", testImage, false), 0o644))
		// A file Quadlet cannot read is no unit, and the reload says nothing
		// of it. The units of the files beside it are made all the same.
		require.NoError(t, h.WriteFile(noGood, []byte("[Container]\nContainerName=brrito-conformance-refused\n"), 0o644))
		require.NoError(t, h.ReloadUnits(ctx))

		assert.Equal(t, UnitState{Exists: true, Active: UnitInactive}, state(manual))
		assert.Equal(t, UnitState{Active: UnitInactive}, state(refused))
		assert.Equal(t, UnitActive, state(unit).Active)
		assert.True(t, state(unit).Exists)

		refusal, err = h.QuadletRefusal(ctx, filepath.Base(noGood))
		require.NoError(t, err)
		assert.Equal(t, "no Image or Rootfs key specified", refusal)

		refusal, err = h.QuadletRefusal(ctx, filepath.Base(file))
		require.NoError(t, err)
		assert.Empty(t, refusal)

		// Quadlet says nothing of a file that is not there.
		refusal, err = h.QuadletRefusal(ctx, "brrito-conformance-nothing.container")
		require.NoError(t, err)
		assert.Empty(t, refusal)

		require.NoError(t, h.Remove(noGood))

		// A start pulls an image the storage does not hold, and fails when
		// no registry has it.
		require.NoError(t, h.WriteFile(nowhere, quadlet("brrito-conformance-absent", noImage, false), 0o644))
		require.NoError(t, h.ReloadUnits(ctx))
		require.Error(t, h.StartUnit(ctx, absent))
		assert.Equal(t, UnitFailed, state(absent).Active)
		require.NoError(t, h.ResetFailedUnit(ctx, absent))
		require.NoError(t, h.Remove(nowhere))

		// The file is deleted under the container, which runs on. The reload
		// takes the unit away, and the container still runs and still stops.
		require.NoError(t, h.Remove(file))

		deleted := state(unit)
		assert.True(t, deleted.Exists)
		assert.True(t, deleted.NeedsReload)

		require.NoError(t, h.ReloadUnits(ctx))

		gone := state(unit)
		assert.False(t, gone.Exists)
		assert.False(t, gone.Enabled)
		assert.Equal(t, UnitActive, gone.Active)

		require.NoError(t, h.StopUnit(ctx, unit))

		// The container's own stop command went with the unit. systemd then
		// ends its processes itself, and at times counts what they exit
		// with as a failure.
		if _, fake := h.(*Fake); !fake && state(unit).Active == UnitFailed {
			require.NoError(t, h.ResetFailedUnit(ctx, unit))
		}

		assert.Equal(t, UnitState{Active: UnitInactive}, state(unit))
	})
}

// A machine without Podman has no storage to ask and no Quadlet, and every
// call says so.
func TestFake_NoPodman(t *testing.T) {
	f := NewFake()
	f.OfferImage(testImage)

	_, err := f.ImageExists(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)
	require.ErrorIs(t, f.PullImage(t.Context(), testImage), ErrNoPodman)

	_, err = f.QuadletRefusal(t.Context(), "brrito-autobrr.container")
	require.ErrorIs(t, err, ErrNoPodman)

	// A Quadlet file is nothing to a systemd without the generator.
	require.NoError(t, f.MkdirAll(quadletDir, 0o755))
	require.NoError(t, f.WriteFile(quadletDir+"/brrito-autobrr.container", quadlet("brrito-autobrr", testImage, true), 0o644))
	require.NoError(t, f.ReloadUnits(t.Context()))

	state, err := f.UnitState(t.Context(), testUnit)
	require.NoError(t, err)
	assert.Equal(t, UnitState{Active: UnitInactive}, state)

	// The units Quadlet made go at the reload after Podman went.
	f.PutPackage(fakePodmanPackage, false)
	require.NoError(t, f.ReloadUnits(t.Context()))
	require.NoError(t, f.StartUnit(t.Context(), testUnit))

	f.RemovePackage(fakePodmanPackage)
	require.NoError(t, f.ReloadUnits(t.Context()))

	state, err = f.UnitState(t.Context(), testUnit)
	require.NoError(t, err)
	assert.Equal(t, UnitState{Active: UnitActive, InvocationID: state.InvocationID}, state)
}

func TestFake_Pulls(t *testing.T) {
	f := NewFake()
	f.PutPackage(fakePodmanPackage, false)
	f.OfferImage(testImage)

	down := errors.New("registry is down")
	f.FailPulls(down)
	require.ErrorIs(t, f.PullImage(t.Context(), testImage), down)

	exists, err := f.ImageExists(t.Context(), testImage)
	require.NoError(t, err)
	assert.False(t, exists)

	f.FailPulls(nil)
	require.NoError(t, f.PullImage(t.Context(), testImage))
	require.ErrorIs(t, f.PullImage(t.Context(), noImage), ErrImageNotFound)
	assert.Equal(t, []string{testImage}, f.Pulls())

	// An image another tool pulled is there without a pull.
	f.PutImage("localhost:5000/team/app:1.0@" + testDigest)

	exists, err = f.ImageExists(t.Context(), "localhost:5000/team/app@"+testDigest)
	require.NoError(t, err)
	assert.True(t, exists)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = f.ImageExists(ctx, testImage)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, f.PullImage(ctx, testImage), context.Canceled)

	_, err = f.QuadletRefusal(ctx, "brrito-autobrr.container")
	require.ErrorIs(t, err, context.Canceled)
}

// TestLocal_Podman pins the commands Local runs and what it makes of their
// exit status, with a podman and a generator of the test's own.
func TestLocal_Podman(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	status := filepath.Join(dir, "status")

	script := `#!/bin/sh
echo "$*" > ` + calls + `
[ -e ` + status + ` ] && { echo "Error: it broke" >&2; exit "$(cat ` + status + `)"; }
exit 0
`
	l := NewLocal()
	l.podman = filepath.Join(dir, "podman")
	l.quadlet = filepath.Join(dir, "generator")

	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(l.podman, []byte(script), 0o700))

	exits := func(code string) {
		t.Helper()

		if code == "" {
			require.NoError(t, os.RemoveAll(status))

			return
		}

		require.NoError(t, os.WriteFile(status, []byte(code), 0o600))
	}

	called := func() string {
		t.Helper()

		data, err := os.ReadFile(calls)
		require.NoError(t, err)

		return string(data)
	}

	exists, err := l.ImageExists(t.Context(), testImage)
	require.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, "image exists "+testImage+"\n", called())

	// Podman answers no with 1, and fails with 125.
	exits("1")

	exists, err = l.ImageExists(t.Context(), testImage)
	require.NoError(t, err)
	assert.False(t, exists)

	exits("125")

	_, err = l.ImageExists(t.Context(), testImage)
	require.ErrorContains(t, err, "could not look for image: "+testImage)
	require.ErrorContains(t, err, "it broke")

	err = l.PullImage(t.Context(), testImage)
	require.ErrorContains(t, err, "could not pull image: "+testImage)
	require.ErrorContains(t, err, "it broke")

	exits("")
	require.NoError(t, l.PullImage(t.Context(), testImage))
	assert.Equal(t, "pull --quiet "+testImage+"\n", called())

	// The generator is not there until the script below is written.
	_, err = l.QuadletRefusal(t.Context(), "brrito-autobrr.container")
	require.ErrorIs(t, err, ErrNoPodman)

	generator := `#!/bin/sh
echo "$*" > ` + calls + `
echo 'quadlet-generator[493]: Loading source unit file /etc/containers/systemd/brrito-autobrr.container' >&2
[ -e ` + status + ` ] || exit 0
echo 'quadlet-generator[493]: converting "brrito-autobrr.container": no Image or Rootfs key specified' >&2
exit "$(cat ` + status + `)"
`
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(l.quadlet, []byte(generator), 0o700))

	refusal, err := l.QuadletRefusal(t.Context(), "brrito-autobrr.container")
	require.NoError(t, err)
	assert.Empty(t, refusal)
	assert.Equal(t, "--dryrun\n", called())

	exits("1")

	refusal, err = l.QuadletRefusal(t.Context(), "brrito-autobrr.container")
	require.NoError(t, err)
	assert.Equal(t, "no Image or Rootfs key specified", refusal)

	// Another status is a generator that broke, and no word on the file.
	exits("2")

	_, err = l.QuadletRefusal(t.Context(), "brrito-autobrr.container")
	require.ErrorContains(t, err, "could not check container unit: brrito-autobrr.container")

	// No Podman is its own error, for a caller to say what to install.
	l.podman = filepath.Join(dir, "missing")

	_, err = l.ImageExists(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)
	require.ErrorIs(t, l.PullImage(t.Context(), testImage), ErrNoPodman)
}

// What the dry run of Quadlet printed on the three Podman brrito runs
// containers with. Some start every line with the program and its pid.
func TestQuadletRefusal(t *testing.T) {
	const (
		// Podman 5.4.2 on Debian 13.
		trixie = `quadlet-generator[493]: Loading source unit file /etc/containers/systemd/brrito-autobrr.container
quadlet-generator[493]: Loading source unit file /etc/containers/systemd/spike-bad.container
quadlet-generator[493]: Loading source unit file /etc/containers/systemd/spike-bad2.container
quadlet-generator[493]: converting "spike-bad.container": no Image or Rootfs key specified
converting "spike-bad2.container": unsupported key 'Bogus' in group 'Container' in /etc/containers/systemd/spike-bad2.container
`
		// Podman 4.9.3 on Ubuntu 24.04, which also misses a directory.
		noble = `quadlet-generator[574]: Error occurred resolving path "/usr/share/containers/systemd": lstat /usr/share/containers/systemd: no such file or directory
quadlet-generator[574]: Loading source unit file /etc/containers/systemd/spike-bad.container
quadlet-generator[574]: converting "spike-bad.container": no Image or Rootfs key specified
converting "spike-bad2.container": unsupported key 'Bogus' in group 'Container' in /etc/containers/systemd/spike-bad2.container
`
		// Podman 5.7.0 on Ubuntu 26.04.
		resolute = `quadlet-generator[499]: Loading source unit file /etc/containers/systemd/spike-bad.container
quadlet-generator[499]: converting "spike-bad.container": no Image or Rootfs key specified
quadlet-generator[499]: converting "spike-bad2.container": unsupported key 'Bogus' in group 'Container' in /etc/containers/systemd/spike-bad2.container
quadlet-generator[499]: processing encountered some errors
`
	)

	for name, output := range map[string]string{"debian_13": trixie, "ubuntu_24.04": noble, "ubuntu_26.04": resolute} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, "no Image or Rootfs key specified", quadletRefusal(output, "spike-bad.container"))
			assert.Equal(t,
				"unsupported key 'Bogus' in group 'Container' in /etc/containers/systemd/spike-bad2.container",
				quadletRefusal(output, "spike-bad2.container"))
			assert.Empty(t, quadletRefusal(output, "brrito-autobrr.container"))
			// A name that ends another's is not that file.
			assert.Empty(t, quadletRefusal(output, "bad.container"))
		})
	}
}
