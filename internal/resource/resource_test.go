package resource

import (
	"context"
	"encoding/json/jsontext"
	"io/fs"
	"testing"

	"github.com/autobrr/bale/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testHome      = "/home/ze0s"
	testConfigDir = testHome + "/.config/autobrr"
)

var testOwner = Owner{UID: 1000, GID: 1000}

// resource lists what every kind answers. The engine declares the interface
// it needs. This copy holds the kinds to one shape until it does.
type resource interface {
	Kind() string
	ID() string
	Attrs() (jsontext.Value, error)
	Diff(ctx context.Context) (Change, error)
	Apply(ctx context.Context) error
	Delete(ctx context.Context, purge bool) error
	Snapshot(ctx context.Context) (jsontext.Value, error)
	Restore(ctx context.Context, snapshot jsontext.Value) error
}

var (
	_ resource = (*Dir)(nil)
	_ resource = (*File)(nil)
	_ resource = (*Artifact)(nil)
)

// newHost returns a machine with the owner's home on it, as a real one has
// before bale installs anything for them.
func newHost(t *testing.T) *host.Fake {
	t.Helper()

	f := host.NewFake()
	require.NoError(t, f.MkdirAll(testHome, 0o755))
	require.NoError(t, f.Chown(testHome, testOwner.UID, testOwner.GID))

	return f
}

// assertPath checks the mode and the owner of what is at name.
func assertPath(t *testing.T, f *host.Fake, name string, perm fs.FileMode, owner Owner) {
	t.Helper()

	info, err := f.Stat(name)
	require.NoError(t, err)
	assert.Equal(t, perm, info.Mode.Perm(), "mode of %s", name)
	have := Owner{UID: info.UID, GID: info.GID}
	assert.Equal(t, owner, have, "owner of %s", name)
}

func assertMissing(t *testing.T, f *host.Fake, name string) {
	t.Helper()

	_, err := f.Lstat(name)
	assert.ErrorIs(t, err, fs.ErrNotExist, name)
}

func TestPerm(t *testing.T) {
	text, err := Perm(0o640).MarshalText()
	require.NoError(t, err)
	assert.Equal(t, "0640", string(text))

	var p Perm
	require.NoError(t, p.UnmarshalText([]byte("0700")))
	assert.Equal(t, Perm(0o700), p)

	for _, bad := range []string{"", "rwx", "0888", "1777", "-1"} {
		assert.Error(t, p.UnmarshalText([]byte(bad)), bad)
	}
}
