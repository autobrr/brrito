package store

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/autobrr/brrito/internal/buildinfo"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testDir   = "/opt/brrito/store"
	testCache = "/var/lib/brrito/cache"
	testURL   = "https://example.com/releases/autobrr_1.92.0_linux_x86_64.tar.gz"

	testDownloads = testCache + "/downloads"
	testAppDir    = testDir + "/autobrr"
)

type entry struct {
	header tar.Header
	body   string
}

func file(name, body string, mode int64) entry {
	return entry{
		header: tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, Size: int64(len(body))},
		body:   body,
	}
}

func dir(name string, mode int64) entry {
	return entry{header: tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: mode}}
}

func link(name, target string) entry {
	return entry{header: tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777}}
}

func special(name string, typeflag byte) entry {
	return entry{header: tar.Header{Typeflag: typeflag, Name: name, Linkname: "autobrr", Mode: 0o644}}
}

// archive builds a tar.gz. The writer takes any name and any link target, so
// a test can build what no honest tool would.
func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for _, e := range entries {
		require.NoError(t, tw.WriteHeader(&e.header))

		_, err := tw.Write([]byte(e.body))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	return buf.Bytes()
}

func sum(data []byte) string {
	hash := sha256.Sum256(data)

	return hex.EncodeToString(hash[:])
}

// release is the shape of a real autobrr download: flat, with two programs.
func release(t *testing.T) []byte {
	t.Helper()

	return archive(t,
		file("LICENSE", "license", 0o644),
		file("README.md", "readme", 0o644),
		file("autobrr", "autobrr program", 0o755),
		file("autobrrctl", "autobrrctl program", 0o755),
	)
}

func artifact(data []byte) Artifact {
	return Artifact{
		App:     "autobrr",
		Version: "1.92.0",
		URL:     testURL,
		SHA256:  sum(data),
		Format:  FormatTarGz,
		Bins:    []string{"autobrr", "autobrrctl"},
	}
}

// fakeHTTP answers every request the same way and keeps the requests.
type fakeHTTP struct {
	status int
	body   []byte
	// bodyErr ends the body in place of io.EOF, as a dropped connection does.
	bodyErr error
	// err fails the request before any answer.
	err error
	// silent never answers, as a server does that took the connection and
	// then went away.
	silent bool
	// pace is the wait before each piece of the body.
	pace time.Duration
	// hang sends the body and then nothing, not even its end.
	hang bool

	requests []*http.Request
}

func (f *fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, req)

	if f.silent {
		<-req.Context().Done()
	}

	if err := cmp.Or(req.Context().Err(), f.err); err != nil {
		return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: err}
	}

	var body io.Reader = bytes.NewReader(f.body)

	switch {
	case f.bodyErr != nil:
		body = io.MultiReader(body, iotest.ErrReader(f.bodyErr))
	case f.pace > 0 || f.hang:
		body = &paced{req: req, data: bytes.NewReader(f.body), pace: f.pace, hang: f.hang}
	}

	status := cmp.Or(f.status, http.StatusOK)

	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:       io.NopCloser(body),
	}, nil
}

// paced is a body that arrives in small pieces with a wait before each. Like
// the body of a real answer, it fails once its request is canceled.
type paced struct {
	req  *http.Request
	data *bytes.Reader
	pace time.Duration
	hang bool
}

func (p *paced) Read(b []byte) (int, error) {
	wait := time.After(p.pace)
	if p.hang && p.data.Len() == 0 {
		wait = nil
	}

	select {
	case <-p.req.Context().Done():
		return 0, p.req.Context().Err()
	case <-wait:
	}

	return p.data.Read(b[:min(len(b), 64)])
}

