package host

import (
	"context"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// machine lists what Local and Fake share. Consumers declare narrower
// interfaces of their own. This one exists so one suite can run on both.
//
//nolint:interfacebloat // It is the union of both hosts on purpose.
type machine interface {
	Stat(name string) (FileInfo, error)
	Lstat(name string) (FileInfo, error)
	ReadFile(name string) ([]byte, error)
	Open(name string) (io.ReadCloser, error)
	OpenRegular(name string) (io.ReadCloser, FileInfo, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	CreateFile(name string, r io.Reader, perm fs.FileMode) error
	Sync(name string) error
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Chmod(name string, perm fs.FileMode) error
	Chown(name string, uid, gid int) error
	Remove(name string) error
	RemoveAll(name string) error
	Rename(oldname, newname string) error
	Symlink(target, name string) error
	Readlink(name string) (string, error)
	ReadDir(name string) ([]string, error)
	Lock(name string) (func() error, error)
	Run(ctx context.Context, cmd Command) (Result, error)
	LookupUser(name string) (User, error)
	Address(ctx context.Context) (string, error)
}

var (
	_ machine = (*Local)(nil)
	_ machine = (*Fake)(nil)
)

// conform runs fn against Local in a temporary directory and against Fake in
// a directory of its own, so every case holds the fake to the real behavior.
func conform(t *testing.T, fn func(t *testing.T, h machine, root string)) {
	t.Helper()

	t.Run("local", func(t *testing.T) {
		fn(t, NewLocal(), t.TempDir())
	})

	t.Run("fake", func(t *testing.T) {
		const root = "/work"

		f := NewFake()
		require.NoError(t, f.Mkdir(root, 0o755))

		fn(t, f, root)
	})
}

func TestConformance_WriteFile(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		name := filepath.Join(root, "config.toml")

		require.NoError(t, h.WriteFile(name, []byte("port = 7474\n"), 0o640))

		data, err := h.ReadFile(name)
		require.NoError(t, err)
		assert.Equal(t, "port = 7474\n", string(data))

		info, err := h.Stat(name)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o640), info.Mode)
		assert.Equal(t, int64(12), info.Size)
		assert.False(t, info.IsDir())

		// A second write replaces the content and the mode.
		require.NoError(t, h.WriteFile(name, []byte("port = 1\n"), 0o600))

		data, err = h.ReadFile(name)
		require.NoError(t, err)
		assert.Equal(t, "port = 1\n", string(data))

		info, err = h.Stat(name)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode)

		// Nothing but the file is left behind.
		names, err := h.ReadDir(root)
		require.NoError(t, err)
		assert.Equal(t, []string{"config.toml"}, names)
	})
}

func TestConformance_WriteFile_Errors(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		err := h.WriteFile(filepath.Join(root, "missing", "file"), []byte("x"), 0o644)
		assert.ErrorIs(t, err, fs.ErrNotExist)

		dir := filepath.Join(root, "dir")
		require.NoError(t, h.Mkdir(dir, 0o755))
		assert.Error(t, h.WriteFile(dir, []byte("x"), 0o644))

		// The failed writes left no temporary file.
		names, err := h.ReadDir(root)
		require.NoError(t, err)
		assert.Equal(t, []string{"dir"}, names)
	})
}

func TestConformance_WriteFile_ReplacesSymlink(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		target := filepath.Join(root, "target")
		link := filepath.Join(root, "link")

		require.NoError(t, h.WriteFile(target, []byte("old"), 0o644))
		require.NoError(t, h.Symlink(target, link))
		require.NoError(t, h.WriteFile(link, []byte("new"), 0o644))

		info, err := h.Lstat(link)
		require.NoError(t, err)
		assert.False(t, info.IsSymlink())

		data, err := h.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "old", string(data))
	})
}

func TestConformance_ReadFile_Errors(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		_, err := h.ReadFile(filepath.Join(root, "missing"))
		assert.ErrorIs(t, err, fs.ErrNotExist)

		_, err = h.ReadFile(root)
		assert.ErrorIs(t, err, syscall.EISDIR)

		file := filepath.Join(root, "file")
		require.NoError(t, h.WriteFile(file, nil, 0o644))

		_, err = h.ReadFile(filepath.Join(file, "below"))
		assert.ErrorIs(t, err, syscall.ENOTDIR)
	})
}

