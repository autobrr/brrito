package store

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/ulikunitz/xz"
)

const (
	testSourceURL = "https://example.com/demo-1.0.tar.gz"
	testSources   = testCache + "/sources"
	testWork      = testCache + "/build/tree/src/demo"
	testOut       = testCache + "/build/tree/out"

	// demo-1.0/main.c, as tar -cjf wrote it. Go compresses no bzip2.
	testBzip2 = "QlpoOTFBWSZTWQ71oeQAAJ97hMqQAEBAY/+IIIBuI58KAACACDAAtaCVBCbRpDJgaNRoxN6glKaAaGgAAAAJVNPU0GgAAAAH3JiyqZwdRAFvoIiFVbT6wgI21DwMGhEBQLWcsGmwz8urm3OXXcgNeU1jAICwD387gRdPEeKR0W1oIZKIrlQIt0YGogxgjY2HRYTdY/WEMNySvXgmcp4jQcDidPBwMJQig+xBKCgUoOhdyRThQkA71oeQ"
)

func hardLink(name, target string) entry {
	return entry{header: tar.Header{Typeflag: tar.TypeLink, Name: name, Linkname: target, Mode: 0o644}}
}

// rawTar builds a tar with no compression, as archive builds a tar.gz.
func rawTar(t *testing.T, entries ...entry) []byte {
	t.Helper()

	var buf bytes.Buffer

	tw := tar.NewWriter(&buf)

	for _, e := range entries {
		require.NoError(t, tw.WriteHeader(&e.header))

		_, err := tw.Write([]byte(e.body))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())

	return buf.Bytes()
}

func source(data []byte) Source {
	return Source{URL: testSourceURL, SHA256: sum(data), Compression: CompressionGzip}
}

func TestStore_Unpack(t *testing.T) {
	data := archive(t,
		entry{header: tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "abc"}}},
		dir("demo-1.0/", 0o700),
		file("demo-1.0/configure", "configure", 0o755),
		file("demo-1.0/src/main.c", "main", 0o600),
		file("demo-1.0/src/setuid", "setuid", 0o4755),
		link("demo-1.0/src/latest.c", "main.c"),
		link("demo-1.0/top", "."),
		// A hard link becomes a file of its own, with the mode of the file
		// it names.
		hardLink("demo-1.0/src/copy.c", "demo-1.0/src/main.c"),
		hardLink("demo-1.0/configure.sh", "demo-1.0/configure"),
	)

	f := host.NewFake()
	client := &fakeHTTP{body: data}
	s := NewStore(f, client, testDir, testCache)

	require.NoError(t, s.Unpack(t.Context(), source(data), testWork))

	assert.Equal(t, map[string]string{
		"configure":    "file 0755 configure",
		"configure.sh": "file 0755 configure",
		"src":          "dir 0755",
		"src/copy.c":   "file 0644 main",
		"src/latest.c": "link main.c",
		"src/main.c":   "file 0644 main",
		"src/setuid":   "file 0755 setuid",
		"top":          "link .",
	}, tree(t, f, testWork))

	// The tarball stays for the next build of the same sources, which
	// checks it again and asks no server.
	assert.Equal(t, []string{sum(data)}, names(t, f, testSources))

	require.NoError(t, f.RemoveAll(testWork))
	require.NoError(t, s.Unpack(t.Context(), source(data), testWork))
	assert.Len(t, client.requests, 1)

	// One that changed on disk is fetched again.
	require.NoError(t, f.RemoveAll(testWork))
	require.NoError(t, f.WriteFile(filepath.Join(testSources, sum(data)), []byte("cut short"), 0o600))
	require.NoError(t, s.Unpack(t.Context(), source(data), testWork))
	assert.Len(t, client.requests, 2)
}

// A source that is no tarball goes into its directory as the one file it
// is, under the name the lock gives it.
func TestStore_Unpack_File(t *testing.T) {
	const name = "demo-1.0-py3-none-any.whl"

	data := []byte("PK\x03\x04 a wheel")

	f := host.NewFake()
	client := &fakeHTTP{body: data}
	s := NewStore(f, client, testDir, testCache)

	src := Source{URL: "https://example.com/" + name, SHA256: sum(data), File: name}
	require.NoError(t, s.Unpack(t.Context(), src, testWork))

	assert.Equal(t, map[string]string{name: "file 0644 " + string(data)}, tree(t, f, testWork))
	assert.Equal(t, []string{sum(data)}, names(t, f, testSources))

	// The cache has it for the next build, as it has a tarball.
	require.NoError(t, f.RemoveAll(testWork))
	require.NoError(t, s.Unpack(t.Context(), src, testWork))
	assert.Len(t, client.requests, 1)

	for _, bad := range []string{"../" + name, "a/" + name, "..", "."} {
		require.NoError(t, f.RemoveAll(testWork))

		src.File = bad
		assert.ErrorContains(t, s.Unpack(t.Context(), src, testWork), "is no file name", bad)
	}
}

