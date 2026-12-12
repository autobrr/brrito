package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/require"
)

const (
	testStateDir = "/var/lib/brrito"
	testStoreDir = "/opt/brrito/store"
	testHome     = "/home/ze0s"

	testSHA256 = "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420"
)

// demoRecipe uses every part of the schema the planner reads, which the
// first shipped recipe does not.
const demoRecipe = `
schema      = 1
name        = "demo"
description = "A demo app, 100% made up"
homepage    = "https://example.com"

[inputs.host]
type    = "string"
default = "127.0.0.1"

[inputs.port]
type    = "port"
default = 7474

[inputs.peer_port]
type = "port"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["demo"]

[[dir]]
path = "{{config_dir}}"
perm = "0700"

[[dir]]
path = "{{config_dir}}/logs"

[[file]]
path     = "{{config_dir}}/config.toml"
template = "templates/config.toml"
mode     = "seed"
perm     = "0600"

[[file]]
path     = "{{config_dir}}/managed.conf"
template = "templates/managed.conf"
format   = "qt-ini"
mode     = "managed"

[service]
exec = "{{bin}}/demo --config={{config_dir}} --port={{inputs.port}}"

[service.env]
DEMO_HOST   = "{{inputs.host}}"
DEMO_BANNER = 'say "hi" to C:\demo, 100% of the time'

[health]
http = "/healthz"
port = "{{inputs.port}}"
`

const demoLock = `
schema = 1

[[version]]
version = "2.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/demo_2.0.0_linux_x86_64.tar.gz"
sha256 = "` + testSHA256 + `"

[[version.prebuilt]]
arch   = "arm64"
url    = "https://example.com/demo_2.0.0_linux_arm64.tar.gz"
sha256 = "` + testSHA256 + `"

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/demo_1.0.0_linux_x86_64.tar.gz"
sha256 = "` + testSHA256 + `"
`

// requiredRecipe has an input the user has to set.
const requiredRecipe = `
schema      = 1
name        = "required"
description = "An app that needs a token"

[inputs.token]
type = "string"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["required"]

[[file]]
path     = "{{config_dir}}/{{inputs.token}}/config.toml"
template = "templates/config.toml"
mode     = "seed"
`

// torrentRecipe has a variant, and its lock lacks some builds of it.
const torrentRecipe = `
schema      = 1
name        = "torrent"
description = "A torrent client built against two libtorrent lines"

[inputs.port]
type    = "port"
default = 8080

[variants.libtorrent]
values  = ["1.2", "2.1"]
default = "2.1"

[source]
default = "prebuilt"

[source.prebuilt]
format = "binary"
bins   = ["torrent"]

[[file]]
path     = "{{config_dir}}/build.conf"
template = "templates/build.conf"
format   = "qt-ini"
mode     = "managed"

[service]
exec = "{{bin}}/torrent --port={{inputs.port}}"
`

// torrentLock has 2.1 builds of both versions and a 1.2 build of the older
// one only, as upstream often does for the older line. Each build has a hash
// of its own, since the store names a directory after it.
const torrentLock = `
schema = 1

[[version]]
version = "5.3.1"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "2.1" }
url      = "https://example.com/5.3.1_v2.1/torrent"
sha256   = "1111111111111111111111111111111111111111111111111111111111111111"

[[version]]
version = "5.3.0"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "2.1" }
url      = "https://example.com/5.3.0_v2.1/torrent"
sha256   = "2222222222222222222222222222222222222222222222222222222222222222"

[[version.prebuilt]]
arch     = "amd64"
variants = { libtorrent = "1.2" }
url      = "https://example.com/5.3.0_v1.2/torrent"
sha256   = "3333333333333333333333333333333333333333333333333333333333333333"
`

func testCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()

	return demoCatalog(t, demoRecipe)
}