func TestConformance_Open(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		name := filepath.Join(root, "archive")
		require.NoError(t, h.WriteFile(name, []byte("first"), 0o644))

		stream, err := h.Open(name)
		require.NoError(t, err)

		// The stream keeps the file it opened, whatever replaces the name later.
		require.NoError(t, h.WriteFile(name, []byte("second"), 0o644))

		data, err := io.ReadAll(stream)
		require.NoError(t, err)
		assert.Equal(t, "first", string(data))
		assert.NoError(t, stream.Close())

		_, err = h.Open(filepath.Join(root, "missing"))
		assert.ErrorIs(t, err, fs.ErrNotExist)

		_, err = h.Open(root)
		assert.ErrorIs(t, err, syscall.EISDIR)
	})
}

func TestConformance_OpenRegular(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		name := filepath.Join(root, "database")
		require.NoError(t, h.WriteFile(name, []byte("first"), 0o640))

		stream, info, err := h.OpenRegular(name)
		require.NoError(t, err)
		assert.True(t, info.Mode.IsRegular())
		assert.Equal(t, fs.FileMode(0o640), info.Mode.Perm())
		assert.Equal(t, int64(5), info.Size)

		// The stream and the description are of the file it opened,
		// whatever replaces the name later.
		require.NoError(t, h.Remove(name))
		require.NoError(t, h.Symlink(root, name))

		data, err := io.ReadAll(stream)
		require.NoError(t, err)
		assert.Equal(t, "first", string(data))
		assert.NoError(t, stream.Close())

		// A symlink is not followed, to a file or to anything else.
		_, _, err = h.OpenRegular(name)
		require.ErrorIs(t, err, ErrNotFile)

		target := filepath.Join(root, "target")
		link := filepath.Join(root, "link")
		require.NoError(t, h.WriteFile(target, []byte("secret"), 0o600))
		require.NoError(t, h.Symlink(target, link))

		_, _, err = h.OpenRegular(link)
		require.ErrorIs(t, err, ErrNotFile)

		_, _, err = h.OpenRegular(root)
		require.ErrorIs(t, err, ErrNotFile)

		_, _, err = h.OpenRegular(filepath.Join(root, "missing"))
		require.ErrorIs(t, err, fs.ErrNotExist)

		// A symlink on the way to the file is followed, as every path
		// call does.
		dir := filepath.Join(root, "dir")
		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.WriteFile(filepath.Join(dir, "file"), []byte("inside"), 0o600))
		require.NoError(t, h.Symlink(dir, filepath.Join(root, "way")))

		stream, _, err = h.OpenRegular(filepath.Join(root, "way", "file"))
		require.NoError(t, err)
		assert.NoError(t, stream.Close())
	})
}

func TestConformance_CreateFile(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		name := filepath.Join(root, "autobrr")

		// 0777 would lose bits to a umask if the mode were not set exactly.
		require.NoError(t, h.CreateFile(name, strings.NewReader("binary"), 0o777))

		data, err := h.ReadFile(name)
		require.NoError(t, err)
		assert.Equal(t, "binary", string(data))

		info, err := h.Stat(name)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o777), info.Mode)

		// It never replaces what is there, not even a symlink that leads nowhere.
		assert.ErrorIs(t, h.CreateFile(name, strings.NewReader("other"), 0o644), fs.ErrExist)

		data, err = h.ReadFile(name)
		require.NoError(t, err)
		assert.Equal(t, "binary", string(data))

		link := filepath.Join(root, "link")
		require.NoError(t, h.Symlink(filepath.Join(root, "nowhere"), link))
		assert.ErrorIs(t, h.CreateFile(link, strings.NewReader("other"), 0o644), fs.ErrExist)

		err = h.CreateFile(filepath.Join(root, "missing", "file"), strings.NewReader("x"), 0o644)
		assert.ErrorIs(t, err, fs.ErrNotExist)
	})
}

func TestConformance_CreateFile_FailingReader(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		// The reader hands over some data before it fails, as a dropped download does.
		r := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(io.ErrUnexpectedEOF))

		err := h.CreateFile(filepath.Join(root, "download"), r, 0o644)
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)

		// Half a file is worse than none.
		names, err := h.ReadDir(root)
		require.NoError(t, err)
		assert.Empty(t, names)

		// Something in the way is reported before the reader is touched.
		existing := filepath.Join(root, "existing")
		require.NoError(t, h.WriteFile(existing, nil, 0o644))
		assert.ErrorIs(t, h.CreateFile(existing, iotest.ErrReader(io.ErrUnexpectedEOF), 0o644), fs.ErrExist)
	})
}