type walker interface {
	ReadDir(name string) ([]string, error)
	Lstat(name string) (host.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	Readlink(name string) (string, error)
}

// tree describes everything below root, one line per path, so a test can
// compare a whole directory in one assertion.
func tree(t *testing.T, h walker, root string) map[string]string {
	t.Helper()

	out := make(map[string]string)

	var walk func(dir, rel string)

	walk = func(dir, rel string) {
		names, err := h.ReadDir(dir)
		require.NoError(t, err)

		for _, name := range names {
			full := filepath.Join(dir, name)
			rel := path.Join(rel, name)

			info, err := h.Lstat(full)
			require.NoError(t, err)

			switch {
			case info.IsSymlink():
				target, err := h.Readlink(full)
				require.NoError(t, err)

				out[rel] = "link " + target

			case info.IsDir():
				out[rel] = fmt.Sprintf("dir %04o", info.Mode.Perm())

				walk(full, rel)

			default:
				data, err := h.ReadFile(full)
				require.NoError(t, err)

				out[rel] = fmt.Sprintf("file %04o %s", info.Mode.Perm(), data)
			}
		}
	}

	walk(root, "")

	return out
}

func names(t *testing.T, h walker, dir string) []string {
	t.Helper()

	list, err := h.ReadDir(dir)
	require.NoError(t, err)

	return list
}

func TestArtifact_ID(t *testing.T) {
	a := Artifact{
		App:     "autobrr",
		Version: "1.92.0",
		URL:     testURL,
		SHA256:  "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420",
		Format:  FormatTarGz,
		Bins:    []string{"autobrr", "autobrrctl"},
	}

	// State files and `current` links hold this name, so how it is derived
	// is a contract with every later brrito and is pinned here.
	assert.Equal(t, "1.92.0-9108f28d39fa", a.ID())

	// The same bytes taken as the program itself are another directory.
	single := a
	single.Bins = []string{"autobrr"}

	binary := single
	binary.Format = FormatBinary
	assert.Equal(t, "1.92.0-7215db39f7b4", binary.ID())
	assert.NotEqual(t, single.ID(), binary.ID())

	reordered := a
	reordered.Bins = []string{"autobrrctl", "autobrr"}
	assert.Equal(t, a.ID(), reordered.ID())

	// The URL is where the bytes come from, not what they are.
	mirrored := a
	mirrored.URL = "https://mirror.example.com/autobrr.tar.gz"
	assert.Equal(t, a.ID(), mirrored.ID())

	otherHash := a
	otherHash.SHA256 = "fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481"
	assert.NotEqual(t, a.ID(), otherHash.ID())

	otherBins := a
	otherBins.Bins = []string{"autobrr"}
	assert.NotEqual(t, a.ID(), otherBins.ID())
}

func TestStore_Add(t *testing.T) {
	data := archive(t,
		entry{header: tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "v1.92.0"}}},
		dir("./", 0o755),
		file("./LICENSE", "license", 0o600),
		file("./autobrr", "autobrr program", 0o755),
		dir("./docs/", 0o700),
		file("./docs/guide.md", "guide", 0o640),
		link("./docs/latest.md", "guide.md"),
		link("./docs/license", "../LICENSE"),
		// Read as text the second target leaves the archive. Followed through
		// the first link it does not.
		link("./manual", "docs/pages"),
		link("./notice", "manual/../../LICENSE"),
		dir("./docs/pages/", 0o755),
		// No entry for the extras directory either.
		link("./extras/license", "../LICENSE"),
		// No entry for the tools directory, and no executable bit either.
		file("./tools/autobrrctl", "autobrrctl program", 0o644),
		file("./tools/setuid", "setuid program", 0o4755),
	)

	f := host.NewFake()
	client := &fakeHTTP{body: data}
	s := NewStore(f, client, testDir, testCache)

	a := artifact(data)
	a.Bins = []string{"autobrr", "tools/autobrrctl"}

	got, err := s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Equal(t, testAppDir+"/"+a.ID(), got)
	assert.Equal(t, s.Dir(a), got)

	assert.Equal(t, map[string]string{
		"bin":                    "dir 0755",
		"bin/autobrr":            "link ../files/autobrr",
		"bin/autobrrctl":         "link ../files/tools/autobrrctl",
		"files":                  "dir 0755",
		"files/LICENSE":          "file 0644 license",
		"files/autobrr":          "file 0755 autobrr program",
		"files/docs":             "dir 0755",
		"files/docs/guide.md":    "file 0644 guide",
		"files/docs/latest.md":   "link guide.md",
		"files/docs/license":     "link ../LICENSE",
		"files/docs/pages":       "dir 0755",
		"files/extras":           "dir 0755",
		"files/extras/license":   "link ../LICENSE",
		"files/manual":           "link docs/pages",
		"files/notice":           "link manual/../../LICENSE",
		"files/tools":            "dir 0755",
		"files/tools/autobrrctl": "file 0755 autobrrctl program",
		"files/tools/setuid":     "file 0755 setuid program",
	}, tree(t, f, got))

	// The links in bin lead to the programs.
	program, err := f.ReadFile(filepath.Join(got, "bin", "autobrrctl"))
	require.NoError(t, err)
	assert.Equal(t, "autobrrctl program", string(program))

	// Nothing but the artifact is left: no half-built directory, no download.
	assert.Equal(t, []string{a.ID()}, names(t, f, testAppDir))
	assert.Empty(t, names(t, f, testDownloads))

	require.Len(t, client.requests, 1)
	assert.Equal(t, http.MethodGet, client.requests[0].Method)
	assert.Equal(t, testURL, client.requests[0].URL.String())
	assert.Equal(t, "brrito/"+buildinfo.Version, client.requests[0].Header.Get("User-Agent"))
}

func TestStore_Add_Binary(t *testing.T) {
	data := []byte("#!/bin/sh\necho qbittorrent\n")

	f := host.NewFake()
	client := &fakeHTTP{body: data}
	s := NewStore(f, client, testDir, testCache)

	a := Artifact{
		App:     "qbittorrent",
		Version: "5.3.1",
		URL:     "https://example.com/release-5.3.1_v2.1.3/x86_64-qbittorrent-nox",
		SHA256:  sum(data),
		Format:  FormatBinary,
		Bins:    []string{"qbittorrent-nox"},
	}

	got, err := s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Equal(t, testDir+"/qbittorrent/"+a.ID(), got)

	// The download is the program, under the bin's name and executable.
	assert.Equal(t, map[string]string{
		"bin":                   "dir 0755",
		"bin/qbittorrent-nox":   "link ../files/qbittorrent-nox",
		"files":                 "dir 0755",
		"files/qbittorrent-nox": "file 0755 #!/bin/sh\necho qbittorrent\n",
	}, tree(t, f, got))

	assert.Equal(t, []string{a.ID()}, names(t, f, testDir+"/qbittorrent"))
	assert.Empty(t, names(t, f, testDownloads))

	// A second Add finds it stored and downloads nothing.
	_, err = s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Len(t, client.requests, 1)
}