func TestStore_Unpack_Compression(t *testing.T) {
	entries := []entry{dir("./", 0o755), dir("./demo-1.0/", 0o755), file("./demo-1.0/main.c", "int main(void) { return 0; }\n", 0o644)}

	var xzData bytes.Buffer

	xw, err := xz.NewWriter(&xzData)
	require.NoError(t, err)

	_, err = xw.Write(rawTar(t, entries...))
	require.NoError(t, err)
	require.NoError(t, xw.Close())

	bz, err := base64.StdEncoding.DecodeString(testBzip2)
	require.NoError(t, err)

	tests := []struct {
		compression string
		data        []byte
	}{
		{CompressionGzip, archive(t, entries...)},
		{CompressionXz, xzData.Bytes()},
		{CompressionBzip2, bz},
	}

	for _, tt := range tests {
		t.Run(tt.compression, func(t *testing.T) {
			f := host.NewFake()
			s := NewStore(f, &fakeHTTP{body: tt.data}, testDir, testCache)

			src := Source{URL: "https://example.com/demo.tar." + tt.compression, SHA256: sum(tt.data), Compression: tt.compression}

			require.NoError(t, s.Unpack(t.Context(), src, testWork))
			assert.Equal(t, map[string]string{"main.c": "file 0644 int main(void) { return 0; }\n"}, tree(t, f, testWork))
		})
	}

	t.Run("wrong", func(t *testing.T) {
		data := archive(t, entries...)
		s := NewStore(host.NewFake(), &fakeHTTP{body: data}, testDir, testCache)

		src := source(data)
		src.Compression = CompressionXz
		require.ErrorContains(t, s.Unpack(t.Context(), src, testWork), "could not read archive")

		src.Compression = "zip"
		require.ErrorContains(t, s.Unpack(t.Context(), src, testWork), "unknown compression 'zip'")
	})
}

func TestStore_Unpack_Refused(t *testing.T) {
	tests := []struct {
		name    string
		entries []entry
		want    string
	}{
		{"empty", nil, "the archive is empty"},
		{"file_at_top", []entry{file("README", "x", 0o644)}, "the entry is not in a directory"},
		{"file_beside_directory", []entry{file("demo/a", "x", 0o644), file("README", "x", 0o644)}, "the entry is not in a directory"},
		{"symlink_at_top", []entry{link("demo", "/etc")}, "the entry is not in a directory"},
		{"two_directories", []entry{file("demo/a", "x", 0o644), file("other/a", "x", 0o644)}, "more than one directory at its top, 'demo' and 'other'"},
		{"leads_out", []entry{file("demo/../../etc/passwd", "x", 0o644)}, "the path leads out of the archive"},
		{"absolute", []entry{file("/etc/passwd", "x", 0o644)}, "the path leads out of the archive"},
		{"symlink_absolute", []entry{link("demo/etc", "/etc")}, "the symlink points out of the archive, at '/etc'"},
		// The directory that was stripped is no way back in.
		{"symlink_through_top", []entry{file("demo/a", "x", 0o644), link("demo/b", "../demo/a")}, "the symlink points out of the archive"},
		{"through_symlink", []entry{link("demo/sub", "."), file("demo/sub/a", "x", 0o644)}, "goes through the symlink 'sub'"},
		{"device", []entry{special("demo/null", tar.TypeChar)}, "unsupported type '3'"},
		{"fifo", []entry{special("demo/pipe", tar.TypeFifo)}, "unsupported type '6'"},
		{"hard_link_out", []entry{hardLink("demo/a", "../../etc/shadow")}, "the path leads out of the archive"},
		{"hard_link_absolute", []entry{hardLink("demo/a", "/etc/shadow")}, "the path leads out of the archive"},
		{"hard_link_other_top", []entry{file("demo/a", "x", 0o644), hardLink("demo/b", "other/a")}, "more than one directory at its top"},
		{"hard_link_missing", []entry{hardLink("demo/a", "demo/later"), file("demo/later", "x", 0o644)}, "no file the archive holds before it"},
		{"hard_link_to_directory", []entry{dir("demo/sub/", 0o755), hardLink("demo/a", "demo/sub")}, "no file the archive holds before it"},
		{"hard_link_to_symlink", []entry{link("demo/l", "a"), hardLink("demo/b", "demo/l")}, "hard link to the symlink 'demo/l'"},
		{"hard_link_through_symlink", []entry{file("demo/d/a", "x", 0o644), link("demo/l", "d"), hardLink("demo/b", "demo/l/a")}, "goes through the symlink"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := archive(t, tt.entries...)
			f := host.NewFake()
			require.NoError(t, f.MkdirAll("/etc", 0o755))
			require.NoError(t, f.WriteFile("/etc/shadow", []byte("secret"), 0o600))

			s := NewStore(f, &fakeHTTP{body: data}, testDir, testCache)

			err := s.Unpack(t.Context(), source(data), testWork)
			require.ErrorContains(t, err, tt.want)
			require.ErrorContains(t, err, "could not unpack source: "+testSourceURL)

			// Nothing of the machine's was read into the tree.
			for name, entry := range treeOrNone(t, f, testWork) {
				assert.NotContains(t, entry, "secret", name)
			}
		})
	}
}

