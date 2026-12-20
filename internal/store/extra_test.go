package store

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/ulikunitz/xz"
)

const testExtraURL = "https://example.com/jellyfin-ffmpeg_8.1.3-2_portable_linux64-gpl.tar.xz"

// byURL answers each URL with its own body, and 404 for any other.
type byURL struct {
	bodies   map[string][]byte
	requests []string
}

func (b *byURL) Do(req *http.Request) (*http.Response, error) {
	b.requests = append(b.requests, req.URL.String())

	body, ok := b.bodies[req.URL.String()]
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader(""))}, nil
	}

	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(body))}, nil
}

// xzArchive is a tar archive compressed with xz, as jellyfin-ffmpeg's
// portable builds are: flat, with two programs.
func xzArchive(t *testing.T, entries ...entry) []byte {
	t.Helper()

	var buf bytes.Buffer

	xw, err := xz.NewWriter(&buf)
	require.NoError(t, err)

	tw := tar.NewWriter(xw)

	for _, e := range entries {
		require.NoError(t, tw.WriteHeader(&e.header))

		_, err := tw.Write([]byte(e.body))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())
	require.NoError(t, xw.Close())

	return buf.Bytes()
}

func ffmpeg(t *testing.T) []byte {
	t.Helper()

	return xzArchive(t,
		file("ffmpeg", "ffmpeg program", 0o755),
		file("ffprobe", "ffprobe program", 0o755),
	)
}

func withExtra(data, extra []byte) Artifact {
	a := artifact(data)
	a.Extras = []Extra{{Name: "ffmpeg", URL: testExtraURL, SHA256: sum(extra), Format: FormatTarXz}}

	return a
}

func TestArtifact_ID_Extras(t *testing.T) {
	a := Artifact{
		App:     "autobrr",
		Version: "1.92.0",
		URL:     testURL,
		SHA256:  "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420",
		Format:  FormatTarGz,
		Bins:    []string{"autobrr", "autobrrctl"},
	}

	// No extras, listed as nil or as none, is the name an artifact had
	// before extras existed.
	none := a
	none.Extras = []Extra{}
	assert.Equal(t, "1.92.0-9108f28d39fa", none.ID())

	ffmpeg := Extra{Name: "ffmpeg", URL: testExtraURL, SHA256: "1df84d04c4322902dba81c290508cdf3d89524d210b9fe03154bea6c4e3bfbb6", Format: FormatTarXz}
	other := Extra{Name: "web", URL: "https://example.com/web.tar.gz", SHA256: "fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481", Format: FormatTarGz}

	with := a
	with.Extras = []Extra{ffmpeg}
	assert.Equal(t, "1.92.0-5ac3bdb0b2f4", with.ID())

	two := a
	two.Extras = []Extra{ffmpeg, other}

	reordered := a
	reordered.Extras = []Extra{other, ffmpeg}
	assert.Equal(t, two.ID(), reordered.ID())
	assert.NotEqual(t, with.ID(), two.ID())

	// Where an extra comes from is not what it is.
	mirrored := with
	mirrored.Extras = []Extra{ffmpeg}
	mirrored.Extras[0].URL = "https://mirror.example.com/ffmpeg.tar.xz"
	assert.Equal(t, with.ID(), mirrored.ID())

	for name, change := range map[string]func(e *Extra){
		"name":   func(e *Extra) { e.Name = "ffmpeg2" },
		"sha256": func(e *Extra) { e.SHA256 = other.SHA256 },
		"format": func(e *Extra) { e.Format = FormatTarGz },
	} {
		changed := with
		changed.Extras = []Extra{ffmpeg}
		change(&changed.Extras[0])
		assert.NotEqual(t, with.ID(), changed.ID(), name)
	}
}

func TestStore_Add_Extras(t *testing.T) {
	data, extra := release(t), ffmpeg(t)

	f := host.NewFake()
	client := &byURL{bodies: map[string][]byte{testURL: data, testExtraURL: extra}}
	s := NewStore(f, client, testDir, testCache)

	a := withExtra(data, extra)

	got, err := s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Equal(t, s.Dir(a), got)

	assert.Equal(t, map[string]string{
		"bin":                  "dir 0755",
		"bin/autobrr":          "link ../files/autobrr",
		"bin/autobrrctl":       "link ../files/autobrrctl",
		"extra":                "dir 0755",
		"extra/ffmpeg":         "dir 0755",
		"extra/ffmpeg/ffmpeg":  "file 0755 ffmpeg program",
		"extra/ffmpeg/ffprobe": "file 0755 ffprobe program",
		"files":                "dir 0755",
		"files/LICENSE":        "file 0644 license",
		"files/README.md":      "file 0644 readme",
		"files/autobrr":        "file 0755 autobrr program",
		"files/autobrrctl":     "file 0755 autobrrctl program",
	}, tree(t, f, got))

	// Neither download is left, and a second Add downloads nothing.
	assert.Empty(t, names(t, f, testDownloads))
	assert.Equal(t, []string{testURL, testExtraURL}, client.requests)

	_, err = s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Len(t, client.requests, 2)

	// The same download without the extra is another directory.
	plain := artifact(data)
	assert.NotEqual(t, s.Dir(plain), got)
}