// A binary that fails its checksum is never placed, as an archive is never
// unpacked.
func TestStore_Add_Binary_ChecksumMismatch(t *testing.T) {
	f := host.NewFake()
	s := NewStore(f, &fakeHTTP{body: []byte("tampered")}, testDir, testCache)

	_, err := s.Add(t.Context(), Artifact{
		App:     "qbittorrent",
		Version: "5.3.1",
		URL:     "https://example.com/x86_64-qbittorrent-nox",
		SHA256:  sum([]byte("the real build")),
		Format:  FormatBinary,
		Bins:    []string{"qbittorrent-nox"},
	})
	require.ErrorIs(t, err, ErrChecksum)

	_, err = f.Lstat(testDir + "/qbittorrent")
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

// A URL that is a path names a file on the machine, which is copied and
// checked as a download is, and left where it is.
func TestStore_Add_LocalFile(t *testing.T) {
	data := []byte("#!/bin/sh\necho own build\n")

	f := host.NewFake()
	require.NoError(t, f.MkdirAll("/root", 0o700))
	require.NoError(t, f.WriteFile("/root/qbittorrent-nox", data, 0o600))

	client := &fakeHTTP{err: io.ErrUnexpectedEOF}
	s := NewStore(f, client, testDir, testCache)

	a := Artifact{
		App:     "qbittorrent",
		Version: "custom",
		URL:     "/root/qbittorrent-nox",
		SHA256:  sum(data),
		Format:  FormatBinary,
		Bins:    []string{"qbittorrent-nox"},
	}

	got, err := s.Add(t.Context(), a)
	require.NoError(t, err)

	assert.Equal(t, map[string]string{
		"bin":                   "dir 0755",
		"bin/qbittorrent-nox":   "link ../files/qbittorrent-nox",
		"files":                 "dir 0755",
		"files/qbittorrent-nox": "file 0755 #!/bin/sh\necho own build\n",
	}, tree(t, f, got))

	assert.Empty(t, client.requests, "a file on the machine needs no network")
	assert.Empty(t, names(t, f, testDownloads))

	source, err := f.ReadFile("/root/qbittorrent-nox")
	require.NoError(t, err)
	assert.Equal(t, data, source)

	// The sha256 holds a file on the machine as it holds a download.
	b := a
	b.Version, b.SHA256 = "other", sum([]byte("another build"))

	_, err = s.Add(t.Context(), b)
	require.ErrorIs(t, err, ErrChecksum)

	b.URL = "/root/missing"

	_, err = s.Add(t.Context(), b)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.ErrorContains(t, err, "could not copy: /root/missing")
}

// Only a regular file is copied. The open of a FIFO would wait for a writer,
// and a device would never end. A link to a regular file is followed.
func TestStore_Add_LocalFile_NotRegular(t *testing.T) {
	dir := t.TempDir()
	data := []byte("#!/bin/sh\n")

	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "dir"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "build"), data, 0o600))
	require.NoError(t, os.Symlink(filepath.Join(dir, "build"), filepath.Join(dir, "link")))

	s := NewStore(host.NewLocal(), nil, filepath.Join(dir, "store"), filepath.Join(dir, "cache"))

	add := func(url string) error {
		_, err := s.Add(t.Context(), Artifact{
			App:     "qbittorrent",
			Version: "custom",
			URL:     url,
			SHA256:  sum(data),
			Format:  FormatBinary,
			Bins:    []string{"qbittorrent-nox"},
		})

		return err
	}

	for _, url := range []string{filepath.Join(dir, "fifo"), "/dev/zero", filepath.Join(dir, "dir")} {
		require.EqualError(t, add(url), "could not copy: "+url+": not a regular file")
	}

	require.NoError(t, add(filepath.Join(dir, "link")))
}

// A local copy fails as a copy, and stops for a run that was stopped.
func TestStore_Add_LocalFile_Errors(t *testing.T) {
	data := []byte("#!/bin/sh\n")
	a := Artifact{App: "qbittorrent", Version: "custom", URL: "/root/q", SHA256: sum(data), Format: FormatBinary, Bins: []string{"qbittorrent-nox"}}

	t.Run("cancelled", func(t *testing.T) {
		f := host.NewFake()
		require.NoError(t, f.MkdirAll("/root", 0o700))
		require.NoError(t, f.WriteFile("/root/q", data, 0o600))

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := NewStore(f, nil, testDir, testCache).Add(ctx, a)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "could not copy: /root/q")

		_, err = f.Lstat(testDir + "/qbittorrent")
		assert.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("write_fails", func(t *testing.T) {
		f := &failingCreate{Fake: host.NewFake()}
		require.NoError(t, f.MkdirAll("/root", 0o700))
		require.NoError(t, f.WriteFile("/root/q", data, 0o600))

		_, err := NewStore(f, nil, testDir, testCache).Add(t.Context(), a)
		require.ErrorIs(t, err, syscall.ENOSPC)
		require.ErrorContains(t, err, "could not copy: /root/q")
	})
}

// failingCreate fails every new file, as a full disk does.
type failingCreate struct {
	*host.Fake
}

func (f *failingCreate) CreateFile(string, io.Reader, fs.FileMode) error {
	return syscall.ENOSPC
}

func TestStore_Add_AlreadyStored(t *testing.T) {
	data := release(t)

	f := host.NewFake()
	client := &fakeHTTP{body: data}
	s := NewStore(f, client, testDir, testCache)

	a := artifact(data)

	first, err := s.Add(t.Context(), a)
	require.NoError(t, err)

	// A stored artifact needs no network, so a dead server changes nothing.
	client.err = io.ErrUnexpectedEOF

	// A run that was killed right after it unpacked left its download.
	require.NoError(t, f.WriteFile(filepath.Join(testDownloads, a.SHA256), data, 0o600))

	second, err := s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Len(t, client.requests, 1)
	assert.Empty(t, names(t, f, testDownloads))
}

// A file where a directory belongs is an error, and never a reason to go and
// download.
func TestStore_Add_InTheWay(t *testing.T) {
	data := release(t)
	a := artifact(data)

	tests := []struct {
		name    string
		file    string
		wantErr string
	}{
		{
			// A name alone does not make a stored artifact.
			name:    "artifact",
			file:    testAppDir + "/" + a.ID(),
			wantErr: "could not add artifact: autobrr 1.92.0: " + testAppDir + "/" + a.ID() + " is not a directory",
		},
		{
			name:    "app",
			file:    testAppDir,
			wantErr: "could not add artifact: autobrr 1.92.0: could not stat",
		},
		{
			name:    "downloads",
			file:    testDownloads,
			wantErr: "could not download: " + testURL + ": could not stat",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			client := &fakeHTTP{body: data}
			s := NewStore(f, client, testDir, testCache)

			require.NoError(t, f.MkdirAll(filepath.Dir(tt.file), 0o755))
			require.NoError(t, f.WriteFile(tt.file, []byte("in the way"), 0o644))

			_, err := s.Add(t.Context(), a)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Empty(t, client.requests)
		})
	}
}

