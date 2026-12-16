package resource

import (
	"context"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// envPodman turns on the run of these tests against the machine's own
// Podman and systemd, as root. They pull an image, and start and stop
// containers under units named brrito-resource*.
const envPodman = "BRRITO_TEST_PODMAN"

const (
	testImage      = "ghcr.io/autobrr/autobrr:v1.92.0"
	testVersion    = "1.92.0"
	testRepository = "ghcr.io/autobrr/autobrr"
	testDigest     = "sha256:31e3bddf14c9e9ade98610b3f105626dbc67e99b9574e03f3c3866dac01f5fb4"
	testPinned     = testRepository + "@" + testDigest

	testContainer     = "brrito-resource.service"
	testContainerPath = "/etc/containers/systemd/brrito-resource.container"

	// The container has no network, so it takes no port of the machine's.
	testQuadletV1 = "[Container]\nImage=" + testImage + "@" + testDigest + "\nContainerName=brrito-resource\nNetwork=none\n" +
		"\n[Install]\nWantedBy=multi-user.target\n"
	testQuadletV2 = "[Container]\nImage=" + testImage + "@" + testDigest + "\nContainerName=brrito-resource\nNetwork=none\n" +
		"Environment=AUTOBRR__LOG_LEVEL=DEBUG\n\n[Install]\nWantedBy=multi-user.target\n"
	// Quadlet makes no unit of a file that names no image.
	testQuadletRefused = "[Container]\nContainerName=brrito-resource\n"
	// And cannot read one with a line that is no key.
	testQuadletUnread = "[Container]\nImage=" + testImage + "@" + testDigest + "\nnot a key\n"
)

var (
	_ resource = (*Image)(nil)
	_ images   = (*host.Local)(nil)
	_ quadlet  = (*host.Local)(nil)
)

// podmanHost is the part of a host the container resources use, with what a
// test needs to look at the machine and to make it drift.
type podmanHost interface {
	images
	quadlet
	quadletFiles
	systemd

	Lstat(name string) (host.FileInfo, error)
}

// forget takes the test's image out of a real machine's storage, where an
// earlier test left it.
func forget(t *testing.T, h podmanHost) {
	t.Helper()

	l, ok := h.(*host.Local)
	if !ok {
		return
	}

	_, err := l.Run(t.Context(), host.Command{Name: "podman", Args: []string{"rmi", "--force", testPinned}})
	if err != nil {
		t.Logf("podman rmi: %v", err)
	}
}

// onPodman runs fn on a fake machine that has Podman and a registry with the
// test's image, and on the real one when asked to. What holds on both is what
// the engine's tests on the fake can be trusted for.
func onPodman(t *testing.T, fn func(t *testing.T, h podmanHost)) {
	t.Helper()

	t.Run("fake", func(t *testing.T) {
		fn(t, newPodmanHost(t))
	})

	t.Run("local", func(t *testing.T) {
		if os.Getenv(envPodman) != "1" {
			t.Skipf("set %s=1 to pull an image and run containers on this machine", envPodman)
		}

		fn(t, host.NewLocal())
	})
}

func newPodmanHost(t *testing.T) *host.Fake {
	t.Helper()

	f := host.NewFake()
	f.PutPackage("podman", false)
	f.OfferImage(testPinned)

	return f
}

func containerState(t *testing.T, h podmanHost) host.UnitState {
	t.Helper()

	state, err := h.UnitState(t.Context(), testContainer)
	require.NoError(t, err)

	return state
}

func diff(t *testing.T, r resource) Change {
	t.Helper()

	change, err := r.Diff(t.Context())
	require.NoError(t, err)

	return change
}

func TestImage(t *testing.T) {
	onPodman(t, func(t *testing.T, h podmanHost) {
		i := NewImage(h, testVersion, testImage, testDigest)

		assert.Equal(t, KindImage, i.Kind())
		assert.Equal(t, testPinned, i.ID())
		assert.Equal(t, testImage+"@"+testDigest, i.Reference())

		attrs, err := i.Attrs()
		require.NoError(t, err)
		assert.JSONEq(t, `{"image":"`+testImage+`","version":"`+testVersion+`"}`, string(attrs))

		forget(t, h)

		assert.Equal(t, Change{Action: ActionCreate}, diff(t, i))
		require.NoError(t, i.Apply(t.Context()))
		assert.Equal(t, Change{Action: ActionNone}, diff(t, i))

		// The pull names the image as the unit's file does, so the start
		// finds what the pull fetched.
		if f, fake := h.(*host.Fake); fake {
			assert.Equal(t, []string{i.Reference()}, f.Pulls())
		}

		// State keeps enough to find the image again.
		loaded, err := LoadImage(h, i.ID(), attrs)
		require.NoError(t, err)
		assert.Equal(t, i.Reference(), loaded.Reference())
		assert.Equal(t, testVersion, loaded.Version)
		assert.Equal(t, Change{Action: ActionNone}, diff(t, loaded))

		// An image is shared, so a remove and an undo leave it, a purge too.
		assert.True(t, loaded.Stays(false))
		assert.True(t, loaded.Stays(true))

		snapshot, err := loaded.Snapshot(t.Context())
		require.NoError(t, err)

		require.NoError(t, loaded.Delete(t.Context(), true))
		require.NoError(t, loaded.Restore(t.Context(), snapshot))
		assert.Equal(t, Change{Action: ActionNone}, diff(t, i))
	})
}

func TestImage_Failures(t *testing.T) {
	f := newPodmanHost(t)

	// No registry has it.
	missing := NewImage(f, testVersion, testImage, "sha256:0000000000000000000000000000000000000000000000000000000000000000")
	err := missing.Apply(t.Context())
	require.ErrorIs(t, err, host.ErrImageNotFound)
	require.ErrorContains(t, err, "could not fetch image: "+testRepository+"@sha256:0000")

	// A registry with a port in its name has no tag there.
	local := NewImage(f, testVersion, "localhost:5000/autobrr", testDigest)
	assert.Equal(t, "localhost:5000/autobrr@"+testDigest, local.ID())
	assert.Equal(t, "localhost:5000/autobrr@"+testDigest, local.Reference())

	_, err = LoadImage(f, testPinned, []byte(`{"image":7}`))
	require.ErrorContains(t, err, "could not read image from state: "+testPinned)

	// A machine without Podman has no image, which a plan may be made of
	// before the run that installs Podman. The pull says what is missing.
	f.RemovePackage("podman")

	i := NewImage(f, testVersion, testImage, testDigest)

	assert.Equal(t, Change{Action: ActionCreate}, diff(t, i))
	require.ErrorIs(t, i.Apply(t.Context()), host.ErrNoPodman)
}

// The life of a container's unit, on the fake and on a real machine alike.
func TestQuadletUnit(t *testing.T) {
	onPodman(t, func(t *testing.T, h podmanHost) {
		ctx := t.Context()

		v1 := NewQuadletUnit(h, h, h, testContainer, []byte(testQuadletV1))
		v2 := NewQuadletUnit(h, h, h, testContainer, []byte(testQuadletV2))

		t.Cleanup(func() {
			// The test's context is done by now.
			_ = v1.Delete(context.WithoutCancel(ctx), true)
		})

		require.NoError(t, NewImage(h, testVersion, testImage, testDigest).Apply(ctx))

		assert.Equal(t, KindUnit, v1.Kind())
		assert.Equal(t, testContainer, v1.ID())
		assert.Equal(t, testContainerPath, v1.Path())

		before, err := v1.Snapshot(ctx)
		require.NoError(t, err)
		assert.JSONEq(t, `{"exists":false}`, string(before))

		assert.Equal(t, Change{Action: ActionCreate}, diff(t, v1))
		require.NoError(t, v1.Apply(ctx))

		data, err := h.ReadFile(testContainerPath)
		require.NoError(t, err)
		assert.Equal(t, testQuadletV1, string(data))

		// The unit starts at boot by its file's [Install] section, with no
		// enable.
		first := containerState(t, h)
		assert.Equal(t, host.UnitState{Exists: true, Enabled: true, Active: host.UnitActive, InvocationID: first.InvocationID}, first)
		assert.NotEmpty(t, first.InvocationID)
		assert.Equal(t, Change{Action: ActionNone}, diff(t, v1))

		// A second apply leaves the container alone.
		require.NoError(t, v1.Apply(ctx))
		assert.Equal(t, first.InvocationID, containerState(t, h).InvocationID)

		// A new definition restarts the container on it.
		change := diff(t, v2)
		assert.Equal(t, ActionUpdate, change.Action)
		require.Len(t, change.Differences, 1)
		assert.Equal(t, "sha256", change.Differences[0].Field)

		running, err := v2.Snapshot(ctx)
		require.NoError(t, err)

		require.NoError(t, v2.Apply(ctx))

		second := containerState(t, h)
		assert.Equal(t, host.UnitActive, second.Active)
		assert.NotEqual(t, first.InvocationID, second.InvocationID)
		assert.Equal(t, Change{Action: ActionNone}, diff(t, v2))

		// A container that was stopped is started, with no restart of one
		// that runs. A container that ends with an error when it is told to
		// stop leaves its unit failed, and the start is the same from there.
		require.NoError(t, h.StopUnit(ctx, testContainer))

		stopped := containerState(t, h).Active
		assert.Contains(t, []string{host.UnitInactive, host.UnitFailed}, stopped)
		assert.Equal(t, update([]Difference{{Field: "active", Have: stopped, Want: host.UnitActive}}), diff(t, v2))
		require.NoError(t, v2.Apply(ctx))
		assert.Equal(t, host.UnitActive, containerState(t, h).Active)

		// A brrito that was killed between the write and the reload left
		// the file right and systemd on the older one.
		require.NoError(t, h.WriteFile(testContainerPath, []byte(testQuadletV1), unitMode))
		assert.Equal(t, update([]Difference{{Field: "loaded", Have: "false", Want: "true"}}), diff(t, v1))

		stale := containerState(t, h)
		require.NoError(t, v1.Apply(ctx))

		fresh := containerState(t, h)
		assert.False(t, fresh.NeedsReload)
		assert.NotEqual(t, stale.InvocationID, fresh.InvocationID, "the container runs what systemd read before the reload")
		assert.Equal(t, Change{Action: ActionNone}, diff(t, v1))

		// An undo puts the file back and has the container run it.
		require.NoError(t, v2.Apply(ctx))
		require.NoError(t, v2.Restore(ctx, running))

		data, err = h.ReadFile(testContainerPath)
		require.NoError(t, err)
		assert.Equal(t, testQuadletV1, string(data))
		assert.Equal(t, Change{Action: ActionNone}, diff(t, v1))

		// State keeps the hash and the kind of file, which is enough to
		// take the unit away.
		attrs, err := v1.Attrs()
		require.NoError(t, err)
		assert.JSONEq(t, `{"sha256":"`+v1.SHA256+`","quadlet":true}`, string(attrs))

		recorded, err := LoadUnit(h, h, testContainer, attrs)
		require.NoError(t, err)
		assert.Equal(t, testContainerPath, recorded.Path())
		assert.Equal(t, Change{Action: ActionNone}, diff(t, recorded))
		require.Error(t, recorded.Apply(ctx))

		assert.False(t, recorded.Stays(true))
		require.NoError(t, recorded.Delete(ctx, false))

		_, err = h.Lstat(testContainerPath)
		require.ErrorIs(t, err, fs.ErrNotExist)
		assert.Equal(t, host.UnitState{Active: host.UnitInactive}, containerState(t, h))

		// Nothing there is nothing to do.
		require.NoError(t, recorded.Delete(ctx, false))

		// The undo of a first install takes the unit away again.
		require.NoError(t, v1.Apply(ctx))
		require.NoError(t, v1.Restore(ctx, before))

		_, err = h.Lstat(testContainerPath)
		require.ErrorIs(t, err, fs.ErrNotExist)
		assert.Equal(t, host.UnitState{Active: host.UnitInactive}, containerState(t, h))
	})
}

// Quadlet reads the file before it is written. One it refuses never gets to
// its directory, where it could cost every other container its unit.
func TestQuadletUnit_Refused(t *testing.T) {
	onPodman(t, func(t *testing.T, h podmanHost) {
		ctx := t.Context()

		u := NewQuadletUnit(h, h, h, testContainer, []byte(testQuadletRefused))

		t.Cleanup(func() {
			_ = u.Delete(context.WithoutCancel(ctx), true)
		})

		require.EqualError(t, u.Apply(ctx),
			"could not write unit "+testContainer+": Quadlet refuses the file: no Image or Rootfs key specified")

		_, err := h.Lstat(testContainerPath)
		require.ErrorIs(t, err, fs.ErrNotExist)
		assert.Equal(t, Change{Action: ActionCreate}, diff(t, u))

		// Each Podman has its own words for a file it cannot read, and
		// Podman 4.9 has none.
		unread := NewQuadletUnit(h, h, h, testContainer, []byte(testQuadletUnread))
		require.ErrorContains(t, unread.Apply(ctx), "could not write unit "+testContainer+": Quadlet refuses the file: ")

		_, err = h.Lstat(testContainerPath)
		require.ErrorIs(t, err, fs.ErrNotExist)

		// A refused update leaves the container on the file it has.
		good := NewQuadletUnit(h, h, h, testContainer, []byte(testQuadletV1))
		require.NoError(t, NewImage(h, testVersion, testImage, testDigest).Apply(ctx))
		require.NoError(t, good.Apply(ctx))

		ran := containerState(t, h)

		require.Error(t, u.Apply(ctx))
		assert.Equal(t, ran, containerState(t, h))
		assert.Equal(t, Change{Action: ActionNone}, diff(t, good))
	})
}

// A file of someone else's that Podman 5 cannot read stops Quadlet making
// any unit, and a reload then takes the unit of every container. The apply
// names that file and changes nothing: it writes no file and reloads
// nothing, so a container that runs keeps its unit.
func TestQuadletUnit_Blocked(t *testing.T) {
	const broken = quadletDir + "/broken.container"

	refusal := "could not load unit " + testContainer + ": Quadlet makes no unit of any file in " + quadletDir +
		" while it cannot read one of them: fix or remove it: " +
		`error loading "` + broken + `", key file does not start with a group`

	t.Run("first_install", func(t *testing.T) {
		f := newPodmanHost(t)

		u := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV1))

		// Another container runs, and keeps its unit through the refusal
		// and its undo, neither of which reloads.
		const other = "brrito-other"

		running := NewQuadletUnit(f, f, f, other+serviceSuffix, []byte(strings.ReplaceAll(testQuadletV1, "brrito-resource", other)))
		require.NoError(t, running.Apply(t.Context()))

		require.NoError(t, f.WriteFile(broken, []byte("Image=x\n"), unitMode))

		before, err := u.Snapshot(t.Context())
		require.NoError(t, err)

		require.EqualError(t, u.Apply(t.Context()), refusal)
		require.NoError(t, u.Restore(t.Context(), before))

		assertMissing(t, f, testContainerPath)
		assert.Equal(t, Change{Action: ActionCreate}, diff(t, u))
		assert.Equal(t, Change{Action: ActionNone}, diff(t, running))

		require.NoError(t, f.Remove(broken))
		require.NoError(t, u.Apply(t.Context()))
		assert.Equal(t, host.UnitActive, containerState(t, f).Active)
	})

	t.Run("update", func(t *testing.T) {
		f := newPodmanHost(t)

		v1 := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV1))
		v2 := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV2))

		require.NoError(t, v1.Apply(t.Context()))
		require.NoError(t, f.WriteFile(broken, []byte("Image=x\n"), unitMode))

		ran := containerState(t, f)
		require.True(t, ran.Exists)

		before, err := v2.Snapshot(t.Context())
		require.NoError(t, err)

		require.EqualError(t, v2.Apply(t.Context()), refusal)

		// systemd still knows the unit, which a reload would have cost it,
		// and the undo starts it again on the file it has.
		assert.Equal(t, ran, containerState(t, f))

		require.NoError(t, v2.Restore(t.Context(), before))

		back := containerState(t, f)
		assert.True(t, back.Exists)
		assert.Equal(t, host.UnitActive, back.Active)
		assert.Equal(t, Change{Action: ActionNone}, diff(t, v1))

		require.NoError(t, f.Remove(broken))
		require.NoError(t, v2.Apply(t.Context()))
		assert.Equal(t, Change{Action: ActionNone}, diff(t, v2))
	})

	// The unit's own file is one the write replaces.
	t.Run("own_file", func(t *testing.T) {
		f := newPodmanHost(t)

		u := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV1))

		require.NoError(t, u.Apply(t.Context()))
		require.NoError(t, f.WriteFile(testContainerPath, []byte("Image=x\n"), unitMode))

		require.NoError(t, u.Apply(t.Context()))
		assert.Equal(t, Change{Action: ActionNone}, diff(t, u))
	})
}

