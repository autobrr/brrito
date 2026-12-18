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
	ImageSize(ctx context.Context, reference string) (int64, error)
	ImageTags(ctx context.Context, reference string) ([]string, error)
	ImageInUse(ctx context.Context, reference string) (bool, error)
	RemoveImage(ctx context.Context, reference string) (bool, error)
	QuadletCheck(ctx context.Context, name string, content []byte) (string, error)
	QuadletErrors(ctx context.Context) ([]string, error)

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

// A remove is never by force: it takes an image no container was made of,
// and leaves one a unit's container runs.
func TestConformance_Podman_RemoveImage(t *testing.T) {
	conformPodman(t, func(t *testing.T, h podmanMachine) {
		const (
			unit = "brrito-conformance-held.service"
			file = quadletDir + "/brrito-conformance-held.container"
		)

		ctx := t.Context()

		t.Cleanup(func() {
			// The test's context is done by now.
			ctx := context.WithoutCancel(ctx)

			_ = h.StopUnit(ctx, unit)
			_ = h.ResetFailedUnit(ctx, unit)
			_ = h.Remove(file)
			_ = h.ReloadUnits(ctx)
		})

		// What the storage does not hold has no size, and its remove is no
		// error and removes nothing.
		_, err := h.ImageSize(ctx, testImage)
		require.Error(t, err)

		gone, err := h.RemoveImage(ctx, testImage)
		require.NoError(t, err)
		assert.False(t, gone)

		require.NoError(t, h.PullImage(ctx, testImage))

		size, err := h.ImageSize(ctx, testImage)
		require.NoError(t, err)
		assert.Positive(t, size)

		// A pull by digest tags nothing, and makes no container.
		tags, err := h.ImageTags(ctx, testImage)
		require.NoError(t, err)
		assert.Empty(t, tags)

		inUse, err := h.ImageInUse(ctx, testImage)
		require.NoError(t, err)
		assert.False(t, inUse)

		// The container of a unit that runs holds the image.
		require.NoError(t, h.MkdirAll(quadletDir, 0o755))
		require.NoError(t, h.WriteFile(file, quadlet("brrito-conformance-held", testImage, false), 0o644))
		require.NoError(t, h.ReloadUnits(ctx))
		require.NoError(t, h.StartUnit(ctx, unit))

		inUse, err = h.ImageInUse(ctx, testImage)
		require.NoError(t, err)
		assert.True(t, inUse)

		gone, err = h.RemoveImage(ctx, testImage)
		require.ErrorIs(t, err, ErrImageInUse)
		assert.False(t, gone)

		exists, err := h.ImageExists(ctx, testImage)
		require.NoError(t, err)
		assert.True(t, exists)

		// Quadlet's container goes with its unit, and the image is free.
		require.NoError(t, h.StopUnit(ctx, unit))

		// By the repository and the digest, as the ledger names an image.
		gone, err = h.RemoveImage(ctx, testRepository+"@"+testDigest)
		require.NoError(t, err)
		assert.True(t, gone)

		exists, err = h.ImageExists(ctx, testImage)
		require.NoError(t, err)
		assert.False(t, exists)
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

		refusals, err := h.QuadletErrors(ctx)
		require.NoError(t, err)
		assert.Empty(t, refusals)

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
		// A file that names no image is no unit, and the reload says nothing
		// of it. The units of the files beside it are made all the same.
		require.NoError(t, h.WriteFile(noGood, []byte("[Container]\nContainerName=brrito-conformance-refused\n"), 0o644))
		require.NoError(t, h.ReloadUnits(ctx))

		assert.Equal(t, UnitState{Exists: true, Active: UnitInactive}, state(manual))
		assert.Equal(t, UnitState{Active: UnitInactive}, state(refused))
		assert.Equal(t, UnitActive, state(unit).Active)
		assert.True(t, state(unit).Exists)

		refusals, err = h.QuadletErrors(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{`converting "brrito-conformance-refused.container": no Image or Rootfs key specified`}, refusals)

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

// Quadlet reads a file before it goes into its directory, where one it
// cannot read would cost the machine every container's unit.
func TestConformance_Podman_QuadletCheck(t *testing.T) {
	conformPodman(t, func(t *testing.T, h podmanMachine) {
		const name = "brrito-conformance-check.container"

		for _, tc := range []struct {
			name    string
			content string
			refusal string
		}{
			{name: "good", content: string(quadlet("brrito-conformance-check", testImage, true))},
			{name: "spaces_around_the_equals_sign", content: "[Container]\nImage = " + testImage + "\n"},
			{name: "comments", content: "# [Install]\n[Container]\n# Image=\nImage=" + testImage + "\n"},
			{name: "no_image", content: "[Container]\nContainerName=x\n", refusal: "no Image or Rootfs key specified"},
			{name: "image_in_another_section", content: "[Service]\nImage=" + testImage + "\n", refusal: "no Image or Rootfs key specified"},
			{name: "empty", content: "", refusal: "no Image or Rootfs key specified"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				refusal, err := h.QuadletCheck(t.Context(), name, []byte(tc.content))
				require.NoError(t, err)
				assert.Equal(t, tc.refusal, refusal)
			})
		}

		// Podman 4.9 does not say why it cannot read a file, and the others
		// each say it in their own words.
		for _, tc := range []struct {
			name    string
			content string
		}{
			{name: "a_line_that_is_no_key", content: "[Container]\nImage=" + testImage + "\nnot a key\n"},
			{name: "a_key_before_any_section", content: "Image=" + testImage + "\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				refusal, err := h.QuadletCheck(t.Context(), name, []byte(tc.content))
				require.NoError(t, err)
				assert.NotEmpty(t, refusal)
			})
		}

		// The check leaves Quadlet's own directory alone.
		refusals, err := h.QuadletErrors(t.Context())
		require.NoError(t, err)
		assert.Empty(t, refusals)

		state, err := h.UnitState(t.Context(), "brrito-conformance-check.service")
		require.NoError(t, err)
		assert.False(t, state.Exists)
	})
}

// systemd allows a unit five starts in ten seconds, the ones a person asks
// for included, and a reset gives it five more.
func TestConformance_Podman_StartLimit(t *testing.T) {
	conformPodman(t, func(t *testing.T, h podmanMachine) {
		const (
			unit = "brrito-conformance-limit.service"
			dir  = "/etc/systemd/system"
			file = dir + "/" + unit
		)

		ctx := t.Context()

		t.Cleanup(func() {
			ctx := context.WithoutCancel(ctx)

			_ = h.StopUnit(ctx, unit)
			_ = h.ResetFailedUnit(ctx, unit)
			_ = h.Remove(file)
			_ = h.ReloadUnits(ctx)
		})

		// A unit of a plain program starts fast enough for six starts in
		// ten seconds, which a container's does not on every machine.
		require.NoError(t, h.MkdirAll(dir, 0o755))
		require.NoError(t, h.WriteFile(file, []byte("[Service]\nExecStart=/bin/sleep infinity\n"), 0o644))
		require.NoError(t, h.ReloadUnits(ctx))

		for range 5 {
			require.NoError(t, h.RestartUnit(ctx, unit))
		}

		require.Error(t, h.RestartUnit(ctx, unit))

		state, err := h.UnitState(ctx, unit)
		require.NoError(t, err)
		assert.Equal(t, UnitFailed, state.Active)

		require.NoError(t, h.ResetFailedUnit(ctx, unit))

		for range 5 {
			require.NoError(t, h.RestartUnit(ctx, unit))
		}

		// A reset leaves a unit that runs as it is.
		running, err := h.UnitState(ctx, unit)
		require.NoError(t, err)
		require.NoError(t, h.ResetFailedUnit(ctx, unit))

		after, err := h.UnitState(ctx, unit)
		require.NoError(t, err)
		assert.Equal(t, running, after)

		require.NoError(t, h.RestartUnit(ctx, unit))

		// The count goes with a unit that stops and that nothing wants.
		for range 4 {
			require.NoError(t, h.RestartUnit(ctx, unit))
		}

		require.NoError(t, h.StopUnit(ctx, unit))
		require.Error(t, h.ResetFailedUnit(ctx, unit))

		for range 5 {
			require.NoError(t, h.RestartUnit(ctx, unit))
		}
	})
}

// The fake's Quadlet is Podman 5's: one file it cannot read costs every
// container its unit at the next reload, and the dry run names the file.
func TestFake_QuadletUnread(t *testing.T) {
	f := NewFake()
	f.PutPackage(fakePodmanPackage, false)
	f.OfferImage(testImage)

	const (
		good   = quadletDir + "/brrito-autobrr.container"
		broken = quadletDir + "/broken.container"
		link   = quadletDir + "/linked.container"
	)

	require.NoError(t, f.MkdirAll(quadletDir, 0o755))
	require.NoError(t, f.WriteFile(good, quadlet("brrito-autobrr", testImage, true), 0o644))
	require.NoError(t, f.Symlink(good, link))
	require.NoError(t, f.ReloadUnits(t.Context()))
	require.NoError(t, f.StartUnit(t.Context(), testUnit))

	// A link to a file counts as that file.
	state, err := f.UnitState(t.Context(), "linked.service")
	require.NoError(t, err)
	assert.True(t, state.Exists)

	for name, tc := range map[string]struct {
		put    func() error
		reason string
	}{
		"a_line_that_is_no_key": {
			put:    func() error { return f.WriteFile(broken, []byte("[Container]\nnot a key\n"), 0o644) },
			reason: "file contains line 2: “not a key” which is not a key-value pair, group, or comment",
		},
		"a_key_before_any_section": {
			put:    func() error { return f.WriteFile(broken, []byte("Image=x\n"), 0o644) },
			reason: "key file does not start with a group",
		},
		// Podman 5 reads the line as a comment, and Podman 4.9 does not.
		"a_comment_with_a_semicolon": {
			put:    func() error { return f.WriteFile(broken, []byte("[Container]\nImage=x\n; a comment\n"), 0o644) },
			reason: "file contains line 3: “; a comment” which is not a key-value pair, group, or comment",
		},
		"a_directory": {
			put:    func() error { return f.MkdirAll(broken, 0o755) },
			reason: "is a directory",
		},
		"a_link_to_nothing": {
			put:    func() error { return f.Symlink(quadletDir+"/nothing", broken) },
			reason: "no such file or directory",
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, tc.put())
			require.NoError(t, f.ReloadUnits(t.Context()))

			refusals, err := f.QuadletErrors(t.Context())
			require.NoError(t, err)
			assert.Equal(t, []string{`error loading "` + broken + `", ` + tc.reason}, refusals)

			// The container runs on, and its unit is gone.
			state, err := f.UnitState(t.Context(), testUnit)
			require.NoError(t, err)
			assert.False(t, state.Exists)
			assert.Equal(t, UnitActive, state.Active)

			require.NoError(t, f.RemoveAll(broken))
			require.NoError(t, f.ReloadUnits(t.Context()))

			state, err = f.UnitState(t.Context(), testUnit)
			require.NoError(t, err)
			assert.True(t, state.Exists)
		})
	}
}