// recorder keeps the calls that decide whether an artifact survives a power
// cut, in the order they came.
type recorder struct {
	*host.Fake

	calls []string
}

func (r *recorder) Sync(name string) error {
	r.calls = append(r.calls, "sync "+name)

	return r.Fake.Sync(name)
}

func (r *recorder) Rename(oldname, newname string) error {
	r.calls = append(r.calls, "rename "+oldname+" "+newname)

	return r.Fake.Rename(oldname, newname)
}

func TestStore_Add_FlushedBeforeNamed(t *testing.T) {
	data := release(t)
	a := artifact(data)

	f := &recorder{Fake: host.NewFake()}
	s := NewStore(f, &fakeHTTP{body: data}, testDir, testCache)

	dir, err := s.Add(t.Context(), a)
	require.NoError(t, err)

	// The directory gets its name once its content is on disk. The other way
	// round, a power cut leaves the name on a directory of empty files.
	download := testDownloads + "/" + a.SHA256

	assert.Equal(t, []string{
		"rename " + download + ".partial " + download,
		"sync " + dir + ".partial",
		"rename " + dir + ".partial " + dir,
	}, f.calls)
}

func TestStore_Add_SideBySide(t *testing.T) {
	f := host.NewFake()

	older := archive(t, file("autobrr", "1.91.0", 0o755), file("autobrrctl", "ctl", 0o755))
	newer := archive(t, file("autobrr", "1.92.0", 0o755), file("autobrrctl", "ctl", 0o755))

	a := artifact(older)
	a.Version = "1.91.0"

	oldDir, err := NewStore(f, &fakeHTTP{body: older}, testDir, testCache).Add(t.Context(), a)
	require.NoError(t, err)

	newDir, err := NewStore(f, &fakeHTTP{body: newer}, testDir, testCache).Add(t.Context(), artifact(newer))
	require.NoError(t, err)

	assert.Len(t, names(t, f, testAppDir), 2)

	for dir, want := range map[string]string{oldDir: "1.91.0", newDir: "1.92.0"} {
		program, err := f.ReadFile(filepath.Join(dir, "bin", "autobrr"))
		require.NoError(t, err)
		assert.Equal(t, want, string(program))
	}
}

func TestStore_Add_ChecksumMismatch(t *testing.T) {
	data := release(t)

	f := host.NewFake()
	client := &fakeHTTP{body: []byte("something else")}
	s := NewStore(f, client, testDir, testCache)

	a := artifact(data)

	_, err := s.Add(t.Context(), a)
	require.ErrorIs(t, err, ErrChecksum)
	assert.ErrorContains(t, err, testURL)
	assert.ErrorContains(t, err, "sha256 is "+sum(client.body)+", expected "+a.SHA256)

	// Nothing of it was unpacked, and the bad download is gone, so the next
	// run fetches again.
	_, err = f.Stat(testAppDir)
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.Empty(t, names(t, f, testDownloads))

	client.body = data

	_, err = s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Len(t, client.requests, 2)
}

