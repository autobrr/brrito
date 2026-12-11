package desired

import (
	"io/fs"
	"testing"

	"github.com/autobrr/bale/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testPath = "/etc/bale/bale.toml"
	testLock = "/var/lib/bale/desired.lock"
)

func TestRepo(t *testing.T) {
	f := host.NewFake()
	repo := NewRepo(f, testPath, testLock)

	// A machine bale never wrote the file on has none.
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

	_, err := repo.ReadFrom("/root/bale.toml")
	require.ErrorContains(t, err, "could not read /root/bale.toml")

	require.NoError(t, f.MkdirAll("/root", 0o700))
	require.NoError(t, f.WriteFile("/root/bale.toml", []byte("schema = 1\n[[instance]]\nrecipe = \"autobrr\"\n"), 0o600))

	_, err = repo.ReadFrom("/root/bale.toml")
	require.EqualError(t, err, "invalid /root/bale.toml: invalid instance 1: no owner")
}

func TestRepo_Read_Broken(t *testing.T) {
	f := host.NewFake()
	require.NoError(t, f.MkdirAll("/etc/bale", 0o755))
	require.NoError(t, f.WriteFile(testPath, []byte("schema = 2\n"), 0o600))

	_, err := NewRepo(f, testPath, testLock).Read()
	require.EqualError(t, err, "/etc/bale/bale.toml has schema 2, and this bale reads 1")
}

func TestRepo_Write_Invalid(t *testing.T) {
	f := host.NewFake()
	repo := NewRepo(f, testPath, testLock)

	err := repo.Write(&File{Instances: []Instance{{Recipe: "autobrr"}}})
	require.EqualError(t, err, "invalid desired state: invalid instance 1: no owner")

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