func TestConformance_Sync(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		require.NoError(t, h.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o644))

		assert.NoError(t, h.Sync(root))
		assert.ErrorIs(t, h.Sync(filepath.Join(root, "missing")), fs.ErrNotExist)
	})
}

func TestConformance_Mkdir(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		dir := filepath.Join(root, "dir")

		// 0777 would lose bits to a umask if the mode were not set exactly.
		require.NoError(t, h.Mkdir(dir, 0o777))

		info, err := h.Stat(dir)
		require.NoError(t, err)
		assert.True(t, info.IsDir())
		assert.Equal(t, fs.FileMode(0o777), info.Mode.Perm())

		assert.ErrorIs(t, h.Mkdir(dir, 0o755), fs.ErrExist)
		assert.ErrorIs(t, h.Mkdir(filepath.Join(root, "a", "b"), 0o755), fs.ErrNotExist)
	})
}

func TestConformance_MkdirAll(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		existing := filepath.Join(root, "existing")
		require.NoError(t, h.Mkdir(existing, 0o700))

		leaf := filepath.Join(existing, "a", "b")
		require.NoError(t, h.MkdirAll(leaf, 0o775))

		for _, dir := range []string{filepath.Join(existing, "a"), leaf} {
			info, err := h.Stat(dir)
			require.NoError(t, err)
			assert.Equal(t, fs.FileMode(0o775), info.Mode.Perm(), dir)
		}

		// A directory that was already there keeps its mode.
		info, err := h.Stat(existing)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o700), info.Mode.Perm())

		// Creating it again changes nothing and is not an error.
		require.NoError(t, h.MkdirAll(leaf, 0o700))

		info, err = h.Stat(leaf)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o775), info.Mode.Perm())
	})
}

func TestConformance_MkdirAll_Errors(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		file := filepath.Join(root, "file")
		require.NoError(t, h.WriteFile(file, nil, 0o644))

		assert.ErrorIs(t, h.MkdirAll(file, 0o755), syscall.ENOTDIR)
		assert.ErrorIs(t, h.MkdirAll(filepath.Join(file, "below"), 0o755), syscall.ENOTDIR)

		dangling := filepath.Join(root, "dangling")
		require.NoError(t, h.Symlink(filepath.Join(root, "nowhere"), dangling))
		assert.ErrorIs(t, h.MkdirAll(dangling, 0o755), fs.ErrExist)
	})
}

func TestConformance_MkdirAll_ThroughSymlink(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		target := filepath.Join(root, "target")
		link := filepath.Join(root, "link")

		require.NoError(t, h.Mkdir(target, 0o755))
		require.NoError(t, h.Symlink("target", link))
		require.NoError(t, h.MkdirAll(filepath.Join(link, "a", "b"), 0o755))

		info, err := h.Stat(filepath.Join(target, "a", "b"))
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	})
}

func TestConformance_Chmod(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		file := filepath.Join(root, "file")
		link := filepath.Join(root, "link")

		require.NoError(t, h.WriteFile(file, nil, 0o600))
		require.NoError(t, h.Symlink(file, link))

		// The mode of the target changes, since a symlink has none of its own.
		require.NoError(t, h.Chmod(link, 0o644))

		info, err := h.Stat(file)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o644), info.Mode)

		assert.ErrorIs(t, h.Chmod(filepath.Join(root, "missing"), 0o644), fs.ErrNotExist)
	})
}

func TestConformance_Chown(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		// Without root, Local may only hand a file to the user it runs as.
		uid, gid := os.Getuid(), os.Getgid()

		file := filepath.Join(root, "file")
		require.NoError(t, h.WriteFile(file, nil, 0o600))
		require.NoError(t, h.Chown(file, uid, gid))

		info, err := h.Stat(file)
		require.NoError(t, err)
		assert.Equal(t, uid, info.UID)
		assert.Equal(t, gid, info.GID)

		// A dangling symlink can be chowned, because the link itself is the subject.
		link := filepath.Join(root, "link")
		require.NoError(t, h.Symlink(filepath.Join(root, "nowhere"), link))
		require.NoError(t, h.Chown(link, uid, gid))

		assert.ErrorIs(t, h.Chown(filepath.Join(root, "missing"), uid, gid), fs.ErrNotExist)
	})
}

func TestConformance_Remove(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		dir := filepath.Join(root, "dir")
		file := filepath.Join(dir, "file")

		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.WriteFile(file, nil, 0o644))

		assert.ErrorIs(t, h.Remove(dir), syscall.ENOTEMPTY)

		require.NoError(t, h.Remove(file))
		require.NoError(t, h.Remove(dir))

		_, err := h.Stat(dir)
		assert.ErrorIs(t, err, fs.ErrNotExist)
		assert.ErrorIs(t, h.Remove(dir), fs.ErrNotExist)
	})
}