func TestStore_Add_LeftoverDownload(t *testing.T) {
	data := release(t)
	a := artifact(data)

	t.Run("complete", func(t *testing.T) {
		f := host.NewFake()
		client := &fakeHTTP{err: io.ErrUnexpectedEOF}
		s := NewStore(f, client, testDir, testCache)

		require.NoError(t, f.MkdirAll(testDownloads, 0o755))
		require.NoError(t, f.WriteFile(filepath.Join(testDownloads, a.SHA256), data, 0o600))

		_, err := s.Add(t.Context(), a)
		require.NoError(t, err)
		assert.Empty(t, client.requests)
		assert.Empty(t, names(t, f, testDownloads))
	})

	// The name promises the right content, and the content is checked anyway.
	// A power cut leaves such a file, and the server still has the right one.
	for name, leftover := range map[string][]byte{"damaged": data[:len(data)/2], "empty": nil} {
		t.Run(name, func(t *testing.T) {
			f := host.NewFake()
			client := &fakeHTTP{body: data}
			s := NewStore(f, client, testDir, testCache)

			require.NoError(t, f.MkdirAll(testDownloads, 0o755))
			require.NoError(t, f.WriteFile(filepath.Join(testDownloads, a.SHA256), leftover, 0o600))

			_, err := s.Add(t.Context(), a)
			require.NoError(t, err)
			assert.Len(t, client.requests, 1)
			assert.Empty(t, names(t, f, testDownloads))
		})
	}

	t.Run("damaged_and_wrong_on_server", func(t *testing.T) {
		f := host.NewFake()
		client := &fakeHTTP{body: []byte("something else")}
		s := NewStore(f, client, testDir, testCache)

		require.NoError(t, f.MkdirAll(testDownloads, 0o755))
		require.NoError(t, f.WriteFile(filepath.Join(testDownloads, a.SHA256), data[:len(data)/2], 0o600))

		_, err := s.Add(t.Context(), a)
		require.ErrorIs(t, err, ErrChecksum)
		assert.ErrorContains(t, err, "sha256 is "+sum(client.body))
		assert.Len(t, client.requests, 1)
		assert.Empty(t, names(t, f, testDownloads))
	})

	t.Run("half_downloaded", func(t *testing.T) {
		f := host.NewFake()
		client := &fakeHTTP{body: data}
		s := NewStore(f, client, testDir, testCache)

		require.NoError(t, f.MkdirAll(testDownloads, 0o755))
		require.NoError(t, f.WriteFile(filepath.Join(testDownloads, a.SHA256+".partial"), data[:len(data)/2], 0o600))

		_, err := s.Add(t.Context(), a)
		require.NoError(t, err)
		assert.Len(t, client.requests, 1)
		assert.Empty(t, names(t, f, testDownloads))
	})
}

func TestStore_Add_LeftoverDirectory(t *testing.T) {
	data := release(t)
	a := artifact(data)

	f := host.NewFake()
	s := NewStore(f, &fakeHTTP{body: data}, testDir, testCache)

	// A run that was killed while it unpacked.
	partial := s.Dir(a) + ".partial"
	require.NoError(t, f.MkdirAll(filepath.Join(partial, "files"), 0o755))
	require.NoError(t, f.WriteFile(filepath.Join(partial, "files", "autobrr"), []byte("half"), 0o755))
	require.NoError(t, f.WriteFile(filepath.Join(partial, "files", "stale"), []byte("stale"), 0o644))

	got, err := s.Add(t.Context(), a)
	require.NoError(t, err)

	assert.Equal(t, map[string]string{
		"bin":              "dir 0755",
		"bin/autobrr":      "link ../files/autobrr",
		"bin/autobrrctl":   "link ../files/autobrrctl",
		"files":            "dir 0755",
		"files/LICENSE":    "file 0644 license",
		"files/README.md":  "file 0644 readme",
		"files/autobrr":    "file 0755 autobrr program",
		"files/autobrrctl": "file 0755 autobrrctl program",
	}, tree(t, f, got))
	assert.Equal(t, []string{a.ID()}, names(t, f, testAppDir))
}

func TestStore_Add_DownloadErrors(t *testing.T) {
	data := release(t)

	tests := []struct {
		name    string
		client  *fakeHTTP
		wantErr string
		wantIs  error
		// wantRequests is one for an answer a retry cannot change, and
		// every attempt for a failure of the network.
		wantRequests int
	}{
		{
			name:         "not_found",
			client:       &fakeHTTP{status: http.StatusNotFound, body: []byte("Not Found")},
			wantErr:      "could not download: " + testURL + ": the server answered 404 Not Found",
			wantRequests: 1,
		},
		{
			name:         "no_connection",
			client:       &fakeHTTP{err: io.ErrUnexpectedEOF},
			wantErr:      "gave up after 5 attempts: could not download: " + testURL + ": unexpected EOF",
			wantIs:       io.ErrUnexpectedEOF,
			wantRequests: downloadAttempts,
		},
		{
			name:         "dropped_connection",
			client:       &fakeHTTP{body: data[:len(data)/2], bodyErr: io.ErrUnexpectedEOF},
			wantErr:      "could not download: " + testURL,
			wantIs:       io.ErrUnexpectedEOF,
			wantRequests: downloadAttempts,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The pauses between attempts pass at once in the bubble.
			synctest.Test(t, func(t *testing.T) {
				f := host.NewFake()
				s := NewStore(f, tt.client, testDir, testCache)

				_, err := s.Add(t.Context(), artifact(data))
				require.ErrorContains(t, err, tt.wantErr)

				if tt.wantIs != nil {
					require.ErrorIs(t, err, tt.wantIs)
				}

				assert.Len(t, tt.client.requests, tt.wantRequests)

				// Nothing is left that a later run could take for the download.
				if _, err := f.Stat(testDownloads); err == nil {
					assert.Empty(t, names(t, f, testDownloads))
				}

				_, err = f.Stat(testAppDir)
				assert.ErrorIs(t, err, fs.ErrNotExist)
			})
		})
	}
}