// An extra that fails its checksum stores nothing of the artifact, and the
// next run fetches what it lacks.
func TestStore_Add_Extras_ChecksumMismatch(t *testing.T) {
	data, extra := release(t), ffmpeg(t)

	f := host.NewFake()
	client := &byURL{bodies: map[string][]byte{testURL: data, testExtraURL: []byte("tampered")}}
	s := NewStore(f, client, testDir, testCache)

	a := withExtra(data, extra)

	_, err := s.Add(t.Context(), a)
	require.ErrorIs(t, err, ErrChecksum)
	assert.ErrorContains(t, err, testExtraURL)

	_, err = f.Stat(testAppDir)
	require.ErrorIs(t, err, fs.ErrNotExist)

	// The app's own download waits, verified, for the next run.
	assert.Equal(t, []string{a.SHA256}, names(t, f, testDownloads))

	client.bodies[testExtraURL] = extra

	_, err = s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Equal(t, []string{testURL, testExtraURL, testExtraURL}, client.requests)
}

// An extra is unpacked under the rules of every archive: nothing leads out
// of its directory, not even into the app's files beside it.
func TestStore_Add_Extras_Unsafe(t *testing.T) {
	data := release(t)

	for name, entries := range map[string][]entry{
		"parent":       {file("../files/autobrr", "evil", 0o755)},
		"link_outside": {link("ffmpeg", "../../files/autobrr")},
	} {
		t.Run(name, func(t *testing.T) {
			extra := xzArchive(t, entries...)

			f := host.NewFake()
			client := &byURL{bodies: map[string][]byte{testURL: data, testExtraURL: extra}}
			s := NewStore(f, client, testDir, testCache)

			_, err := s.Add(t.Context(), withExtra(data, extra))
			require.ErrorContains(t, err, "could not unpack: "+testExtraURL)

			// Nothing is left of it, not even half a directory.
			assert.Empty(t, names(t, f, testAppDir))
		})
	}
}

func TestStore_Add_InvalidExtras(t *testing.T) {
	data, extra := release(t), ffmpeg(t)

	tests := []struct {
		name    string
		change  func(e []Extra) []Extra
		wantErr string
	}{
		{name: "name_empty", change: func(e []Extra) []Extra { e[0].Name = ""; return e }, wantErr: "extra '' must be named"},
		{name: "name_path", change: func(e []Extra) []Extra { e[0].Name = "../files"; return e }, wantErr: "extra '../files' must be named"},
		{name: "name_twice", change: func(e []Extra) []Extra { return append(e, e[0]) }, wantErr: "two extras are named 'ffmpeg'"},
		{name: "sha256", change: func(e []Extra) []Extra { e[0].SHA256 = "abc"; return e }, wantErr: "extra ffmpeg: sha256 must be 64 lowercase hex characters"},
		{name: "format_binary", change: func(e []Extra) []Extra { e[0].Format = FormatBinary; return e }, wantErr: "extra ffmpeg: unknown format 'binary': must be tar.gz or tar.xz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			client := &byURL{bodies: map[string][]byte{testURL: data, testExtraURL: extra}}
			s := NewStore(f, client, testDir, testCache)

			a := withExtra(data, extra)
			a.Extras = tt.change(a.Extras)

			_, err := s.Add(t.Context(), a)
			require.ErrorContains(t, err, "could not add artifact")
			require.ErrorContains(t, err, tt.wantErr)
			assert.Empty(t, client.requests)
		})
	}
}

// A download of the app's own may be an xz archive too.
func TestStore_Add_TarXz(t *testing.T) {
	data := xzArchive(t, file("app", "app program", 0o755))

	f := host.NewFake()
	s := NewStore(f, &byURL{bodies: map[string][]byte{testURL: data}}, testDir, testCache)

	a := artifact(data)
	a.Format, a.Bins = FormatTarXz, []string{"app"}

	got, err := s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Equal(t, "file 0755 app program", tree(t, f, got)["files/app"])
	assert.NotEqual(t, a.ID(), artifact(data).ID())
}