func TestConformance_Remove_SymlinkOnly(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		target := filepath.Join(root, "target")
		link := filepath.Join(root, "link")

		require.NoError(t, h.Mkdir(target, 0o755))
		require.NoError(t, h.WriteFile(filepath.Join(target, "file"), nil, 0o644))
		require.NoError(t, h.Symlink(target, link))
		require.NoError(t, h.Remove(link))

		names, err := h.ReadDir(target)
		require.NoError(t, err)
		assert.Equal(t, []string{"file"}, names)
	})
}

func TestConformance_RemoveAll(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		dir := filepath.Join(root, "dir")

		require.NoError(t, h.MkdirAll(filepath.Join(dir, "a", "b"), 0o755))
		require.NoError(t, h.WriteFile(filepath.Join(dir, "a", "file"), nil, 0o644))
		require.NoError(t, h.RemoveAll(dir))

		_, err := h.Stat(dir)
		assert.ErrorIs(t, err, fs.ErrNotExist)

		// Removing what is not there is not an error.
		assert.NoError(t, h.RemoveAll(dir))
		assert.NoError(t, h.RemoveAll(filepath.Join(root, "missing", "below")))
	})
}

func TestConformance_Rename(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		oldname := filepath.Join(root, "old")
		newname := filepath.Join(root, "new")

		require.NoError(t, h.WriteFile(oldname, []byte("old"), 0o644))
		require.NoError(t, h.WriteFile(newname, []byte("new"), 0o644))
		require.NoError(t, h.Rename(oldname, newname))

		data, err := h.ReadFile(newname)
		require.NoError(t, err)
		assert.Equal(t, "old", string(data))

		_, err = h.Stat(oldname)
		assert.ErrorIs(t, err, fs.ErrNotExist)

		// A rename moves between directories as well.
		dir := filepath.Join(root, "dir")
		moved := filepath.Join(dir, "moved")

		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.Rename(newname, moved))

		data, err = h.ReadFile(moved)
		require.NoError(t, err)
		assert.Equal(t, "old", string(data))
	})
}

func TestConformance_Rename_Errors(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		file := filepath.Join(root, "file")
		dir := filepath.Join(root, "dir")
		full := filepath.Join(root, "full")

		require.NoError(t, h.WriteFile(file, nil, 0o644))
		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.Mkdir(full, 0o755))
		require.NoError(t, h.WriteFile(filepath.Join(full, "file"), nil, 0o644))

		assert.ErrorIs(t, h.Rename(filepath.Join(root, "missing"), file), fs.ErrNotExist)
		assert.ErrorIs(t, h.Rename(file, filepath.Join(root, "missing", "file")), fs.ErrNotExist)
		assert.ErrorIs(t, h.Rename(file, dir), fs.ErrExist)
		assert.ErrorIs(t, h.Rename(dir, file), syscall.ENOTDIR)
		assert.ErrorIs(t, h.Rename(dir, full), fs.ErrExist)
		assert.ErrorIs(t, h.Rename(full, dir), fs.ErrExist)
		assert.ErrorIs(t, h.Rename(dir, filepath.Join(dir, "below")), syscall.EINVAL)
	})
}

// A rename is how the store swaps an instance's `current` link in one step.
func TestConformance_Rename_SwapsSymlink(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		current := filepath.Join(root, "current")
		next := filepath.Join(root, "current.new")

		require.NoError(t, h.Symlink("store/1.0.0", current))
		require.NoError(t, h.Symlink("store/1.1.0", next))
		require.NoError(t, h.Rename(next, current))

		target, err := h.Readlink(current)
		require.NoError(t, err)
		assert.Equal(t, "store/1.1.0", target)
	})
}