// A download that fails for want of the machine's CA certificates says
// which package holds them. One that fails on a server nobody vouches for,
// on a machine that has them, says nothing of the package.
func TestStore_Add_NoCACertificates(t *testing.T) {
	data := release(t)

	tests := []struct {
		name   string
		err    error
		bundle bool
		want   bool
	}{
		{name: "unknown_authority", err: x509.UnknownAuthorityError{}, want: true},
		{name: "no_system_roots", err: x509.SystemRootsError{}, want: true},
		{name: "unknown_authority_with_bundle", err: x509.UnknownAuthorityError{}, bundle: true},
		{name: "other_error", err: io.ErrUnexpectedEOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()

			if tt.bundle {
				require.NoError(t, f.MkdirAll("/etc/ssl/certs", 0o755))
				require.NoError(t, f.WriteFile(caBundle, []byte("certificates"), 0o644))
			}

			client := &fakeHTTP{err: tt.err}
			s := NewStore(f, client, testDir, testCache)

			var err error

			// other_error is retried, and the pauses pass at once in the
			// bubble.
			synctest.Test(t, func(t *testing.T) {
				_, err = s.Add(t.Context(), artifact(data))
			})
			require.ErrorIs(t, err, tt.err)

			// A certificate is the same on the next try.
			if !errors.Is(tt.err, io.ErrUnexpectedEOF) {
				assert.Len(t, client.requests, 1)
			}

			hint := "the machine has no CA certificates to check the server against, which the ca-certificates package installs"
			if tt.want {
				require.ErrorContains(t, err, "could not download: "+testURL+": "+hint)
			} else {
				require.NotContains(t, err.Error(), hint)
			}
		})
	}
}

func TestStore_Add_Canceled(t *testing.T) {
	data := release(t)
	a := artifact(data)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	t.Run("before_download", func(t *testing.T) {
		s := NewStore(host.NewFake(), &fakeHTTP{body: data}, testDir, testCache)

		_, err := s.Add(ctx, a)
		assert.ErrorIs(t, err, context.Canceled)
	})

	// With the download at hand nothing asks the network, which is where a
	// cancel would otherwise show.
	t.Run("before_unpack", func(t *testing.T) {
		f := host.NewFake()
		client := &fakeHTTP{body: data}
		s := NewStore(f, client, testDir, testCache)

		require.NoError(t, f.MkdirAll(testDownloads, 0o755))
		require.NoError(t, f.WriteFile(filepath.Join(testDownloads, a.SHA256), data, 0o600))

		_, err := s.Add(ctx, a)
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, client.requests)
		assert.Empty(t, names(t, f, testAppDir))
	})
}

func TestStore_Add_Stall(t *testing.T) {
	data := release(t)

	tests := []struct {
		name   string
		client *fakeHTTP
	}{
		{name: "no_answer", client: &fakeHTTP{silent: true}},
		{name: "silent_body", client: &fakeHTTP{body: data[:len(data)/2], hang: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := host.NewFake()
				s := NewStore(f, tt.client, testDir, testCache)

				start := time.Now()

				_, err := s.Add(t.Context(), artifact(data))
				require.ErrorContains(t, err, "could not download: "+testURL+": the server sent nothing for 2m0s")
				// Nobody stopped the run, and the error must not say so.
				require.NotErrorIs(t, err, context.Canceled)
				assert.Equal(t, stallTimeout, time.Since(start))

				if _, err := f.Stat(testDownloads); err == nil {
					assert.Empty(t, names(t, f, testDownloads))
				}
			})
		})
	}

	// A download may take as long as it needs while something keeps arriving.
	t.Run("slow_body", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			client := &fakeHTTP{body: data, pace: stallTimeout - time.Second}
			s := NewStore(host.NewFake(), client, testDir, testCache)

			start := time.Now()

			_, err := s.Add(t.Context(), artifact(data))
			require.NoError(t, err)
			assert.Greater(t, time.Since(start), 2*stallTimeout)
		})
	})
}