// treeOrNone is tree for a directory that may not be there.
func treeOrNone(t *testing.T, f *host.Fake, dir string) map[string]string {
	t.Helper()

	if _, err := f.Stat(dir); err != nil {
		return nil
	}

	return tree(t, f, dir)
}

func TestStore_Unpack_Errors(t *testing.T) {
	data := archive(t, file("demo/a", "x", 0o644))

	t.Run("checksum", func(t *testing.T) {
		f := host.NewFake()
		s := NewStore(f, &fakeHTTP{body: []byte("tampered")}, testDir, testCache)

		err := s.Unpack(t.Context(), source(data), testWork)
		require.ErrorIs(t, err, ErrChecksum)

		_, err = f.Stat(testWork)
		require.ErrorIs(t, err, os.ErrNotExist)
		assert.Empty(t, names(t, f, testSources))
	})

	t.Run("sha256", func(t *testing.T) {
		s := NewStore(host.NewFake(), &fakeHTTP{body: data}, testDir, testCache)

		err := s.Unpack(t.Context(), Source{URL: testSourceURL, SHA256: "../../etc", Compression: CompressionGzip}, testWork)
		require.ErrorContains(t, err, "sha256 must be 64 lowercase hex characters")
	})

	t.Run("directory_there", func(t *testing.T) {
		f := host.NewFake()
		require.NoError(t, f.MkdirAll(testWork, 0o755))

		client := &fakeHTTP{body: data}
		s := NewStore(f, client, testDir, testCache)

		require.ErrorContains(t, s.Unpack(t.Context(), source(data), testWork), "is there already")
		assert.Empty(t, client.requests)
	})

	t.Run("canceled", func(t *testing.T) {
		f := host.NewFake()
		require.NoError(t, f.MkdirAll(testSources, 0o755))
		require.NoError(t, f.WriteFile(filepath.Join(testSources, sum(data)), data, 0o600))

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		s := NewStore(f, &fakeHTTP{body: data}, testDir, testCache)
		require.ErrorIs(t, s.Unpack(ctx, source(data), testWork), context.Canceled)
	})
}

func testBuild() Build {
	return Build{App: "demo", Version: "1.0.0", Hash: strings.Repeat("ab", 32), Bins: []string{"bin/demo", "libexec/helper"}}
}

// built fills a fake with what a build's script installed.
func built(t *testing.T, f *host.Fake) {
	t.Helper()

	require.NoError(t, f.MkdirAll(testOut+"/bin", 0o755))
	require.NoError(t, f.MkdirAll(testOut+"/libexec", 0o700))
	require.NoError(t, f.MkdirAll(testOut+"/share/demo", 0o755))
	require.NoError(t, f.WriteFile(testOut+"/bin/demo", []byte("demo program"), 0o755))
	// No executable bit, as install -m 644 leaves.
	require.NoError(t, f.WriteFile(testOut+"/libexec/helper", []byte("helper program"), 0o644))
	require.NoError(t, f.WriteFile(testOut+"/share/demo/data", []byte("data"), 0o600))
	require.NoError(t, f.Symlink("demo", testOut+"/bin/demo-nox"))
	require.NoError(t, f.Symlink("../share/demo", testOut+"/bin/share"))
}

func TestBuild_ID(t *testing.T) {
	b := testBuild()
	assert.Equal(t, "1.0.0-abababababab", b.ID())

	// As a download's, and never a download's own: its hash starts from
	// other text.
	a := Artifact{App: b.App, Version: b.Version, SHA256: b.Hash, Format: FormatTarGz, Bins: b.Bins}
	assert.NotEqual(t, a.ID(), b.ID())
}