func TestConformance_Symlink(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		dir := filepath.Join(root, "dir")
		file := filepath.Join(dir, "file")
		absolute := filepath.Join(root, "absolute")
		relative := filepath.Join(root, "relative")

		require.NoError(t, h.Mkdir(dir, 0o755))
		require.NoError(t, h.WriteFile(file, []byte("content"), 0o644))
		require.NoError(t, h.Symlink(dir, absolute))
		require.NoError(t, h.Symlink("dir/../dir", relative))

		for _, link := range []string{absolute, relative} {
			data, err := h.ReadFile(filepath.Join(link, "file"))
			require.NoError(t, err, link)
			assert.Equal(t, "content", string(data), link)

			info, err := h.Stat(link)
			require.NoError(t, err, link)
			assert.True(t, info.IsDir(), link)

			info, err = h.Lstat(link)
			require.NoError(t, err, link)
			assert.True(t, info.IsSymlink(), link)
			assert.Equal(t, fs.ModeSymlink|0o777, info.Mode, link)
		}

		target, err := h.Readlink(relative)
		require.NoError(t, err)
		assert.Equal(t, "dir/../dir", target)

		assert.ErrorIs(t, h.Symlink(dir, absolute), fs.ErrExist)

		_, err = h.Readlink(file)
		assert.ErrorIs(t, err, syscall.EINVAL)
	})
}

func TestConformance_Symlink_DanglingAndLoop(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		dangling := filepath.Join(root, "dangling")
		require.NoError(t, h.Symlink(filepath.Join(root, "nowhere"), dangling))

		_, err := h.Stat(dangling)
		assert.ErrorIs(t, err, fs.ErrNotExist)

		_, err = h.Lstat(dangling)
		assert.NoError(t, err)

		a := filepath.Join(root, "a")
		b := filepath.Join(root, "b")
		require.NoError(t, h.Symlink(b, a))
		require.NoError(t, h.Symlink(a, b))

		_, err = h.Stat(a)
		assert.ErrorIs(t, err, syscall.ELOOP)
	})
}

func TestConformance_ReadDir(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		names, err := h.ReadDir(root)
		require.NoError(t, err)
		assert.Empty(t, names)

		require.NoError(t, h.WriteFile(filepath.Join(root, "b"), nil, 0o644))
		require.NoError(t, h.Mkdir(filepath.Join(root, "c"), 0o755))
		require.NoError(t, h.Symlink("b", filepath.Join(root, "a")))

		names, err = h.ReadDir(root)
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "b", "c"}, names)

		_, err = h.ReadDir(filepath.Join(root, "missing"))
		assert.ErrorIs(t, err, fs.ErrNotExist)

		_, err = h.ReadDir(filepath.Join(root, "b"))
		assert.ErrorIs(t, err, syscall.ENOTDIR)
	})
}

func TestConformance_Lock(t *testing.T) {
	conform(t, func(t *testing.T, h machine, root string) {
		name := filepath.Join(root, "lock")

		unlock, err := h.Lock(name)
		require.NoError(t, err)

		// The lock file is created and stays, held or not.
		info, err := h.Stat(name)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode)

		_, err = h.Lock(name)
		assert.ErrorIs(t, err, ErrLocked)
		assert.ErrorContains(t, err, "held by pid")

		require.NoError(t, unlock())

		second, err := h.Lock(name)
		require.NoError(t, err)

		// The first holder gave its lock back, so a second call has nothing
		// to give, and the lock of who came after stays.
		require.ErrorIs(t, unlock(), fs.ErrClosed)

		_, err = h.Lock(name)
		require.ErrorIs(t, err, ErrLocked)

		require.NoError(t, second())

		_, err = h.Lock(filepath.Join(root, "missing", "lock"))
		require.ErrorIs(t, err, fs.ErrNotExist)

		_, err = h.Lock(root)
		assert.ErrorIs(t, err, syscall.EISDIR)
	})
}

func TestConformance_Run_UnknownUser(t *testing.T) {
	conform(t, func(t *testing.T, h machine, _ string) {
		_, err := h.Run(t.Context(), Command{Name: "true", User: "brrito-test-no-such-user"})
		require.ErrorIs(t, err, ErrUserNotFound)
		assert.EqualError(t, err, "could not run command true as user: brrito-test-no-such-user: user not found")
	})
}

func TestConformance_Address(t *testing.T) {
	conform(t, func(t *testing.T, h machine, _ string) {
		address, err := h.Address(t.Context())

		// A machine with no route out, as a build sandbox is, has none.
		if errors.Is(err, ErrNoAddress) {
			t.Skip("the machine has no route to other machines")
		}

		require.NoError(t, err)

		// It goes into a URL as it is.
		ip, err := netip.ParseAddr(address)
		require.NoError(t, err)
		assert.False(t, ip.IsUnspecified() || ip.IsLoopback(), address)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err = h.Address(ctx)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestFake_Address_None(t *testing.T) {
	f := NewFake()
	f.SetAddress("")

	_, err := f.Address(t.Context())
	require.ErrorIs(t, err, ErrNoAddress)
}