// The file was deleted under a container that runs on. A remove still stops
// it, whether systemd has reloaded since or not.
func TestQuadletUnit_Delete_FileDeleted(t *testing.T) {
	for _, reload := range []bool{false, true} {
		name := map[bool]string{false: "not_reloaded", true: "reloaded"}[reload]

		t.Run(name, func(t *testing.T) {
			onPodman(t, func(t *testing.T, h podmanHost) {
				ctx := t.Context()

				u := NewQuadletUnit(h, h, h, testContainer, []byte(testQuadletV1))

				t.Cleanup(func() {
					_ = u.Delete(context.WithoutCancel(ctx), true)
				})

				require.NoError(t, NewImage(h, testVersion, testImage, testDigest).Apply(ctx))
				require.NoError(t, u.Apply(ctx))
				require.NoError(t, h.Remove(testContainerPath))

				if reload {
					require.NoError(t, h.ReloadUnits(ctx))
				}

				assert.Equal(t, host.UnitActive, containerState(t, h).Active)

				// An undo of an apply that found it so leaves it running.
				ran, err := u.Snapshot(ctx)
				require.NoError(t, err)
				assert.JSONEq(t, `{"exists":false,"active":true}`, string(ran))

				require.NoError(t, u.Delete(ctx, false))
				assert.Equal(t, host.UnitState{Active: host.UnitInactive}, containerState(t, h))

				_, err = h.Lstat(testContainerPath)
				require.ErrorIs(t, err, fs.ErrNotExist)
			})
		})
	}
}