func TestBuild_Validate(t *testing.T) {
	tests := []struct {
		name   string
		change func(b *Build)
		want   string
	}{
		{"app", func(b *Build) { b.App = "../demo" }, "is not a recipe name"},
		{"version", func(b *Build) { b.Version = "1.0/../.." }, "has characters outside"},
		{"hash_short", func(b *Build) { b.Hash = "abab" }, "hash must be 64 lowercase hex characters"},
		{"hash_upper", func(b *Build) { b.Hash = strings.Repeat("AB", 32) }, "hash must be 64 lowercase hex characters"},
		{"no_bins", func(b *Build) { b.Bins = nil }, "a build has one bin at least"},
		{"bin_leads_out", func(b *Build) { b.Bins = []string{"../demo"} }, "must be a plain path to a file in the build's output"},
		{"bin_absolute", func(b *Build) { b.Bins = []string{"/bin/sh"} }, "must be a plain path to a file in the build's output"},
		{"bins_same_name", func(b *Build) { b.Bins = []string{"bin/demo", "sbin/demo"} }, "two bins are named 'demo'"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := testBuild()
			tt.change(&b)

			require.ErrorContains(t, b.Validate(), tt.want)

			s := NewStore(host.NewFake(), nil, testDir, testCache)

			_, err := s.AddBuild(t.Context(), b, testOut)
			require.ErrorContains(t, err, tt.want)

			_, err = s.HasBuild(b)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestStore_AddBuild(t *testing.T) {
	f := host.NewFake()
	built(t, f)

	// The files are as the builder left them, which is root's, and their
	// modes as the script set them.
	require.NoError(t, f.Chown(testOut+"/bin/demo", 1000, 1000))

	s := NewStore(f, nil, testDir, testCache)
	b := testBuild()

	has, err := s.HasBuild(b)
	require.NoError(t, err)
	assert.False(t, has)

	got, err := s.AddBuild(t.Context(), b, testOut)
	require.NoError(t, err)
	assert.Equal(t, testDir+"/demo/1.0.0-abababababab", got)
	assert.Equal(t, s.BuildDir(b), got)

	assert.Equal(t, map[string]string{
		"bin":                   "dir 0755",
		"bin/demo":              "link ../files/bin/demo",
		"bin/helper":            "link ../files/libexec/helper",
		"files":                 "dir 0755",
		"files/bin":             "dir 0755",
		"files/bin/demo":        "file 0755 demo program",
		"files/bin/demo-nox":    "link demo",
		"files/bin/share":       "link ../share/demo",
		"files/libexec":         "dir 0755",
		"files/libexec/helper":  "file 0755 helper program",
		"files/share":           "dir 0755",
		"files/share/demo":      "dir 0755",
		"files/share/demo/data": "file 0644 data",
	}, tree(t, f, got))

	info, err := f.Stat(got + "/files/bin/demo")
	require.NoError(t, err)
	assert.Zero(t, info.UID)

	// A copy: the build's own tree is as it was, and so on another file
	// system than the store's.
	assert.Len(t, tree(t, f, testOut), 9)
	assert.Equal(t, []string{b.ID()}, names(t, f, testDir+"/demo"))

	has, err = s.HasBuild(b)
	require.NoError(t, err)
	assert.True(t, has)

	// A stored build never changes, whatever a later build made.
	require.NoError(t, f.WriteFile(testOut+"/bin/demo", []byte("another program"), 0o755))

	again, err := s.AddBuild(t.Context(), b, testOut)
	require.NoError(t, err)
	assert.Equal(t, got, again)

	program, err := f.ReadFile(got + "/bin/demo")
	require.NoError(t, err)
	assert.Equal(t, "demo program", string(program))
}

func TestStore_AddBuild_Refused(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, f *host.Fake)
		want   string
	}{
		{"no_output", func(t *testing.T, f *host.Fake) {
			t.Helper()
			require.NoError(t, f.RemoveAll(testOut))
		}, "could not read build's output"},
		{"bin_missing", func(t *testing.T, f *host.Fake) {
			t.Helper()
			require.NoError(t, f.Remove(testOut+"/bin/demo-nox"))
			require.NoError(t, f.Remove(testOut+"/bin/demo"))
		}, "the build's output has no file 'bin/demo'"},
		{"bin_is_directory", func(t *testing.T, f *host.Fake) {
			t.Helper()
			require.NoError(t, f.Remove(testOut+"/libexec/helper"))
			require.NoError(t, f.MkdirAll(testOut+"/libexec/helper", 0o755))
		}, "bin 'libexec/helper' is a directory in the build's output"},
		// make install wrote the link with the path it installed to, which
		// is gone with the work directory.
		{"symlink_absolute", func(t *testing.T, f *host.Fake) {
			t.Helper()
			require.NoError(t, f.Symlink(testOut+"/bin/demo", testOut+"/bin/alias"))
		}, "entry 'bin/alias': the symlink points out of the build's output, at '" + testOut + "/bin/demo'"},
		{"symlink_leads_out", func(t *testing.T, f *host.Fake) {
			t.Helper()
			require.NoError(t, f.Symlink("../../src/demo/main.c", testOut+"/share/main.c"))
		}, "entry 'share/main.c': the symlink points out of the build's output, at '../../src/demo/main.c'"},
		{"bin_through_symlink_out", func(t *testing.T, f *host.Fake) {
			t.Helper()
			require.NoError(t, f.Remove(testOut+"/bin/demo-nox"))
			require.NoError(t, f.Remove(testOut+"/bin/demo"))
			require.NoError(t, f.Symlink("/bin/sh", testOut+"/bin/demo"))
		}, "the symlink points out of the build's output, at '/bin/sh'"},
		// The build's user owns the output's directory and can put a link
		// in its place. Followed, it would have root copy what it points
		// at, which that user may not read, into a store everyone reads.
		{"output_is_symlink", func(t *testing.T, f *host.Fake) {
			t.Helper()
			require.NoError(t, f.MkdirAll("/root", 0o700))
			require.NoError(t, f.Rename(testOut, "/root/secret"))
			require.NoError(t, f.Symlink("/root/secret", testOut))
		}, "the build's output " + testOut + " is not a directory"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			require.NoError(t, f.MkdirAll("/bin", 0o755))
			require.NoError(t, f.WriteFile("/bin/sh", []byte("shell"), 0o755))
			built(t, f)
			tt.change(t, f)

			s := NewStore(f, nil, testDir, testCache)
			b := testBuild()

			_, err := s.AddBuild(t.Context(), b, testOut)
			require.ErrorContains(t, err, tt.want)
			require.ErrorContains(t, err, "could not add build: demo 1.0.0")

			// Nothing with the build's name, and nothing half made.
			has, err := s.HasBuild(b)
			require.NoError(t, err)
			assert.False(t, has)
			assert.Empty(t, treeOrNone(t, f, testDir+"/demo"))
		})
	}
}