func TestStore_Add_UnsafeArchive(t *testing.T) {
	tests := []struct {
		name    string
		entries []entry
		wantErr string
	}{
		{
			name:    "parent_path",
			entries: []entry{file("../evil", "x", 0o644)},
			wantErr: "entry '../evil': the path leads out of the archive",
		},
		{
			name:    "parent_path_inside",
			entries: []entry{file("docs/../../evil", "x", 0o644)},
			wantErr: "entry 'docs/../../evil': the path leads out of the archive",
		},
		{
			name:    "absolute_path",
			entries: []entry{file("/etc/cron.d/evil", "x", 0o644)},
			wantErr: "entry '/etc/cron.d/evil': the path leads out of the archive",
		},
		{
			name:    "absolute_symlink",
			entries: []entry{link("passwd", "/etc/passwd")},
			wantErr: "entry 'passwd': the symlink points out of the archive, at '/etc/passwd'",
		},
		{
			name:    "parent_symlink",
			entries: []entry{link("docs/up", "../..")},
			wantErr: "entry 'docs/up': the symlink points out of the archive, at '../..'",
		},
		{
			name:    "empty_symlink",
			entries: []entry{link("nothing", "")},
			wantErr: "entry 'nothing': the symlink points out of the archive, at ''",
		},
		{
			// Each link stays inside on its own. Together they lead out.
			name:    "symlink_through_symlink",
			entries: []entry{link("d", "."), link("d/up", "..")},
			wantErr: "entry 'd/up': the path goes through the symlink 'd'",
		},
		{
			// Each target stays inside when it is read as text. Followed,
			// `up` is the directory above the archive.
			name:    "symlink_chain",
			entries: []entry{link("here", "."), link("up", "here/..")},
			wantErr: "entry 'up': the symlink points out of the archive, at 'here/..'",
		},
		{
			// The link that makes `up` lead out comes after it.
			name:    "symlink_chain_backwards",
			entries: []entry{link("up", "here/.."), link("here", ".")},
			wantErr: "entry 'up': the symlink points out of the archive, at 'here/..'",
		},
		{
			name:    "symlink_chain_deep",
			entries: []entry{dir("docs/", 0o755), link("docs/here", "."), link("docs/up", "here/.."), link("docs/out", "up/..")},
			wantErr: "entry 'docs/out': the symlink points out of the archive, at 'up/..'",
		},
		{
			name:    "symlink_loop",
			entries: []entry{link("a", "b"), link("b", "a")},
			wantErr: "entry 'a': the symlink goes through more than 40 symlinks",
		},
		{
			name:    "file_through_symlink",
			entries: []entry{dir("real/", 0o755), link("alias", "real"), file("alias/evil", "x", 0o644)},
			wantErr: "entry 'alias/evil': the path goes through the symlink 'alias'",
		},
		{
			name:    "file_deep_through_symlink",
			entries: []entry{dir("real/", 0o755), link("alias", "real"), file("alias/a/b/evil", "x", 0o644)},
			wantErr: "entry 'alias/a/b/evil': the path goes through the symlink 'alias'",
		},
		{
			// Read as text both targets stay inside, yet `up` ends above the root.
			name:    "file_through_symlink_chain",
			entries: []entry{link("here", "."), link("up", "here/.."), file("up/evil", "x", 0o644)},
			wantErr: "entry 'up/evil': the path goes through the symlink 'up'",
		},
		{
			name:    "file_over_symlink",
			entries: []entry{file("autobrr", "x", 0o755), link("alias", "autobrr"), file("alias", "y", 0o644)},
			wantErr: "entry 'alias': could not create file: " + testAppDir,
		},
		{
			name:    "same_file_twice",
			entries: []entry{file("autobrr", "x", 0o755), file("autobrr", "y", 0o755)},
			wantErr: "file exists",
		},
		{
			name:    "hard_link",
			entries: []entry{file("autobrr", "x", 0o755), special("copy", tar.TypeLink)},
			wantErr: "entry 'copy': unsupported type '1'",
		},
		{
			name:    "device",
			entries: []entry{special("null", tar.TypeChar)},
			wantErr: "entry 'null': unsupported type '3'",
		},
		{
			name:    "fifo",
			entries: []entry{special("pipe", tar.TypeFifo)},
			wantErr: "entry 'pipe': unsupported type '6'",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := archive(t, tt.entries...)

			f := host.NewFake()
			s := NewStore(f, &fakeHTTP{body: data}, testDir, testCache)

			a := artifact(data)
			a.Bins = nil

			_, err := s.Add(t.Context(), a)
			require.ErrorContains(t, err, "could not unpack: "+testURL)
			require.ErrorContains(t, err, tt.wantErr)

			// The half-built directory is gone, and nothing was written
			// anywhere but below the store and the cache.
			assert.Empty(t, names(t, f, testAppDir))
			assert.Equal(t, []string{"opt", "var"}, names(t, f, "/"))
			assert.Equal(t, []string{"store"}, names(t, f, "/opt/brrito"))
		})
	}
}

func TestStore_Add_BrokenArchive(t *testing.T) {
	data := release(t)

	tests := []struct {
		name string
		data []byte
	}{
		{name: "not_gzip", data: []byte("<html>rate limited</html>")},
		{name: "cut_short", data: data[:len(data)/2]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			s := NewStore(f, &fakeHTTP{body: tt.data}, testDir, testCache)

			// The hash matches, so this is what was pinned, broken as it is.
			_, err := s.Add(t.Context(), artifact(tt.data))
			require.ErrorContains(t, err, "could not unpack: "+testURL)

			assert.Empty(t, names(t, f, testAppDir))
		})
	}
}

func TestStore_Add_Bins(t *testing.T) {
	data := archive(t,
		file("autobrr", "autobrr program", 0o755),
		file("notes", "notes", 0o644),
		dir("docs/", 0o755),
		link("launcher", "autobrr"),
		link("reader", "notes"),
	)

	tests := []struct {
		name    string
		bins    []string
		wantErr string
	}{
		{name: "none", bins: nil},
		{name: "through_symlink", bins: []string{"launcher"}},
		{name: "missing", bins: []string{"autobrrctl"}, wantErr: "the download has no file 'autobrrctl'"},
		{name: "directory", bins: []string{"docs"}, wantErr: "bin 'docs' is a directory in the download"},
		// A file named as a bin is made executable. One behind a link is not.
		{name: "made_executable", bins: []string{"notes"}},
		{name: "not_executable", bins: []string{"reader"}, wantErr: "bin 'reader' leads to a file that is not executable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			s := NewStore(f, &fakeHTTP{body: data}, testDir, testCache)

			a := artifact(data)
			a.Bins = tt.bins

			got, err := s.Add(t.Context(), a)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Empty(t, names(t, f, testAppDir))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.bins, names(t, f, filepath.Join(got, "bin")))
		})
	}
}