// A container that ran without its file, and that an undo stopped, stays
// stopped. The file the apply wrote names the image the apply asked for,
// which need not be the one that ran, and the undo says it is not done.
func TestQuadletUnit_Restore_RanWithoutFile_Stopped(t *testing.T) {
	f := newPodmanHost(t)

	require.NoError(t, NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV1)).Apply(t.Context()))
	require.NoError(t, f.Remove(testContainerPath))
	require.NoError(t, f.ReloadUnits(t.Context()))

	u := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV2))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":false,"active":true}`, string(snapshot))

	require.NoError(t, u.Apply(t.Context()))
	require.NoError(t, u.Stop(t.Context()))

	err = u.Restore(t.Context(), snapshot)
	require.EqualError(t, err, "could not restore unit: "+testContainer+": it ran without its file, and the file in its place may name another image, so it is left stopped")

	assertMissing(t, f, testContainerPath)
	assert.Equal(t, host.UnitState{Active: host.UnitInactive}, containerState(t, f))
}

// Before the apply wrote a file, what systemd holds of the container is what
// ran, and it starts again.
func TestQuadletUnit_Restore_RanWithoutFile_NotWritten(t *testing.T) {
	f := newPodmanHost(t)

	require.NoError(t, NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV1)).Apply(t.Context()))
	require.NoError(t, f.Remove(testContainerPath))

	u := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV2))

	snapshot, err := u.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, u.Stop(t.Context()))
	require.NoError(t, u.Restore(t.Context(), snapshot))

	assertMissing(t, f, testContainerPath)
	assert.Equal(t, host.UnitActive, f.Unit(testContainer).Active)
	assert.Equal(t, testQuadletV1, f.Unit(testContainer).Started)
}