// A machine without Podman has no storage to ask and no Quadlet, and every
// call says so.
func TestFake_NoPodman(t *testing.T) {
	f := NewFake()
	f.OfferImage(testImage)

	_, err := f.ImageExists(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)
	require.ErrorIs(t, f.PullImage(t.Context(), testImage), ErrNoPodman)

	_, err = f.QuadletCheck(t.Context(), "brrito-autobrr.container", quadlet("brrito-autobrr", testImage, true))
	require.ErrorIs(t, err, ErrNoPodman)

	_, err = f.QuadletErrors(t.Context())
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

	_, err = f.ImageSize(ctx, testImage)
	require.ErrorIs(t, err, context.Canceled)

	_, err = f.RemoveImage(ctx, testImage)
	require.ErrorIs(t, err, context.Canceled)

	_, err = f.QuadletCheck(ctx, "brrito-autobrr.container", nil)
	require.ErrorIs(t, err, context.Canceled)

	_, err = f.QuadletErrors(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

// What a test sets up for a remove: a container someone made of the image,
// a second name for it, and a size.
func TestFake_RemoveImage(t *testing.T) {
	const (
		byDigest = testRepository + "@" + testDigest
		other    = "localhost:5000/team/app@" + testDigest
	)

	f := NewFake()
	f.PutPackage(fakePodmanPackage, false)
	f.PutImage(testImage)
	f.PutImage(other)

	size, err := f.ImageSize(t.Context(), testImage)
	require.NoError(t, err)
	assert.Equal(t, int64(fakeImageSize), size)

	f.SetImageSize(byDigest, 42)

	size, err = f.ImageSize(t.Context(), testImage)
	require.NoError(t, err)
	assert.Equal(t, int64(42), size)

	tags, err := f.ImageTags(t.Context(), testImage)
	require.NoError(t, err)
	assert.Empty(t, tags)

	inUse, err := f.ImageInUse(t.Context(), testImage)
	require.NoError(t, err)
	assert.False(t, inUse)

	// A container someone made holds the image, whether it runs or not.
	f.HoldImage(testImage)

	inUse, err = f.ImageInUse(t.Context(), byDigest)
	require.NoError(t, err)
	assert.True(t, inUse)

	_, err = f.RemoveImage(t.Context(), byDigest)
	require.ErrorIs(t, err, ErrImageInUse)
	assert.Equal(t, []string{byDigest, other}, f.Images())
	assert.Empty(t, f.Removals())

	// An image with a second name loses the one it is removed by, and the
	// image itself stays under the other.
	f.TagImage(other)

	tags, err = f.ImageTags(t.Context(), other)
	require.NoError(t, err)
	assert.Equal(t, []string{fakeTag}, tags)

	gone, err := f.RemoveImage(t.Context(), other)
	require.NoError(t, err)
	assert.False(t, gone)
	assert.Equal(t, []string{byDigest}, f.Images())
	assert.Equal(t, []string{other}, f.Removals())

	// Without Podman there is nothing to ask.
	f.RemovePackage(fakePodmanPackage)

	_, err = f.ImageSize(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)

	_, err = f.ImageTags(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)

	_, err = f.ImageInUse(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)

	_, err = f.RemoveImage(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)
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

	// A size is the one number Podman prints.
	_, err = l.ImageSize(t.Context(), testImage)
	require.ErrorContains(t, err, "could not read size of image: "+testImage+": podman answered ''")
	assert.Equal(t, "image inspect --format {{.Size}} "+testImage+"\n", called())

	// A remove that says nothing of deleted layers took a name alone.
	gone, err := l.RemoveImage(t.Context(), testImage)
	require.NoError(t, err)
	assert.False(t, gone)
	assert.Equal(t, "image rm "+testImage+"\n", called())

	// Podman answers 1 for an image it does not have, 2 for one a container
	// uses, and fails with 125.
	exits("1")

	gone, err = l.RemoveImage(t.Context(), testImage)
	require.NoError(t, err)
	assert.False(t, gone)

	exits("2")

	_, err = l.RemoveImage(t.Context(), testImage)
	require.ErrorIs(t, err, ErrImageInUse)

	exits("125")

	_, err = l.RemoveImage(t.Context(), testImage)
	require.NotErrorIs(t, err, ErrImageInUse)
	require.ErrorContains(t, err, "could not remove image: "+testImage)
	require.ErrorContains(t, err, "it broke")

	_, err = l.ImageSize(t.Context(), testImage)
	require.ErrorContains(t, err, "could not read size of image: "+testImage)
	require.ErrorContains(t, err, "it broke")

	exits("")

	// The generator is not there until the script below is written.
	_, err = l.QuadletCheck(t.Context(), "brrito-autobrr.container", nil)
	require.ErrorIs(t, err, ErrNoPodman)

	_, err = l.QuadletErrors(t.Context())
	require.ErrorIs(t, err, ErrNoPodman)

	// It answers as Quadlet does: the units it would make on stdout, under
	// a line with each one's name, and what it refuses on stderr.
	generator := `#!/bin/sh
echo "$* ${QUADLET_UNIT_DIRS:+dir}" > ` + calls + `
dir=${QUADLET_UNIT_DIRS:-/etc/containers/systemd}
[ -e ` + status + ` ] || { echo '---brrito-autobrr.service---'; echo '[Service]'; exit 0; }
case "$(cat ` + status + `)" in
1) echo 'quadlet-generator[493]: converting "brrito-autobrr.container": no Image or Rootfs key specified' >&2; exit 1;;
3) echo "quadlet-generator[493]: error loading \"$dir/brrito-autobrr.container\", key file does not start with a group" >&2; exit 1;;
4) echo "quadlet-generator[574]: No files parsed from [$dir]" >&2; exit 0;;
5) echo '---brrito-autobrr-other.service---'; exit 0;;
*) exit "$(cat ` + status + `)";;
esac
`
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(l.quadlet, []byte(generator), 0o700))

	check := func() string {
		t.Helper()

		refusal, err := l.QuadletCheck(t.Context(), "brrito-autobrr.container", []byte("[Container]\n"))
		require.NoError(t, err)

		return refusal
	}

	// The check reads a directory of its own, and leaves nothing of it.
	assert.Empty(t, check())
	assert.Equal(t, "--dryrun dir\n", called())

	left, err := filepath.Glob(filepath.Join(os.TempDir(), "brrito-quadlet-*"))
	require.NoError(t, err)
	assert.Empty(t, left)

	refusals, err := l.QuadletErrors(t.Context())
	require.NoError(t, err)
	assert.Empty(t, refusals)
	assert.Equal(t, "--dryrun \n", called())

	exits("1")
	assert.Equal(t, "no Image or Rootfs key specified", check())

	refusals, err = l.QuadletErrors(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{`converting "brrito-autobrr.container": no Image or Rootfs key specified`}, refusals)

	exits("3")
	assert.Equal(t, "key file does not start with a group", check())

	refusals, err = l.QuadletErrors(t.Context())
	require.NoError(t, err)
	assert.Equal(t,
		[]string{`error loading "/etc/containers/systemd/brrito-autobrr.container", key file does not start with a group`},
		refusals)

	// Podman 4.9 makes no unit of a file it cannot read and names no file.
	exits("4")
	assert.Equal(t, quadletSilent, check())

	// A unit of another name is not the file's.
	exits("5")
	assert.Equal(t, quadletSilent, check())

	// Another status is a generator that broke, and no word on the file.
	exits("2")

	_, err = l.QuadletCheck(t.Context(), "brrito-autobrr.container", nil)
	require.ErrorContains(t, err, "could not check container unit: brrito-autobrr.container")

	_, err = l.QuadletErrors(t.Context())
	require.ErrorContains(t, err, "could not check container units")

	// A check that ctx ended says so.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = l.QuadletCheck(ctx, "brrito-autobrr.container", nil)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, l.PullImage(ctx, testImage), context.Canceled)

	// No Podman is its own error, for a caller to say what to install.
	l.podman = filepath.Join(dir, "missing")

	_, err = l.ImageExists(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)
	require.ErrorIs(t, l.PullImage(t.Context(), testImage), ErrNoPodman)

	_, err = l.ImageSize(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)

	_, err = l.RemoveImage(t.Context(), testImage)
	require.ErrorIs(t, err, ErrNoPodman)
}

// What podman image rm and inspect print, as Podman 5.4 printed them.
func TestLocal_Podman_Output(t *testing.T) {
	dir := t.TempDir()

	script := `#!/bin/sh
case "$2" in
rm) echo 'Untagged: ghcr.io/autobrr/autobrr@sha256:31e3'; [ -e ` + dir + `/named ] || echo 'Deleted: 164b5c6a230f';;
inspect) case "$4" in
  '{{.Size}}') echo 8712287;;
  '{{.Id}}') echo 164b5c6a230f;;
  *) [ -e ` + dir + `/named ] && echo '["docker.io/library/busybox:latest"]' || echo '[]';;
  esac;;
--all) echo 9f2a; [ -e ` + dir + `/held ] && echo 164b5c6a230f;;
esac
exit 0
`
	l := NewLocal()
	l.podman = filepath.Join(dir, "podman")

	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(l.podman, []byte(script), 0o700))

	size, err := l.ImageSize(t.Context(), testImage)
	require.NoError(t, err)
	assert.Equal(t, int64(8712287), size)

	tags, err := l.ImageTags(t.Context(), testImage)
	require.NoError(t, err)
	assert.Empty(t, tags)

	inUse, err := l.ImageInUse(t.Context(), testImage)
	require.NoError(t, err)
	assert.False(t, inUse)

	gone, err := l.RemoveImage(t.Context(), testImage)
	require.NoError(t, err)
	assert.True(t, gone)

	// An image with another name is untagged and not deleted.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "named"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "held"), nil, 0o600))

	tags, err = l.ImageTags(t.Context(), testImage)
	require.NoError(t, err)
	assert.Equal(t, []string{"docker.io/library/busybox:latest"}, tags)

	inUse, err = l.ImageInUse(t.Context(), testImage)
	require.NoError(t, err)
	assert.True(t, inUse)

	gone, err = l.RemoveImage(t.Context(), testImage)
	require.NoError(t, err)
	assert.False(t, gone)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = l.ImageSize(ctx, testImage)
	require.ErrorIs(t, err, context.Canceled)

	_, err = l.ImageTags(ctx, testImage)
	require.ErrorIs(t, err, context.Canceled)

	_, err = l.ImageInUse(ctx, testImage)
	require.ErrorIs(t, err, context.Canceled)

	_, err = l.RemoveImage(ctx, testImage)
	require.ErrorIs(t, err, context.Canceled)
}