func TestStore_AddBuild_Leftover(t *testing.T) {
	f := host.NewFake()
	built(t, f)

	s := NewStore(f, nil, testDir, testCache)
	b := testBuild()

	// A run that was killed while it copied.
	partial := s.BuildDir(b) + ".partial"
	require.NoError(t, f.MkdirAll(partial+"/files/old", 0o755))

	got, err := s.AddBuild(t.Context(), b, testOut)
	require.NoError(t, err)

	assert.NotContains(t, tree(t, f, got), "files/old")
	assert.Equal(t, []string{b.ID()}, names(t, f, testDir+"/demo"))

	// Something else in the way of the directory is not taken for the build.
	other := testBuild()
	other.Hash = strings.Repeat("cd", 32)
	require.NoError(t, f.WriteFile(s.BuildDir(other), []byte("x"), 0o644))

	_, err = s.AddBuild(t.Context(), other, testOut)
	require.ErrorContains(t, err, "is not a directory")
}

func TestStore_AddBuild_Canceled(t *testing.T) {
	f := host.NewFake()
	built(t, f)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	s := NewStore(f, nil, testDir, testCache)

	_, err := s.AddBuild(ctx, testBuild(), testOut)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, treeOrNone(t, f, testDir+"/demo"))
}

// A pipe or a device among what a script installed is refused, on a real
// file system, where one can be made.
func TestStore_AddBuild_Local_Special(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "out")

	require.NoError(t, os.MkdirAll(filepath.Join(out, "bin"), 0o755))
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(filepath.Join(out, "bin", "demo"), []byte("demo"), 0o755))
	require.NoError(t, syscall.Mkfifo(filepath.Join(out, "pipe"), 0o644))

	s := NewStore(host.NewLocal(), nil, filepath.Join(root, "store"), filepath.Join(root, "cache"))
	b := testBuild()
	b.Bins = []string{"bin/demo"}

	_, err := s.AddBuild(t.Context(), b, out)
	require.ErrorContains(t, err, "entry 'pipe': not a file, a directory or a symlink")

	require.NoError(t, os.Remove(filepath.Join(out, "pipe")))

	dir, err := s.AddBuild(t.Context(), b, out)
	require.NoError(t, err)

	program, err := os.ReadFile(filepath.Join(dir, "bin", "demo"))
	require.NoError(t, err)
	assert.Equal(t, "demo", string(program))
}