func TestQuadletUnit_Failures(t *testing.T) {
	t.Run("start_fails", func(t *testing.T) {
		f := newPodmanHost(t)
		f.FailUnit(testContainer)

		u := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV1))

		before, err := u.Snapshot(t.Context())
		require.NoError(t, err)

		require.ErrorIs(t, u.Apply(t.Context()), host.ErrUnitFailed)
		assert.Equal(t, host.UnitFailed, f.Unit(testContainer).Active)

		// Without a reset systemd lists the unit as failed after its file
		// is gone.
		require.NoError(t, u.Restore(t.Context(), before))
		assertMissing(t, f, testContainerPath)
		assert.Equal(t, host.UnitState{Active: host.UnitInactive}, containerState(t, f))
	})

	t.Run("no_podman", func(t *testing.T) {
		f := host.NewFake()

		u := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV1))

		// The reason is one a user can act on, and no file is left for a
		// systemd that has no generator to read it.
		err := u.Apply(t.Context())
		require.ErrorIs(t, err, host.ErrNoPodman)
		require.ErrorContains(t, err, "could not write unit: "+testContainer)
		assertMissing(t, f, testContainerPath)
	})

	t.Run("never_enabled", func(t *testing.T) {
		f := newPodmanHost(t)

		// A file without [Install] is a unit that does not start at boot,
		// which is the file's to say and nothing to repair.
		manual := "[Container]\nImage=" + testPinned + "\n"

		u := NewQuadletUnit(f, f, f, testContainer, []byte(manual))
		require.NoError(t, u.Apply(t.Context()))

		assert.False(t, containerState(t, f).Enabled)
		assert.Equal(t, Change{Action: ActionNone}, diff(t, u))
	})

	t.Run("canceled", func(t *testing.T) {
		f := newPodmanHost(t)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		u := NewQuadletUnit(f, f, f, testContainer, []byte(testQuadletV1))
		require.ErrorIs(t, u.Apply(ctx), context.Canceled)
		require.ErrorIs(t, u.Delete(ctx, false), context.Canceled)
	})

	t.Run("a_native_unit_is_as_before", func(t *testing.T) {
		f := newPodmanHost(t)
		require.NoError(t, f.MkdirAll("/etc/systemd/system", 0o755))

		u := NewUnit(f, f, testUnit, []byte(testUnitV1))
		require.NoError(t, u.Apply(t.Context()))

		attrs, err := u.Attrs()
		require.NoError(t, err)
		assert.NotContains(t, string(attrs), "quadlet")
		assert.Equal(t, testUnitPath, u.Path())
		assertMissing(t, f, "/etc/containers")
	})
}
