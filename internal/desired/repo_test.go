package desired

import (
	"io/fs"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testPath = "/etc/brrito/brrito.toml"
	testLock = "/var/lib/brrito/desired.lock"
)

func TestRepo(t *testing.T) {
	f := host.NewFake()
	repo := NewRepo(f, testPath, testLock)

	// A machine brrito never wrote the file on has none.
	_, err := repo.Read()
	require.ErrorIs(t, err, fs.ErrNotExist)

	want := &File{Instances: []Instance{{Recipe: "autobrr", Owner: "ze0s", Set: map[string]string{"port": "7474"}}}}
	require.NoError(t, repo.Write(want))

	info, err := f.Stat(testPath)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode.Perm())

	got, err := repo.Read()
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestRepo_ReadFrom(t *testing.T) {
	f := host.NewFake()
	repo := NewRepo(f, testPath, testLock)

	_, err := repo.ReadFrom("/root/brrito.toml")
	require.ErrorContains(t, err, "could not read /root/brrito.toml")

	require.NoError(t, f.MkdirAll("/root", 0o700))
	require.NoError(t, f.WriteFile("/root/brrito.toml", []byte("schema = 1\n[[instance]]\nowner = \"ze0s\"\n"), 0o600))

	_, err = repo.ReadFrom("/root/brrito.toml")
	require.EqualError(t, err, "invalid /root/brrito.toml: invalid instance 1: no recipe")
}

// brrito applies the file as root, so it reads one that root alone can
// change, and that is no link it would replace at the next write.
func TestRepo_Read_Owner(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, f *host.Fake)
		want  string
	}{
		{
			name:  "other_owner",
			setup: func(t *testing.T, f *host.Fake) { t.Helper(); require.NoError(t, f.Chown(testPath, 1000, 0)) },
			want:  "/etc/brrito/brrito.toml can be changed by others than root, and brrito applies it as root: make it root's, mode 600",
		},
		{
			name:  "group_writable",
			setup: func(t *testing.T, f *host.Fake) { t.Helper(); require.NoError(t, f.Chmod(testPath, 0o620)) },
			want:  "/etc/brrito/brrito.toml can be changed by others than root, and brrito applies it as root: make it root's, mode 600",
		},
		{
			name: "symlink",
			setup: func(t *testing.T, f *host.Fake) {
				t.Helper()
				require.NoError(t, f.WriteFile("/root/brrito.toml", []byte("schema = 1\n"), 0o600))
				require.NoError(t, f.Remove(testPath))
				require.NoError(t, f.Symlink("/root/brrito.toml", testPath))
			},
			want: "/etc/brrito/brrito.toml is a symlink, and brrito writes the file itself: put the file there",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			require.NoError(t, f.MkdirAll("/etc/brrito", 0o755))
			require.NoError(t, f.MkdirAll("/root", 0o700))
			require.NoError(t, f.WriteFile(testPath, []byte("schema = 1\n"), 0o600))
			tt.setup(t, f)

			_, err := NewRepo(f, testPath, testLock).Read()
			require.EqualError(t, err, tt.want)
		})
	}
}

// --config names a file, and a device or a file far larger than one with
// many entries is the wrong one.
func TestRepo_ReadFrom_NotAFile(t *testing.T) {
	f := host.NewFake()
	repo := NewRepo(f, testPath, testLock)

	require.NoError(t, f.MkdirAll("/root/dir", 0o700))

	_, err := repo.ReadFrom("/root/dir")
	require.EqualError(t, err, "/root/dir is not a file")

	require.NoError(t, f.WriteFile("/root/big.toml", make([]byte, maxFileSize+1), 0o600))

	_, err = repo.ReadFrom("/root/big.toml")
	require.EqualError(t, err, "/root/big.toml holds 1048577 bytes, more than the 1048576 a desired state may")
}

func TestRepo_Read_Broken(t *testing.T) {
	f := host.NewFake()
	require.NoError(t, f.MkdirAll("/etc/brrito", 0o755))
	require.NoError(t, f.WriteFile(testPath, []byte("schema = 2\n"), 0o600))

	_, err := NewRepo(f, testPath, testLock).Read()
	require.EqualError(t, err, "/etc/brrito/brrito.toml has schema 2, and this brrito reads 1")
}

func TestRepo_Write_Invalid(t *testing.T) {
	f := host.NewFake()
	repo := NewRepo(f, testPath, testLock)

	err := repo.Write(&File{Instances: []Instance{{Owner: "ze0s"}}})
	require.EqualError(t, err, "invalid desired state: invalid instance 1: no recipe")

	_, err = f.Stat(testPath)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestRepo_Lock(t *testing.T) {
	f := host.NewFake()
	repo := NewRepo(f, testPath, testLock)

	unlock, err := repo.Lock()
	require.NoError(t, err)

	_, err = repo.Lock()
	require.ErrorIs(t, err, host.ErrLocked)

	require.NoError(t, unlock())

	unlock, err = repo.Lock()
	require.NoError(t, err)
	require.NoError(t, unlock())
}
