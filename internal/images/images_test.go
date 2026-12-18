package images

import (
	"context"
	"io/fs"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testPath   = "/var/lib/brrito/images.json"
	testDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	testImage  = "registry.example.com/demo/demo:2.0.0@" + testDigest
	testKey    = "registry.example.com/demo/demo@" + testDigest
	otherKey   = "docker.io/library/alpine@" + testDigest
)

func TestKey(t *testing.T) {
	tests := []struct {
		reference string
		want      string
	}{
		{reference: testImage, want: testKey},
		{reference: testKey, want: testKey},
		// A colon before the last slash is a registry's port and no tag.
		{reference: "localhost:5000/team/app@" + testDigest, want: "localhost:5000/team/app@" + testDigest},
		{reference: "localhost:5000/team/app:1.0@" + testDigest, want: "localhost:5000/team/app@" + testDigest},
		{reference: "docker.io/library/alpine:3.23", want: "docker.io/library/alpine:3.23"},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, Key(tt.reference), tt.reference)
	}
}

func TestLedger(t *testing.T) {
	f := host.NewFake()
	l := NewLedger(f, testPath)

	// A machine without the file has an empty record, and reading makes
	// no file.
	record, err := l.Read()
	require.NoError(t, err)
	assert.Equal(t, Record{Schema: 1}, record)

	_, err = f.Stat(testPath)
	require.ErrorIs(t, err, fs.ErrNotExist)

	// A remove of what is not on record writes nothing either.
	require.NoError(t, l.Remove(testImage))

	_, err = f.Stat(testPath)
	require.ErrorIs(t, err, fs.ErrNotExist)

	// An image is on record once, by its repository and digest, whatever
	// tag it was pulled with.
	require.NoError(t, l.Add(testImage))
	require.NoError(t, l.Add(testKey, otherKey))
	require.NoError(t, l.Add("registry.example.com/demo/demo:latest@"+testDigest))

	record, err = l.Read()
	require.NoError(t, err)
	assert.Equal(t, Record{Schema: 1, Images: []string{otherKey, testKey}}, record)
	assert.True(t, record.Has(testImage))
	assert.False(t, record.Has("registry.example.com/demo/other@"+testDigest))

	data, err := f.ReadFile(testPath)
	require.NoError(t, err)
	assert.JSONEq(t, `{"schema": 1, "seeded": false, "images": ["`+otherKey+`", "`+testKey+`"]}`, string(data))

	info, err := f.Stat(testPath)
	require.NoError(t, err)
	assert.Equal(t, "-rw-r--r--", info.Mode.String())

	// A tag can move, so a reference without a digest names no image.
	err = l.Add("docker.io/library/alpine:3.23")
	require.EqualError(t, err, "could not record image docker.io/library/alpine:3.23: it names no digest")

	require.NoError(t, l.Remove(testImage, "registry.example.com/never/there@"+testDigest))

	record, err = l.Read()
	require.NoError(t, err)
	assert.Equal(t, []string{otherKey}, record.Images)

	// The last image leaves a list, and no null.
	require.NoError(t, l.Remove(otherKey))

	data, err = f.ReadFile(testPath)
	require.NoError(t, err)
	assert.JSONEq(t, `{"schema": 1, "seeded": false, "images": []}`, string(data))
}

// A ledger is seeded once, with what the instances run at the time.
func TestLedger_Seed(t *testing.T) {
	f := host.NewFake()
	l := NewLedger(f, testPath)

	require.NoError(t, l.Add(otherKey))
	require.NoError(t, l.Seed([]string{testImage}))

	record, err := l.Read()
	require.NoError(t, err)
	assert.Equal(t, Record{Schema: 1, Seeded: true, Images: []string{otherKey, testKey}}, record)

	require.NoError(t, l.Remove(testKey))
	require.NoError(t, l.Seed([]string{testImage}))

	record, err = l.Read()
	require.NoError(t, err)
	assert.Equal(t, Record{Schema: 1, Seeded: true, Images: []string{otherKey}}, record)

	// A seed with no image still marks the ledger.
	empty := NewLedger(f, "/var/lib/brrito/other.json")
	require.NoError(t, empty.Seed(nil))

	record, err = empty.Read()
	require.NoError(t, err)
	assert.Equal(t, Record{Schema: 1, Seeded: true, Images: []string{}}, record)
}

func TestLedger_Read_Errors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "not_json", content: "{", wantErr: "could not parse image ledger " + testPath + ", which is safe to delete"},
		{name: "no_schema", content: `{"images": []}`, wantErr: "could not read image ledger " + testPath + ": no schema version"},
		{name: "newer", content: `{"schema": 2, "images": {}}`, wantErr: "could not parse image ledger"},
		{name: "newer_same_shape", content: `{"schema": 2, "images": []}`, wantErr: "schema 2 is newer than this brrito, which reads up to 1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			require.NoError(t, f.MkdirAll("/var/lib/brrito", 0o755))
			require.NoError(t, f.WriteFile(testPath, []byte(tt.content), 0o644))

			l := NewLedger(f, testPath)

			_, err := l.Read()
			require.ErrorContains(t, err, tt.wantErr)

			// Nothing is written over a file that does not read.
			require.ErrorContains(t, l.Add(testImage), tt.wantErr)
			require.ErrorContains(t, l.Seed(nil), tt.wantErr)
			require.ErrorContains(t, l.Remove(testImage), tt.wantErr)

			data, err := f.ReadFile(testPath)
			require.NoError(t, err)
			assert.Equal(t, tt.content, string(data))
		})
	}
}

