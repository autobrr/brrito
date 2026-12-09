package store

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/autobrr/bale/internal/buildinfo"
	"github.com/autobrr/bale/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testDir   = "/opt/bale/store"
	testCache = "/var/lib/bale/cache"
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

	requests []*http.Request
}

func (f *fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, req)

	if err := cmp.Or(req.Context().Err(), f.err); err != nil {
		return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: err}
	}

	var body io.Reader = bytes.NewReader(f.body)
	if f.bodyErr != nil {
		body = io.MultiReader(body, iotest.ErrReader(f.bodyErr))
	}

	status := cmp.Or(f.status, http.StatusOK)

	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:       io.NopCloser(body),
	}, nil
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
		Bins:    []string{"autobrr", "autobrrctl"},
	}

	// State files and `current` links hold this name, so how it is derived
	// is a contract with every later bale and is pinned here.
	assert.Equal(t, "1.92.0-9108f28d39fa", a.ID())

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
	assert.Equal(t, "bale/"+buildinfo.Version, client.requests[0].Header.Get("User-Agent"))
}

func TestStore_Add_AlreadyStored(t *testing.T) {
	data := release(t)

	f := host.NewFake()
	client := &fakeHTTP{body: data}
	s := NewStore(f, client, testDir, testCache)

	first, err := s.Add(t.Context(), artifact(data))
	require.NoError(t, err)

	// A stored artifact needs no network, so a dead server changes nothing.
	client.err = io.ErrUnexpectedEOF

	second, err := s.Add(t.Context(), artifact(data))
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Len(t, client.requests, 1)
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

	t.Run("damaged", func(t *testing.T) {
		f := host.NewFake()
		client := &fakeHTTP{body: data}
		s := NewStore(f, client, testDir, testCache)

		require.NoError(t, f.MkdirAll(testDownloads, 0o755))
		require.NoError(t, f.WriteFile(filepath.Join(testDownloads, a.SHA256), data[:len(data)/2], 0o600))

		// The name promises the right content, and the content is checked anyway.
		_, err := s.Add(t.Context(), a)
		require.ErrorIs(t, err, ErrChecksum)
		assert.Empty(t, client.requests)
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
	}{
		{
			name:    "not_found",
			client:  &fakeHTTP{status: http.StatusNotFound, body: []byte("Not Found")},
			wantErr: "could not download: " + testURL + ": the server answered 404 Not Found",
		},
		{
			name:    "no_connection",
			client:  &fakeHTTP{err: io.ErrUnexpectedEOF},
			wantErr: "could not download: " + testURL + ": unexpected EOF",
			wantIs:  io.ErrUnexpectedEOF,
		},
		{
			name:    "dropped_connection",
			client:  &fakeHTTP{body: data[:len(data)/2], bodyErr: io.ErrUnexpectedEOF},
			wantErr: "could not download: " + testURL,
			wantIs:  io.ErrUnexpectedEOF,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			s := NewStore(f, tt.client, testDir, testCache)

			_, err := s.Add(t.Context(), artifact(data))
			require.ErrorContains(t, err, tt.wantErr)

			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}

			// Nothing is left that a later run could take for the download.
			if _, err := f.Stat(testDownloads); err == nil {
				assert.Empty(t, names(t, f, testDownloads))
			}

			_, err = f.Stat(testAppDir)
			assert.ErrorIs(t, err, fs.ErrNotExist)
		})
	}
}

func TestStore_Add_Canceled(t *testing.T) {
	data := release(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	s := NewStore(host.NewFake(), &fakeHTTP{body: data}, testDir, testCache)

	_, err := s.Add(ctx, artifact(data))
	assert.ErrorIs(t, err, context.Canceled)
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
			assert.Equal(t, []string{"store"}, names(t, f, "/opt/bale"))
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
		dir("docs/", 0o755),
		link("launcher", "autobrr"),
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
		{name: "format_zip", change: func(a *Artifact) { a.URL = "https://example.com/autobrr.zip" }, wantErr: "is not a .tar.gz or .tgz"},
		{name: "format_none", change: func(a *Artifact) { a.URL = "https://example.com/autobrr" }, wantErr: "is not a .tar.gz or .tgz"},
		{name: "bin_parent", change: func(a *Artifact) { a.Bins = []string{"../sh"} }, wantErr: "bin '../sh' must be a plain path"},
		{name: "bin_absolute", change: func(a *Artifact) { a.Bins = []string{"/bin/sh"} }, wantErr: "bin '/bin/sh' must be a plain path"},
		{name: "bin_unclean", change: func(a *Artifact) { a.Bins = []string{"./autobrr"} }, wantErr: "bin './autobrr' must be a plain path"},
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

func TestStore_Add_Formats(t *testing.T) {
	data := release(t)

	// The format is read from the path, whatever follows it.
	for _, rawURL := range []string{
		"https://example.com/autobrr.tgz",
		"https://example.com/autobrr.tar.gz?token=abc",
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