// What the dry run of Quadlet printed on the three Podman brrito runs
// containers with. Some start every line with the program and its pid.
func TestQuadletErrors(t *testing.T) {
	const (
		unnamed = `converting "spike-bad.container": no Image or Rootfs key specified`
		badKey  = `converting "spike-bad2.container": unsupported key 'Bogus' in group 'Container' in /etc/containers/systemd/spike-bad2.container`
	)

	for name, tc := range map[string]struct {
		output string
		want   []string
	}{
		// Podman 5.4.2.
		"debian_13": {
			output: `quadlet-generator[493]: Loading source unit file /etc/containers/systemd/brrito-autobrr.container
quadlet-generator[493]: Loading source unit file /etc/containers/systemd/spike-bad.container
quadlet-generator[493]: Loading source unit file /etc/containers/systemd/spike-bad2.container
quadlet-generator[493]: converting "spike-bad.container": no Image or Rootfs key specified
converting "spike-bad2.container": unsupported key 'Bogus' in group 'Container' in /etc/containers/systemd/spike-bad2.container
`,
			want: []string{unnamed, badKey},
		},
		// Podman 4.9.3, which also misses a directory.
		"ubuntu_24.04": {
			output: `quadlet-generator[574]: Error occurred resolving path "/usr/share/containers/systemd": lstat /usr/share/containers/systemd: no such file or directory
quadlet-generator[574]: Loading source unit file /etc/containers/systemd/spike-bad.container
quadlet-generator[574]: converting "spike-bad.container": no Image or Rootfs key specified
converting "spike-bad2.container": unsupported key 'Bogus' in group 'Container' in /etc/containers/systemd/spike-bad2.container
`,
			want: []string{unnamed, badKey},
		},
		// Podman 5.7.0.
		"ubuntu_26.04": {
			output: `quadlet-generator[499]: Loading source unit file /etc/containers/systemd/spike-bad.container
quadlet-generator[499]: converting "spike-bad.container": no Image or Rootfs key specified
quadlet-generator[499]: converting "spike-bad2.container": unsupported key 'Bogus' in group 'Container' in /etc/containers/systemd/spike-bad2.container
quadlet-generator[499]: processing encountered some errors
`,
			want: []string{unnamed, badKey},
		},
		// Podman 5 on a file it cannot read, where it makes no unit at all.
		"unread": {
			output: `quadlet-generator[2311]: Loading source unit file /etc/containers/systemd/broken.container
quadlet-generator[2311]: error loading "/etc/containers/systemd/broken.container", key file does not start with a group
quadlet-generator[2311]: No files parsed from [/etc/containers/systemd]
`,
			want: []string{`error loading "/etc/containers/systemd/broken.container", key file does not start with a group`},
		},
		// Podman 4.9 on the same file.
		"unread_and_unsaid": {
			output: `quadlet-generator[574]: No files parsed from [/etc/containers/systemd]
`,
		},
		"nothing": {},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, quadletErrors(tc.output))
		})
	}
}
