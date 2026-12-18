package store

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPacked = "/srv/out/demo-1.0.0-amd64.tar.gz"

// packedBuild stores the build a script installed and returns the store
// and the build's directory.
func packedBuild(t *testing.T, f *host.Fake) (*Store, string) {
	t.Helper()

	built(t, f)
	require.NoError(t, f.MkdirAll(testOut+"/var/empty", 0o755))
	require.NoError(t, f.MkdirAll(filepath.Dir(testPacked), 0o755))

	s := NewStore(f, nil, testDir, testCache)

	dir, err := s.AddBuild(t.Context(), testBuild(), testOut)
	require.NoError(t, err)

	return s, dir
}

// What Pack writes is what a prebuilt source of the tar.gz format unpacks:
// the store directory a download of it gets holds what the build's does.
func TestPack(t *testing.T) {
	f := host.NewFake()
	_, dir := packedBuild(t, f)

	packed, err := Pack(t.Context(), f, dir, testPacked)
	require.NoError(t, err)

	data, err := f.ReadFile(testPacked)
	require.NoError(t, err)

	// The hash and the size are the file's.
	assert.Equal(t, sum(data), packed.SHA256)
	assert.Equal(t, int64(len(data)), packed.Size)

	info, err := f.Stat(testPacked)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o644), info.Mode.Perm())
	assert.Equal(t, []string{filepath.Base(testPacked)}, names(t, f, filepath.Dir(testPacked)))

	downloads := NewStore(f, &fakeHTTP{body: data}, "/opt/other/store", "/var/lib/other/cache")

	a := Artifact{App: "demo", Version: "1.0.0", URL: testURL, SHA256: packed.SHA256, Format: FormatTarGz, Bins: testBuild().Bins}

	got, err := downloads.Add(t.Context(), a)
	require.NoError(t, err)

	want := tree(t, f, dir)
	assert.Equal(t, "dir 0755", want["files/var/empty"])
	assert.Equal(t, "link demo", want["files/bin/demo-nox"])
	assert.Equal(t, want, tree(t, f, got))
}

// The same directory packs to the same bytes, whenever it is packed.
func TestPack_SameBytes(t *testing.T) {
	f := host.NewFake()
	_, dir := packedBuild(t, f)

	first, err := Pack(t.Context(), f, dir, testPacked)
	require.NoError(t, err)

	// A file under the name is replaced, and so is what a killed run left.
	require.NoError(t, f.WriteFile(testPacked+".partial", []byte("half"), 0o600))

	again, err := Pack(t.Context(), f, dir, testPacked)
	require.NoError(t, err)
	assert.Equal(t, first, again)
	assert.Equal(t, []string{filepath.Base(testPacked)}, names(t, f, filepath.Dir(testPacked)))

	data, err := f.ReadFile(testPacked)
	require.NoError(t, err)

	gz, err := gzip.NewReader(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Empty(t, gz.Name)
	assert.True(t, gz.ModTime.IsZero())

	var entries []string

	tr := tar.NewReader(gz)

	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}

		require.NoError(t, err)

		assert.Zero(t, header.Uid)
		assert.Zero(t, header.Gid)
		assert.Empty(t, header.Uname)
		assert.Empty(t, header.Gname)
		assert.Equal(t, time.Unix(0, 0), header.ModTime)

		entries = append(entries, header.Name)
	}

	assert.Equal(t, []string{
		"bin/", "bin/demo", "bin/demo-nox", "bin/share",
		"libexec/", "libexec/helper",
		"share/", "share/demo/", "share/demo/data",
		"var/", "var/empty/",
	}, entries)
}

func TestPack_Errors(t *testing.T) {
	t.Run("no_directory", func(t *testing.T) {
		f := host.NewFake()
		require.NoError(t, f.MkdirAll(filepath.Dir(testPacked), 0o755))

		_, err := Pack(t.Context(), f, testDir+"/demo/1.0.0-abababababab", testPacked)
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("no_output_directory", func(t *testing.T) {
		f := host.NewFake()
		_, dir := packedBuild(t, f)

		_, err := Pack(t.Context(), f, dir, "/srv/missing/demo.tar.gz")
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("canceled", func(t *testing.T) {
		f := host.NewFake()
		_, dir := packedBuild(t, f)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := Pack(ctx, f, dir, testPacked)
		require.ErrorIs(t, err, context.Canceled)

		// Nothing is left under the name or beside it.
		assert.Empty(t, names(t, f, filepath.Dir(testPacked)))
	})
}

// On a real file system: tar reads the archive, and a symlink in the way of
// the file is replaced, not written through.
func TestPack_Local(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "out")
	local := host.NewLocal()

	require.NoError(t, os.MkdirAll(filepath.Join(out, "bin"), 0o755))
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(filepath.Join(out, "bin", "demo"), []byte("demo"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(out, "LICENSE"), []byte("license"), 0o600))
	require.NoError(t, os.Symlink("demo", filepath.Join(out, "bin", "alias")))

	s := NewStore(local, nil, filepath.Join(root, "store"), filepath.Join(root, "cache"))
	b := testBuild()
	b.Bins = []string{"bin/demo"}

	dir, err := s.AddBuild(t.Context(), b, out)
	require.NoError(t, err)

	victim := filepath.Join(root, "victim")
	name := filepath.Join(root, "demo.tar.gz")

	require.NoError(t, os.WriteFile(victim, []byte("mine"), 0o600))
	require.NoError(t, os.Symlink(victim, name))
	require.NoError(t, os.Symlink(victim, name+".partial"))

	packed, err := Pack(t.Context(), local, dir, name)
	require.NoError(t, err)

	data, err := os.ReadFile(name)
	require.NoError(t, err)
	assert.Equal(t, sum(data), packed.SHA256)

	kept, err := os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "mine", string(kept))

	tarPath, err := exec.LookPath("tar")
	if err != nil {
		t.Skip("no tar on this machine")
	}

	// tar prints a time in the machine's zone.
	list := exec.CommandContext(t.Context(), tarPath, "--numeric-owner", "-tzvf", name)
	list.Env = append(os.Environ(), "TZ=UTC", "LC_ALL=C")

	listing, err := list.CombinedOutput()
	require.NoError(t, err, string(listing))

	lines := strings.Split(strings.TrimSpace(string(listing)), "\n")
	require.Len(t, lines, 4)
	assert.Regexp(t, `^-rw-r--r-- 0/0 +7 1970-01-01 \S+ LICENSE$`, lines[0])
	assert.Regexp(t, `^drwxr-xr-x 0/0 +0 1970-01-01 \S+ bin/$`, lines[1])
	assert.Regexp(t, `^lrwxrwxrwx 0/0 +0 1970-01-01 \S+ bin/alias -> demo$`, lines[2])
	assert.Regexp(t, `^-rwxr-xr-x 0/0 +4 1970-01-01 \S+ bin/demo$`, lines[3])
}