// A file someone edited reads in any order, with an image named twice.
func TestLedger_Read_Unsorted(t *testing.T) {
	f := host.NewFake()
	require.NoError(t, f.MkdirAll("/var/lib/brrito", 0o755))
	require.NoError(t, f.WriteFile(testPath, []byte(`{"schema":1,"images":["`+testKey+`","`+otherKey+`","`+testKey+`"]}`), 0o644))

	record, err := NewLedger(f, testPath).Read()
	require.NoError(t, err)
	assert.Equal(t, []string{otherKey, testKey}, record.Images)
	assert.True(t, record.Has(otherKey))
}

// watchedPodman is a Podman that notes what the ledger held when a pull
// started, and can stop answering after one.
type watchedPodman struct {
	*host.Fake

	ledger *Ledger
	// during is the ledger as the pull found it.
	during []string
	// deaf makes ImageExists fail once a pull ran.
	deaf   bool
	pulled bool
}

func (p *watchedPodman) PullImage(ctx context.Context, reference string) error {
	record, err := p.ledger.Read()
	if err != nil {
		return err
	}

	p.during = record.Images
	p.pulled = true

	return p.Fake.PullImage(ctx, reference)
}

func (p *watchedPodman) ImageExists(ctx context.Context, reference string) (bool, error) {
	if p.deaf && p.pulled {
		return false, errors.New("podman does not answer")
	}

	return p.Fake.ImageExists(ctx, reference)
}

func newWatched(t *testing.T) (*Puller, *watchedPodman, *Ledger) {
	t.Helper()

	f := host.NewFake()
	f.PutPackage("podman", false)
	f.OfferImage(testImage)

	ledger := NewLedger(f, testPath)
	podman := &watchedPodman{Fake: f, ledger: ledger}

	return NewPuller(podman, ledger), podman, ledger
}

func images(t *testing.T, l *Ledger) []string {
	t.Helper()

	record, err := l.Read()
	require.NoError(t, err)

	return record.Images
}

// The record is on disk before the pull starts, so a brrito that is killed
// while Podman pulls leaves no image nothing knows of.
func TestPuller(t *testing.T) {
	p, podman, ledger := newWatched(t)

	exists, err := p.ImageExists(t.Context(), testImage)
	require.NoError(t, err)
	assert.False(t, exists)

	require.NoError(t, p.PullImage(t.Context(), testImage))
	assert.Equal(t, []string{testKey}, podman.during)
	assert.Equal(t, []string{testKey}, images(t, ledger))
	assert.Equal(t, []string{testImage}, podman.Pulls())

	exists, err = p.ImageExists(t.Context(), testImage)
	require.NoError(t, err)
	assert.True(t, exists)
}

// A pull that failed left no image, and its record goes again.
func TestPuller_FailedPull(t *testing.T) {
	p, podman, ledger := newWatched(t)

	down := errors.New("registry is down")
	podman.FailPulls(down)

	require.ErrorIs(t, p.PullImage(t.Context(), testImage), down)
	assert.Equal(t, []string{testKey}, podman.during)
	assert.Empty(t, images(t, ledger))

	// The record of another image is not the failed pull's to take.
	require.NoError(t, ledger.Add(otherKey))
	require.ErrorIs(t, p.PullImage(t.Context(), testImage), down)
	assert.Equal(t, []string{otherKey}, images(t, ledger))
}

// A pull that ctx ended is still looked into, and leaves no record either.
func TestPuller_Canceled(t *testing.T) {
	p, _, ledger := newWatched(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, p.PullImage(ctx, testImage), context.Canceled)
	assert.Empty(t, images(t, ledger))
}

// When Podman cannot say whether the image is there, the record stays: an
// image on record that is not there costs nothing, and one that is there
// off the record is never removed.
func TestPuller_FailedPull_NoAnswer(t *testing.T) {
	p, podman, ledger := newWatched(t)

	podman.deaf = true
	podman.FailPulls(errors.New("registry is down"))

	require.Error(t, p.PullImage(t.Context(), testImage))
	assert.Equal(t, []string{testKey}, images(t, ledger))
}

// A ledger that cannot be written stops the pull, which would otherwise
// leave an image off the record.
func TestPuller_LedgerFails(t *testing.T) {
	p, podman, _ := newWatched(t)

	require.NoError(t, podman.MkdirAll("/var/lib/brrito", 0o755))
	require.NoError(t, podman.WriteFile(testPath, []byte("{"), 0o644))

	require.ErrorContains(t, p.PullImage(t.Context(), testImage), "could not parse image ledger")
	assert.Empty(t, podman.Pulls())
}