func TestStore_Add_InvalidArtifact(t *testing.T) {
	data := release(t)

	tests := []struct {
		name    string
		change  func(a *Artifact)
		wantErr string
	}{
		{name: "app_empty", change: func(a *Artifact) { a.App = "" }, wantErr: "app '' is not a recipe name"},
		{name: "app_with_path", change: func(a *Artifact) { a.App = "../autobrr" }, wantErr: "is not a recipe name"},
		{name: "version_empty", change: func(a *Artifact) { a.Version = "" }, wantErr: "version ''"},
		{name: "version_with_path", change: func(a *Artifact) { a.Version = "1.0/../.." }, wantErr: "version '1.0/../..'"},
		{name: "version_dots", change: func(a *Artifact) { a.Version = ".." }, wantErr: "version '..'"},
		{name: "sha256_uppercase", change: func(a *Artifact) { a.SHA256 = strings.ToUpper(a.SHA256) }, wantErr: "sha256 must be 64 lowercase hex characters"},
		{name: "sha256_short", change: func(a *Artifact) { a.SHA256 = a.SHA256[:40] }, wantErr: "sha256 must be 64 lowercase hex characters"},
		{name: "format_empty", change: func(a *Artifact) { a.Format = "" }, wantErr: "unknown format '': must be tar.gz, tar.xz or binary"},
		{name: "format_zip", change: func(a *Artifact) { a.Format = "zip" }, wantErr: "unknown format 'zip'"},
		{name: "binary_two_bins", change: func(a *Artifact) { a.Format = FormatBinary }, wantErr: "a binary download has one bin, the file name it gets: [autobrr autobrrctl]"},
		{name: "binary_bin_in_a_directory", change: func(a *Artifact) { a.Format, a.Bins = FormatBinary, []string{"bin/autobrr"} }, wantErr: "a binary download has one bin"},
		{name: "binary_no_bin", change: func(a *Artifact) { a.Format, a.Bins = FormatBinary, nil }, wantErr: "a binary download has one bin"},
		{name: "bin_parent", change: func(a *Artifact) { a.Bins = []string{"../sh"} }, wantErr: "bin '../sh' must be a plain path"},
		{name: "bin_absolute", change: func(a *Artifact) { a.Bins = []string{"/bin/sh"} }, wantErr: "bin '/bin/sh' must be a plain path"},
		{name: "bin_unclean", change: func(a *Artifact) { a.Bins = []string{"./autobrr"} }, wantErr: "bin './autobrr' must be a plain path"},
		{name: "bin_root", change: func(a *Artifact) { a.Bins = []string{"."} }, wantErr: "bin '.' must be a plain path"},
		{name: "bin_line_break", change: func(a *Artifact) { a.Bins = []string{"auto\nbrr"} }, wantErr: "must be a plain path"},
		{name: "bin_same_name", change: func(a *Artifact) { a.Bins = []string{"autobrr", "tools/autobrr"} }, wantErr: "two bins are named 'autobrr'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			client := &fakeHTTP{body: data}
			s := NewStore(f, client, testDir, testCache)

			a := artifact(data)
			tt.change(&a)

			_, err := s.Add(t.Context(), a)
			require.ErrorContains(t, err, "could not add artifact")
			require.ErrorContains(t, err, tt.wantErr)

			assert.Empty(t, client.requests)
			assert.Empty(t, names(t, f, "/"))
		})
	}
}

// The format comes from the recipe and not from the URL, so a download can
// come from a URL that ends in anything.
func TestStore_Add_URLSaysNothingOfTheFormat(t *testing.T) {
	data := release(t)

	for _, rawURL := range []string{
		"https://example.com/autobrr.tgz",
		"https://example.com/autobrr.tar.gz?token=abc",
		"https://example.com/download?id=1",
		"https://example.com/autobrr.zip",
	} {
		a := artifact(data)
		a.URL = rawURL

		_, err := NewStore(host.NewFake(), &fakeHTTP{body: data}, testDir, testCache).Add(t.Context(), a)
		assert.NoError(t, err, rawURL)
	}
}

// TestStore_Add_Local runs the store against a real file system and a real
// server, and then runs what it unpacked.
func TestStore_Add_Local(t *testing.T) {
	data := archive(t,
		// Without the executable bit, so the run below proves the bin rule.
		file("tools/hello", "#!/bin/sh\necho hello\n", 0o644),
		file("README.md", "readme", 0o600),
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(data)
	}))
	defer server.Close()

	root := t.TempDir()
	h := host.NewLocal()
	s := NewStore(h, server.Client(), filepath.Join(root, "store"), filepath.Join(root, "cache"))

	a := Artifact{
		App:     "hello",
		Version: "1.0.0",
		URL:     server.URL + "/hello_1.0.0_linux_x86_64.tar.gz",
		SHA256:  sum(data),
		Format:  FormatTarGz,
		Bins:    []string{"tools/hello"},
	}

	got, err := s.Add(t.Context(), a)
	require.NoError(t, err)

	assert.Equal(t, map[string]string{
		"bin":               "dir 0755",
		"bin/hello":         "link ../files/tools/hello",
		"files":             "dir 0755",
		"files/README.md":   "file 0644 readme",
		"files/tools":       "dir 0755",
		"files/tools/hello": "file 0755 #!/bin/sh\necho hello\n",
	}, tree(t, h, got))

	res, err := h.Run(t.Context(), host.Command{Name: filepath.Join(got, "bin", "hello")})
	require.NoError(t, err)
	assert.Equal(t, "hello\n", res.Stdout)

	assert.Equal(t, []string{a.ID()}, names(t, h, filepath.Dir(got)))
	assert.Empty(t, names(t, h, filepath.Join(root, "cache", "downloads")))

	// A second Add finds it and leaves it alone.
	server.Close()

	again, err := s.Add(t.Context(), a)
	require.NoError(t, err)
	assert.Equal(t, got, again)
}

// A server may mark a .tar.gz as gzip content. The client must not unpack it
// on the way, as the sha256 is of the file.
func TestStore_Add_Local_ContentEncoding(t *testing.T) {
	data := release(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(data)
	}))
	defer server.Close()

	root := t.TempDir()
	s := NewStore(host.NewLocal(), server.Client(), filepath.Join(root, "store"), filepath.Join(root, "cache"))

	a := artifact(data)
	a.URL = server.URL + "/autobrr_1.92.0_linux_x86_64.tar.gz"

	_, err := s.Add(t.Context(), a)
	assert.NoError(t, err)
}
