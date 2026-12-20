package resource

import (
	"context"
	"io"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/store"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testInstanceDir = "/var/lib/brrito/instances/ze0s/autobrr"
	testLink        = testInstanceDir + "/current"
	testStoreDir    = "/opt/brrito/store"
)

// fakeStore stands in for the artifact store. Add creates the directory and
// nothing in it, which is all the link needs.
type fakeStore struct {
	files *host.Fake
	err   error
	added []store.Artifact
}

func (s *fakeStore) Dir(a store.Artifact) string {
	return testStoreDir + "/" + a.App + "/" + a.Version
}

func (s *fakeStore) Add(_ context.Context, a store.Artifact) (string, error) {
	s.added = append(s.added, a)

	if s.err != nil {
		return "", s.err
	}

	return s.Dir(a), s.files.MkdirAll(s.Dir(a), 0o755)
}

func release(version string) store.Artifact {
	return store.Artifact{
		App:     "autobrr",
		Version: version,
		URL:     "https://example.com/autobrr_" + version + "_linux_x86_64.tar.gz",
		SHA256:  "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420",
		Format:  store.FormatTarGz,
		Bins:    []string{"autobrr", "autobrrctl"},
	}
}

func readLink(t *testing.T, f *host.Fake, name string) string {
	t.Helper()

	target, err := f.Readlink(name)
	require.NoError(t, err)

	return target
}

func TestArtifact_Apply_Create(t *testing.T) {
	f := host.NewFake()
	s := &fakeStore{files: f}
	a := NewArtifact(f, s, testLink, release("1.92.0"))

	change, err := a.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	require.NoError(t, a.Apply(t.Context()))

	assert.Equal(t, testStoreDir+"/autobrr/1.92.0", readLink(t, f, testLink))
	assert.Equal(t, []store.Artifact{release("1.92.0")}, s.added)
	// The owner's unit runs through the link, so they have to reach it.
	assertPath(t, f, testInstanceDir, 0o755, Owner{})

	change, err = a.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// With the link in place a second apply does not go to the store.
	require.NoError(t, a.Apply(t.Context()))
	assert.Len(t, s.added, 1)
}

func TestArtifact_Apply_NewVersion(t *testing.T) {
	f := host.NewFake()
	s := &fakeStore{files: f}

	require.NoError(t, NewArtifact(f, s, testLink, release("1.91.0")).Apply(t.Context()))

	a := NewArtifact(f, s, testLink, release("1.92.0"))

	change, err := a.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action:      ActionUpdate,
		Differences: []Difference{{Field: "artifact", Have: "1.91.0", Want: "1.92.0"}},
	}, change)

	snapshot, err := a.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":true,"target":"/opt/brrito/store/autobrr/1.91.0"}`, string(snapshot))

	require.NoError(t, a.Apply(t.Context()))
	assert.Equal(t, testStoreDir+"/autobrr/1.92.0", readLink(t, f, testLink))

	// The version before stays in the store, which is what a rollback needs.
	require.NoError(t, a.Restore(t.Context(), snapshot))
	assert.Equal(t, testStoreDir+"/autobrr/1.91.0", readLink(t, f, testLink))

	// The link moved by a rename, so no temporary link is left next to it.
	names, err := f.ReadDir(testInstanceDir)
	require.NoError(t, err)
	assert.Equal(t, []string{"current"}, names)
}

func TestArtifact_Diff_LostFromStore(t *testing.T) {
	f := host.NewFake()
	s := &fakeStore{files: f}
	a := NewArtifact(f, s, testLink, release("1.92.0"))

	require.NoError(t, a.Apply(t.Context()))
	require.NoError(t, f.RemoveAll(testStoreDir))

	change, err := a.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{
		Action:      ActionUpdate,
		Differences: []Difference{{Field: "store", Have: "missing", Want: "1.92.0"}},
	}, change)

	require.NoError(t, a.Apply(t.Context()))

	change, err = a.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)
	assert.Len(t, s.added, 2)
}

func TestArtifact_Diff_NotALink(t *testing.T) {
	f := host.NewFake()
	require.NoError(t, f.MkdirAll(testLink, 0o755))

	a := NewArtifact(f, &fakeStore{files: f}, testLink, release("1.92.0"))

	_, err := a.Diff(t.Context())
	require.ErrorContains(t, err, "could not check artifact link: "+testLink)
	assert.ErrorContains(t, a.Apply(t.Context()), "could not check artifact link: "+testLink)
}

func TestArtifact_Apply_StoreFails(t *testing.T) {
	f := host.NewFake()
	s := &fakeStore{files: f}

	require.NoError(t, NewArtifact(f, s, testLink, release("1.91.0")).Apply(t.Context()))

	s.err = io.ErrUnexpectedEOF

	err := NewArtifact(f, s, testLink, release("1.92.0")).Apply(t.Context())
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorContains(t, err, "could not store artifact: autobrr 1.92.0")

	// The instance keeps running what it ran.
	assert.Equal(t, testStoreDir+"/autobrr/1.91.0", readLink(t, f, testLink))
}