// demoCatalog is testCatalog with another recipe.toml for demo.
func demoCatalog(t *testing.T, recipeTOML string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":               {Data: []byte(recipeTOML)},
		"demo/versions.lock":             {Data: []byte(demoLock)},
		"demo/templates/config.toml":     {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf":    {Data: []byte("peer_port={{inputs.peer_port}}\n")},
		"required/recipe.toml":           {Data: []byte(requiredRecipe)},
		"required/versions.lock":         {Data: []byte(demoLock)},
		"required/templates/config.toml": {Data: []byte("token = \"{{inputs.token}}\"\n")},
		"torrent/recipe.toml":            {Data: []byte(torrentRecipe)},
		"torrent/versions.lock":          {Data: []byte(torrentLock)},
		"torrent/templates/build.conf":   {Data: []byte("libtorrent={{variants.libtorrent}}\n")},
	})
	require.NoError(t, err)

	return c
}

// newEngine returns an engine on a machine that has one user and no app
// installed. It has the CA certificates a download is checked against, as
// most machines do, installed by hand.
func newEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	f := host.NewFake()
	f.AddUser(host.User{Name: "ze0s", UID: 1000, GID: 1000, Home: testHome})
	require.NoError(t, f.MkdirAll(testHome, 0o755))
	require.NoError(t, f.Chown(testHome, 1000, 1000))
	require.NoError(t, f.MkdirAll("/etc/systemd/system", 0o755))
	f.PutPackage("ca-certificates", false)

	return withEngine(t, f)
}

// withEngine returns a new engine on a machine as it is, the way the next
// run of brrito finds it.
func withEngine(t *testing.T, f *host.Fake) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	repo := state.NewRepo(f, testStateDir)

	artifacts := &fakeStore{
		Store: store.NewStore(f, nil, testStoreDir, testStateDir+"/cache"),
		files: f,
	}

	e := NewEngine(f, testCatalog(t), repo, artifacts)
	e.arch = "amd64"
	e.healthInterval = time.Millisecond

	return e, f, repo
}

// fakeStore is the real store for where an artifact goes, and puts one
// there without a download.
type fakeStore struct {
	*store.Store

	files *host.Fake
	// err makes Add fail, as a download that breaks off does.
	err error
}

func (s *fakeStore) Add(_ context.Context, a store.Artifact) (string, error) {
	if s.err != nil {
		return "", s.err
	}

	dir := s.Dir(a)

	if err := s.files.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		return "", errors.Wrap(err, "could not fake artifact: %s", dir)
	}

	for _, bin := range a.Bins {
		if err := s.files.WriteFile(filepath.Join(dir, "bin", filepath.Base(bin)), []byte("#!/bin/sh\n"), 0o755); err != nil {
			return "", errors.Wrap(err, "could not fake artifact: %s", dir)
		}
	}

	return dir, nil
}

// picture lists everything at and below the roots: every path with its
// type, mode, owner and content. A root that is missing adds nothing. Two
// pictures that are equal show the same files.
func picture(t *testing.T, f *host.Fake, roots ...string) map[string]string {
	t.Helper()

	out := make(map[string]string)

	var walk func(name string)

	walk = func(name string) {
		info, err := f.Lstat(name)
		require.NoError(t, err)

		owner := fmt.Sprintf("%d:%d", info.UID, info.GID)

		switch {
		case info.IsSymlink():
			target, err := f.Readlink(name)
			require.NoError(t, err)

			out[name] = "link " + target

		case info.IsDir():
			out[name] = fmt.Sprintf("dir %04o %s", info.Mode.Perm(), owner)

			names, err := f.ReadDir(name)
			require.NoError(t, err)

			for _, child := range names {
				walk(filepath.Join(name, child))
			}

		default:
			data, err := f.ReadFile(name)
			require.NoError(t, err)

			out[name] = fmt.Sprintf("file %04o %s %s", info.Mode.Perm(), owner, data)
		}
	}

	for _, root := range roots {
		if _, err := f.Lstat(root); err == nil {
			walk(root)
		}
	}

	return out
}