func TestArtifact_Apply_LeftoverLink(t *testing.T) {
	f := host.NewFake()
	s := &fakeStore{files: f}

	// A run that was killed between making the new link and moving it.
	require.NoError(t, f.MkdirAll(testInstanceDir, 0o755))
	require.NoError(t, f.Symlink("/somewhere/else", testLink+".tmp"))

	require.NoError(t, NewArtifact(f, s, testLink, release("1.92.0")).Apply(t.Context()))

	assert.Equal(t, testStoreDir+"/autobrr/1.92.0", readLink(t, f, testLink))

	names, err := f.ReadDir(testInstanceDir)
	require.NoError(t, err)
	assert.Equal(t, []string{"current"}, names)
}

func TestArtifact_Delete(t *testing.T) {
	f := host.NewFake()
	a := NewArtifact(f, &fakeStore{files: f}, testLink, release("1.92.0"))

	require.NoError(t, a.Apply(t.Context()))
	require.NoError(t, a.Delete(t.Context(), false))

	assertMissing(t, f, testLink)
	// Another instance may run the same artifact.
	assertPath(t, f, testStoreDir+"/autobrr/1.92.0", 0o755, Owner{})

	// Nothing there is nothing to do.
	require.NoError(t, a.Delete(t.Context(), true))
}

func TestArtifact_Restore_Created(t *testing.T) {
	f := host.NewFake()
	a := NewArtifact(f, &fakeStore{files: f}, testLink, release("1.92.0"))

	snapshot, err := a.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":false}`, string(snapshot))

	require.NoError(t, a.Apply(t.Context()))
	require.NoError(t, a.Restore(t.Context(), snapshot))

	assertMissing(t, f, testLink)
}

func TestArtifact_State(t *testing.T) {
	f := host.NewFake()
	s := &fakeStore{files: f}
	a := NewArtifact(f, s, testLink, release("1.92.0"))

	assert.Equal(t, "artifact", a.Kind())
	assert.Equal(t, testLink, a.ID())

	attrs, err := a.Attrs()
	require.NoError(t, err)
	// State files hold this, so the shape is a contract with every later brrito.
	assert.JSONEq(t, `{
		"app": "autobrr",
		"version": "1.92.0",
		"url": "https://example.com/autobrr_1.92.0_linux_x86_64.tar.gz",
		"sha256": "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420",
		"format": "tar.gz",
		"bins": ["autobrr", "autobrrctl"],
		"dir": "/opt/brrito/store/autobrr/1.92.0"
	}`, string(attrs))

	loaded, err := LoadArtifact(f, s, a.ID(), attrs)
	require.NoError(t, err)
	assert.Equal(t, a, loaded)

	// State written before formats existed holds a tar.gz.
	old, err := LoadArtifact(f, s, a.ID(), []byte(`{"app":"autobrr","version":"1.92.0","url":"https://example.com/autobrr.tar.gz",`+
		`"sha256":"ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420","bins":["autobrr"],"dir":"/opt/brrito/store/autobrr/1.92.0"}`))
	require.NoError(t, err)
	assert.Equal(t, store.FormatTarGz, old.Format)

	_, err = LoadArtifact(f, s, a.ID(), []byte(`{"bins":"autobrr"}`))
	assert.ErrorContains(t, err, "could not read artifact from state: "+testLink)
}

// An artifact with extras keeps them in state, and hands them to the store.
func TestArtifact_State_Extras(t *testing.T) {
	f := host.NewFake()
	s := &fakeStore{files: f}

	a := release("1.92.0")
	a.Extras = []store.Extra{{Name: "ffmpeg", URL: "https://example.com/ffmpeg.tar.xz", SHA256: "1df84d04c4322902dba81c290508cdf3d89524d210b9fe03154bea6c4e3bfbb6", Format: store.FormatTarXz}}

	artifact := NewArtifact(f, s, testLink, a)

	attrs, err := artifact.Attrs()
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"app": "autobrr",
		"version": "1.92.0",
		"url": "https://example.com/autobrr_1.92.0_linux_x86_64.tar.gz",
		"sha256": "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420",
		"format": "tar.gz",
		"bins": ["autobrr", "autobrrctl"],
		"extras": [{"name": "ffmpeg", "url": "https://example.com/ffmpeg.tar.xz", "sha256": "1df84d04c4322902dba81c290508cdf3d89524d210b9fe03154bea6c4e3bfbb6", "format": "tar.xz"}],
		"dir": "/opt/brrito/store/autobrr/1.92.0"
	}`, string(attrs))

	loaded, err := LoadArtifact(f, s, artifact.ID(), attrs)
	require.NoError(t, err)
	assert.Equal(t, artifact, loaded)

	require.NoError(t, loaded.Apply(t.Context()))
	require.Len(t, s.added, 1)
	assert.Equal(t, a.Extras, s.added[0].Extras)
}
