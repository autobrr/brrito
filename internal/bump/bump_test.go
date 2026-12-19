package bump

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRecipe = `schema      = 1
name        = "app"
description = "An app for tests"
homepage    = "https://example.com"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["app"]

[source.image]
image  = "ghcr.io/example/app"
config = "/config"
owner  = "user"

[service]
exec = "{{bin}}/app"

[health]
http = "/health"
port = "8080"
`

const testUpstream = `schema = 1

[[track]]
from  = "github-release"
repo  = "example/app"
match = '^v(\d+\.\d+\.\d+)$'

[prebuilt]
amd64         = "https://github.com/example/app/releases/download/{{tag}}/app-{{version}}-amd64.tar.gz"
arm64         = "https://github.com/example/app/releases/download/{{tag}}/app-{{version}}-arm64.tar.gz"
checksum      = ["file", "github-digest"]
checksum_file = "https://github.com/example/app/releases/download/{{tag}}/checksums.txt"
verify        = "none"

[image]
tag             = "{{tag}}"
verify          = "cosign"
identity_regexp = '^https://github\.com/example/app/\.github/workflows/release\.yml@refs/tags/v.+$'
issuer          = "https://token.actions.githubusercontent.com"
`

const (
	testDir  = "/recipes/app"
	testWork = "/work"
)

var testNow = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

// world is upstream: GitHub's API and its downloads, a registry, and the
// Servarr API, every host served by one TLS server.
type world struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	releases map[string][]map[string]any
	files    map[string][]byte
	// redirects send a host and path on to a URL.
	redirects map[string]string
	requests  []string
}

func newWorld(t *testing.T) *world {
	t.Helper()

	w := &world{t: t, releases: map[string][]map[string]any{}, files: map[string][]byte{}, redirects: map[string]string{}}
	w.srv = httptest.NewTLSServer(http.HandlerFunc(w.serve))
	t.Cleanup(w.srv.Close)

	return w
}

// client dials the server for every host, as github.com, api.github.com
// and ghcr.io alike.
func (w *world) client() *http.Client {
	transport := w.srv.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, w.srv.Listener.Addr().String())
	}
	// The test server's certificate is for example.com and 127.0.0.1.
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // A test server.

	return &http.Client{Transport: transport}
}

func (w *world) serve(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.requests = append(w.requests, r.Host+r.URL.Path)

	if r.Host == "api.github.com" {
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/releases")

		list := w.releases[repo]
		if r.URL.Query().Get("page") != "1" {
			list = nil
		}

		data, err := json.Marshal(append([]map[string]any{}, list...))
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)

			return
		}

		_, _ = rw.Write(data)

		return
	}

	if to, ok := w.redirects[r.Host+r.URL.Path]; ok {
		http.Redirect(rw, r, to, http.StatusFound)

		return
	}

	data, ok := w.files[r.Host+r.URL.Path]
	if !ok {
		rw.WriteHeader(http.StatusNotFound)

		return
	}

	if r.Host == "ghcr.io" {
		sum := sha256.Sum256(data)
		rw.Header().Set("Docker-Content-Digest", "sha256:"+hex.EncodeToString(sum[:]))
	}

	_, _ = rw.Write(data)
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

// release publishes a release of example/app with a download per
// architecture and a checksum file, an age before testNow.
func (w *world) release(version string, age time.Duration, archs ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	tag := "v" + version
	base := "github.com/example/app/releases/download/" + tag + "/"
	assets := make([]map[string]any, 0, len(archs)+1)

	var sums strings.Builder

	for _, arch := range archs {
		name := "app-" + version + "-" + arch + ".tar.gz"
		data := []byte("app " + version + " " + arch)
		w.files[base+name] = data
		fmt.Fprintf(&sums, "%s  %s\n", sha(data), name)
		assets = append(assets, map[string]any{"name": name, "digest": "sha256:" + sha(data)})
	}

	w.files[base+"checksums.txt"] = []byte(sums.String())

	w.releases["example/app"] = append([]map[string]any{{
		"tag_name":     tag,
		"draft":        false,
		"prerelease":   false,
		"published_at": testNow.Add(-age).Format(time.RFC3339),
		"assets":       assets,
	}}, w.releases["example/app"]...)
}

// image publishes an index under a tag with an image per architecture.
func (w *world) image(tag string, archs ...string) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()

	manifests := make([]map[string]any, 0, len(archs))
	for _, arch := range archs {
		manifests = append(manifests, map[string]any{"platform": map[string]any{"os": "linux", "architecture": arch}})
	}

	data, err := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": manifests})
	require.NoError(w.t, err)

	w.files["ghcr.io/v2/example/app/manifests/"+tag] = data

	return data
}

func (w *world) set(path string, data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.files[path] = data
}

func (w *world) asked(prefix string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	for _, req := range w.requests {
		if strings.HasPrefix(req, prefix) {
			return true
		}
	}

	return false
}

// lockOf is the lock of the versions given, as the world serves them.
func (w *world) lockOf(versions ...string) string {
	lock := recipe.Lock{Schema: 1}

	for _, version := range versions {
		v := recipe.LockVersion{Version: version}

		for _, arch := range []string{"amd64", "arm64"} {
			url := "https://github.com/example/app/releases/download/v" + version + "/app-" + version + "-" + arch + ".tar.gz"
			v.Prebuilt = append(v.Prebuilt, recipe.Artifact{Arch: arch, URL: url, SHA256: sha([]byte("app " + version + " " + arch))})
		}

		v.Images = []recipe.LockImage{{Arch: []string{"amd64", "arm64"}, Image: "ghcr.io/example/app:v" + version, Digest: "sha256:" + strings.Repeat("a", 64)}}
		lock.Versions = append(lock.Versions, v)
	}

	return string(lock.Format(nil))
}

// fixture is a recipe on a fake machine and a bumper of it.
type fixture struct {
	world  *world
	host   *host.Fake
	files  map[string]string
	bumper *Bumper
}

func newFixture(t *testing.T, lock string) *fixture {
	t.Helper()

	f := &fixture{
		world: newWorld(t),
		host:  host.NewFake(),
		files: map[string]string{"recipe.toml": testRecipe, "upstream.toml": testUpstream, "versions.lock": lock},
	}

	require.NoError(t, f.host.MkdirAll(testDir, 0o755))
	require.NoError(t, f.host.MkdirAll(testWork, 0o700))
	require.NoError(t, f.host.WriteFile(testDir+"/versions.lock", []byte(lock), 0o644))

	f.bumper = NewBumper(f.host, f.world.client(), "brrito/test", testWork)
	f.bumper.now = func() time.Time { return testNow }

	return f
}

func (f *fixture) target() Target {
	fsys := fstest.MapFS{}
	for name, data := range f.files {
		fsys[name] = &fstest.MapFile{Data: []byte(data)}
	}

	return Target{Name: "app", FS: fsys, Dir: testDir}
}

func (f *fixture) bump(t *testing.T, opts Options) (*Report, error) {
	t.Helper()

	return f.bumper.Bump(context.Background(), f.target(), opts)
}

func (f *fixture) lock(t *testing.T) *recipe.Lock {
	t.Helper()

	data, err := f.host.ReadFile(testDir + "/versions.lock")
	require.NoError(t, err)

	files := fstest.MapFS{}
	for name, content := range f.files {
		files[name] = &fstest.MapFile{Data: []byte(content)}
	}

	files["versions.lock"] = &fstest.MapFile{Data: data}

	r, err := recipe.Parse(files)
	require.NoError(t, err)

	return r.Lock
}

func versionsOf(lock *recipe.Lock) []string {
	out := make([]string, 0, len(lock.Versions))
	for _, v := range lock.Versions {
		out = append(out, v.Version)
	}

	return out
}

func TestBump_Added(t *testing.T) {
	f := newFixture(t, "")
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.world.release("1.2.0", 72*time.Hour, "amd64", "arm64")
	index := f.world.image("v1.2.0", "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("1.1.0", "1.0.0")
	require.NoError(t, f.host.WriteFile(testDir+"/versions.lock", []byte(f.files["versions.lock"]), 0o644))

	report, err := f.bump(t, Options{})
	require.NoError(t, err)

	assert.Equal(t, []TrackReport{{
		Track:  `github-release example/app ^v(\d+\.\d+\.\d+)$`,
		Status: StatusAdded,
		Locked: "1.1.0",
		Newest: "1.2.0",
		Added:  "1.2.0",
	}}, report.Tracks)
	assert.Equal(t, []string{"1.0.0"}, report.Dropped, "keep is two by default")
	assert.True(t, report.Written)

	require.Len(t, report.Added, 1)
	added := report.Added[0]
	require.Len(t, added.Prebuilt, 2)
	assert.Equal(t, PrebuiltPin{
		Arch:      "amd64",
		URL:       "https://github.com/example/app/releases/download/v1.2.0/app-1.2.0-amd64.tar.gz",
		SHA256:    sha([]byte("app 1.2.0 amd64")),
		Checksums: []string{"file (sha256)", "github-digest", "download"},
		Verified:  "none",
	}, added.Prebuilt[0])
	require.Len(t, added.Images, 1)
	assert.Equal(t, "sha256:"+sha(index), added.Images[0].Digest, "the digest is the hash of the index the registry sent")

	lock := f.lock(t)
	assert.Equal(t, []string{"1.2.0", "1.1.0"}, versionsOf(lock))
	assert.Equal(t, recipe.LockImage{Arch: []string{"amd64", "arm64"}, Image: "ghcr.io/example/app:v1.2.0", Digest: "sha256:" + sha(index)}, lock.Versions[0].Images[0])

	// The lock is written in its canonical form.
	data, err := f.host.ReadFile(testDir + "/versions.lock")
	require.NoError(t, err)
	assert.Equal(t, string(lock.Format(nil)), string(data))

	// cosign checks the image by its digest, against the identity
	// upstream.toml names, and is asked once whether it runs at all.
	commands := f.host.Commands()
	require.Len(t, commands, 2)
	assert.Equal(t, host.Command{Name: "cosign", Args: []string{"version"}}, commands[0])
	assert.Equal(t, host.Command{Name: "cosign", Args: []string{
		"verify", "--certificate-oidc-issuer", "https://token.actions.githubusercontent.com",
		"--certificate-identity-regexp", `^https://github\.com/example/app/\.github/workflows/release\.yml@refs/tags/v.+$`,
		"ghcr.io/example/app@sha256:" + sha(index),
	}}, commands[1])

	// What was downloaded is gone from the work directory.
	entries, err := f.host.ReadDir(testWork)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestBump_Current(t *testing.T) {
	f := newFixture(t, "")
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("1.1.0", "1.0.0")
	require.NoError(t, f.host.WriteFile(testDir+"/versions.lock", []byte(f.files["versions.lock"]), 0o644))

	report, err := f.bump(t, Options{})
	require.NoError(t, err)

	assert.False(t, report.Changed())
	assert.False(t, report.Written)
	assert.Equal(t, StatusCurrent, report.Tracks[0].Status)
	assert.Equal(t, "1.1.0", report.Tracks[0].Newest)
	assert.False(t, f.world.asked("github.com/"), "nothing is downloaded")
	assert.Empty(t, f.host.Commands())
}

// A version younger than the track's wait is left for a later run, and an
// older one past it is taken.
func TestBump_Wait(t *testing.T) {
	f := newFixture(t, "")
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 49*time.Hour, "amd64", "arm64")
	f.world.release("1.2.0", 47*time.Hour, "amd64", "arm64")
	f.world.image("v1.1.0", "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("1.0.0")

	report, err := f.bump(t, Options{DryRun: true})
	require.NoError(t, err)

	assert.Equal(t, StatusAdded, report.Tracks[0].Status)
	assert.Equal(t, "1.2.0", report.Tracks[0].Newest)
	assert.Equal(t, "1.1.0", report.Tracks[0].Added)
	assert.Empty(t, report.Dropped)
	assert.False(t, report.Written, "a dry run writes nothing")

	data, err := f.host.ReadFile(testDir + "/versions.lock")
	require.NoError(t, err)
	assert.Empty(t, string(data))

	// With nothing past the wait, the track waits.
	f.files["versions.lock"] = f.world.lockOf("1.1.0", "1.0.0")

	report, err = f.bump(t, Options{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, StatusWaiting, report.Tracks[0].Status)
	assert.Equal(t, "1.2.0 is 47h0m0s old, and the track waits 48h0m0s", report.Tracks[0].Detail)
	assert.False(t, report.Changed())
}

// A prerelease is not of a stable track, and a tag match refuses is never
// read.
func TestBump_Filtered(t *testing.T) {
	f := newFixture(t, "")
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.world.releases["example/app"][0]["prerelease"] = true
	f.world.releases["example/app"] = append([]map[string]any{{"tag_name": "v1.3.0-rc1", "published_at": testNow.Add(-240 * time.Hour).Format(time.RFC3339)}}, f.world.releases["example/app"]...)
	f.files["versions.lock"] = f.world.lockOf("1.0.0")

	report, err := f.bump(t, Options{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, StatusCurrent, report.Tracks[0].Status)
	assert.Equal(t, "1.0.0", report.Tracks[0].Newest)
}

// A download upstream lacks leaves the version out, and a missing image
// leaves the image out.
// A recipe with no lock yet gets its first version, as an author pins it
// with the tool the bot uses.
func TestBump_FirstLock(t *testing.T) {
	f := newFixture(t, "")
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.world.image("v1.1.0", "amd64", "arm64")

	// A lock of no versions, as an author may start one.
	f.files["versions.lock"] = "schema = 1\n"

	report, err := f.bump(t, Options{DryRun: true})
	require.NoError(t, err)
	require.Len(t, report.Tracks, 1)
	assert.Equal(t, StatusAdded, report.Tracks[0].Status)
	assert.Empty(t, report.Tracks[0].Locked)

	// No lock at all.
	delete(f.files, "versions.lock")
	require.NoError(t, f.host.Remove(testDir+"/versions.lock"))

	report, err = f.bump(t, Options{})
	require.NoError(t, err)
	assert.True(t, report.Written)

	assert.Equal(t, []string{"1.1.0"}, versionsOf(f.lock(t)))

	info, err := f.host.Lstat(testDir + "/versions.lock")
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o644), info.Mode.Perm())
}

// An image's identity is filled in as a download's is, per version.
func TestBump_ImageIdentity(t *testing.T) {
	f := newFixture(t, "")
	f.files["upstream.toml"] = strings.Replace(f.files["upstream.toml"],
		`identity_regexp = '^https://github\.com/example/app/\.github/workflows/release\.yml@refs/tags/v.+$'`,
		`identity        = "https://github.com/example/app/.github/workflows/release.yml@refs/tags/{{tag}}"`, 1)
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.world.image("v1.1.0", "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("1.0.0")

	_, err := f.bump(t, Options{DryRun: true})
	require.NoError(t, err)

	commands := f.host.Commands()
	require.Len(t, commands, 2)
	assert.Contains(t, commands[1].Args, "https://github.com/example/app/.github/workflows/release.yml@refs/tags/v1.1.0")
}

// The Servarr update API is a second source of the hash, and lists the
// newest few builds only: a version it no longer lists is not pinned, and
// a hash it disagrees with is ErrChecksum.
func TestBump_Servarr(t *testing.T) {
	for _, tt := range []struct {
		name   string
		hash   func(sum string) string
		listed bool
		want   string
	}{
		{name: "agrees", hash: strings.ToUpper, listed: true},
		{name: "disagrees", hash: func(string) string { return strings.Repeat("0", 64) }, listed: true, want: "and the Servarr update API says"},
		{name: "unlisted", hash: strings.ToUpper},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, "")
			f.files["upstream.toml"] = strings.Replace(f.files["upstream.toml"],
				`checksum      = ["file", "github-digest"]`,
				`checksum      = ["file", "servarr"]
servarr       = { amd64 = "https://servarr.example.com/x64", arm64 = "https://servarr.example.com/arm64" }`, 1)
			f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
			f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
			f.world.image("v1.1.0", "amd64", "arm64")
			f.files["versions.lock"] = f.world.lockOf("1.0.0")

			for arch, path := range map[string]string{"amd64": "x64", "arm64": "arm64"} {
				url := "https://github.com/example/app/releases/download/v1.1.0/app-1.1.0-" + arch + ".tar.gz"
				if !tt.listed {
					url = "https://github.com/example/app/releases/download/v1.2.0/app-1.2.0-" + arch + ".tar.gz"
				}

				data, err := json.Marshal([]map[string]string{{"url": url, "hash": tt.hash(sha([]byte("app 1.1.0 " + arch)))}})
				require.NoError(t, err)
				f.world.set("servarr.example.com/"+path, data)
			}

			report, err := f.bump(t, Options{DryRun: true})
			if tt.want != "" {
				require.Error(t, err)
				assert.ErrorIs(t, err, ErrChecksum)
				assert.Contains(t, err.Error(), tt.want)

				return
			}

			require.NoError(t, err)

			if !tt.listed {
				assert.Equal(t, StatusIncomplete, report.Tracks[0].Status)
				assert.Contains(t, report.Tracks[0].Detail, "no longer lists it")
				assert.Empty(t, report.Added)

				return
			}

			require.Len(t, report.Added, 1)
			assert.Equal(t, []string{"file (sha256)", "servarr", "download"}, report.Added[0].Prebuilt[0].Checksums)
		})
	}
}

// cosign-blob checks the signature of the checksum file the hashes come
// from, with the certificate beside it and the identity of the release.
func TestBump_CosignBlob(t *testing.T) {
	f := newFixture(t, "")
	f.files["upstream.toml"] = strings.Replace(f.files["upstream.toml"], `verify        = "none"`, `verify        = "cosign-blob"
signature     = "https://github.com/example/app/releases/download/{{tag}}/checksums.txt.sig"
certificate   = "https://github.com/example/app/releases/download/{{tag}}/checksums.txt.pem"
identity      = "https://github.com/example/app/.github/workflows/release.yml@refs/tags/{{tag}}"
issuer        = "https://token.actions.githubusercontent.com"`, 1)
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.world.set("github.com/example/app/releases/download/v1.1.0/checksums.txt.sig", []byte("sig"))
	f.world.set("github.com/example/app/releases/download/v1.1.0/checksums.txt.pem", []byte("pem"))
	f.world.image("v1.1.0", "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("1.0.0")

	report, err := f.bump(t, Options{DryRun: true})
	require.NoError(t, err)
	require.Len(t, report.Added, 1)
	assert.Equal(t, "cosign-blob of checksums.txt by https://github.com/example/app/.github/workflows/release.yml@refs/tags/v1.1.0", report.Added[0].Prebuilt[0].Verified)

	var blob *host.Command

	for _, c := range f.host.Commands() {
		if len(c.Args) > 0 && c.Args[0] == "verify-blob" {
			blob = &c

			break
		}
	}

	require.NotNil(t, blob, "cosign verify-blob runs")
	require.Len(t, blob.Args, 10)
	assert.Equal(t, []string{"verify-blob", "--certificate"}, blob.Args[:2])
	assert.Equal(t, []string{"--signature"}, blob.Args[3:4])
	assert.Equal(t, []string{
		"--certificate-oidc-issuer", "https://token.actions.githubusercontent.com",
		"--certificate-identity", "https://github.com/example/app/.github/workflows/release.yml@refs/tags/v1.1.0",
	}, blob.Args[5:9])

	// cosign reads the files bump kept of the release, which the work
	// directory no longer holds once bump is done.
	for at, name := range map[int]string{2: "checksums.txt.pem", 4: "checksums.txt.sig", 9: "checksums.txt"} {
		assert.True(t, strings.HasPrefix(blob.Args[at], testWork+"/"), blob.Args[at])
		assert.Equal(t, name, path.Base(blob.Args[at]))
	}

	entries, err := f.host.ReadDir(testWork)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A download may move to another host, as GitHub's go to its object store,
// and only over https: bytes that came in the clear are no one's to pin.
func TestBump_Redirect(t *testing.T) {
	for _, tt := range []struct {
		name, to, want string
	}{
		{name: "https", to: "https://objects.example.com/app-amd64"},
		{name: "http", to: "http://mirror.example.com/app-amd64", want: "redirects to http://mirror.example.com/app-amd64, which is not https"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, "")
			f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
			f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
			f.world.image("v1.1.0", "amd64", "arm64")
			f.files["versions.lock"] = f.world.lockOf("1.0.0")

			from := "github.com/example/app/releases/download/v1.1.0/app-1.1.0-amd64.tar.gz"
			f.world.set("objects.example.com/app-amd64", f.world.files[from])
			f.world.set("mirror.example.com/app-amd64", f.world.files[from])
			f.world.redirects[from] = tt.to

			report, err := f.bump(t, Options{})
			if tt.want != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.want)

				return
			}

			require.NoError(t, err)
			require.Len(t, report.Added, 1)
			assert.Equal(t, sha(f.world.files[from]), report.Added[0].Prebuilt[0].SHA256)
		})
	}
}

func TestBump_Missing(t *testing.T) {
	t.Run("download", func(t *testing.T) {
		f := newFixture(t, "")
		f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
		f.world.release("1.1.0", 10*24*time.Hour, "amd64")
		f.files["versions.lock"] = f.world.lockOf("1.0.0")

		report, err := f.bump(t, Options{})
		require.NoError(t, err)

		assert.False(t, report.Changed())
		assert.Equal(t, StatusIncomplete, report.Tracks[0].Status)
		assert.Contains(t, report.Tracks[0].Detail, "app-1.1.0-arm64.tar.gz: not published")
		assert.False(t, f.world.asked("ghcr.io/"), "no image is asked for a version that is not going in")
	})

	t.Run("image", func(t *testing.T) {
		f := newFixture(t, "")
		f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
		f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
		f.files["versions.lock"] = f.world.lockOf("1.0.0")

		report, err := f.bump(t, Options{})
		require.NoError(t, err)

		require.Len(t, report.Added, 1)
		assert.Empty(t, report.Added[0].Images)
		assert.Equal(t, []Skipped{{Kind: "image", Reason: "image ghcr.io/example/app:v1.1.0: not published, so the version goes in without one"}}, report.Added[0].Skipped)
		assert.Empty(t, f.lock(t).Versions[0].Images)
	})

	t.Run("image_arch", func(t *testing.T) {
		f := newFixture(t, "")
		f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
		f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
		f.world.image("v1.1.0", "amd64")
		f.files["versions.lock"] = f.world.lockOf("1.0.0")

		report, err := f.bump(t, Options{DryRun: true})
		require.NoError(t, err)
		require.Len(t, report.Added, 1)
		assert.Equal(t, "image", report.Added[0].Skipped[0].Kind)
		assert.Contains(t, report.Added[0].Skipped[0].Reason, "has no arm64 image")
	})
}

// A hash that disagrees with its bytes fails the run, and nothing is
// written.
func TestBump_HashDisagrees(t *testing.T) {
	tests := []struct {
		name string
		edit func(w *world)
		want string
		// A hash that disagrees is ErrChecksum, which the bot reports
		// apart; a file that names no hash is a failure to ask.
		disagree bool
	}{
		{
			name: "file",
			edit: func(w *world) {
				w.set("github.com/example/app/releases/download/v1.1.0/checksums.txt", []byte(strings.Repeat("0", 64)+"  app-1.1.0-amd64.tar.gz\n"))
			},
			want:     "and checksum file https://github.com/example/app/releases/download/v1.1.0/checksums.txt says " + strings.Repeat("0", 64),
			disagree: true,
		},
		{
			name: "file_without_line",
			edit: func(w *world) {
				w.set("github.com/example/app/releases/download/v1.1.0/checksums.txt", []byte(""))
			},
			want: "has no line for app-1.1.0-amd64.tar.gz",
		},
		{
			name: "digest",
			edit: func(w *world) {
				w.releases["example/app"][0]["assets"].([]map[string]any)[0]["digest"] = "sha256:" + strings.Repeat("0", 64)
			},
			want:     "and GitHub gives the asset digest 'sha256:" + strings.Repeat("0", 64) + "'",
			disagree: true,
		},
		{
			// The bytes changed after upstream hashed them.
			name: "bytes",
			edit: func(w *world) {
				w.set("github.com/example/app/releases/download/v1.1.0/app-1.1.0-arm64.tar.gz", []byte("something else"))
			},
			want:     "arm64 download",
			disagree: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, "")
			f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
			f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
			f.world.image("v1.1.0", "amd64", "arm64")
			f.files["versions.lock"] = f.world.lockOf("1.0.0")
			tt.edit(f.world)

			_, err := f.bump(t, Options{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.Contains(t, err.Error(), "could not pin app 1.1.0")
			assert.Equal(t, tt.disagree, errors.Is(err, ErrChecksum), err)

			data, err := f.host.ReadFile(testDir + "/versions.lock")
			require.NoError(t, err)
			assert.Empty(t, string(data), "nothing is written")
		})
	}
}

func TestBump_Verify(t *testing.T) {
	setup := func(t *testing.T) *fixture {
		t.Helper()

		f := newFixture(t, "")
		f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
		f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
		f.world.image("v1.1.0", "amd64", "arm64")
		f.files["versions.lock"] = f.world.lockOf("1.0.0")

		return f
	}

	t.Run("fails", func(t *testing.T) {
		f := setup(t)
		f.host.OnRun(func(cmd host.Command) (host.Result, error) {
			if cmd.Args[0] == "verify" {
				return host.Result{ExitCode: 1, Stderr: "no matching signatures\n"}, nil
			}

			return host.Result{}, nil
		})

		_, err := f.bump(t, Options{})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrSignature)
		assert.Contains(t, err.Error(), "cosign verify")
		assert.Contains(t, err.Error(), "exited 1: no matching signatures")
	})

	t.Run("no_tool", func(t *testing.T) {
		f := setup(t)
		f.host.OnRun(func(host.Command) (host.Result, error) {
			return host.Result{}, errors.New(`exec: "cosign": executable file not found in $PATH`)
		})

		_, err := f.bump(t, Options{})
		require.ErrorIs(t, err, ErrNoTool)
		assert.True(t, errors.IsInvalid(err))
		assert.Contains(t, err.Error(), "install it, or bump with --no-verify")
	})

	t.Run("no_verify", func(t *testing.T) {
		f := setup(t)

		report, err := f.bump(t, Options{NoVerify: true})
		require.NoError(t, err)
		assert.Equal(t, "not checked: --no-verify", report.Added[0].Images[0].Verified)
		assert.Empty(t, f.host.Commands())
	})
}

// --version pins a version whatever its age, and the one it pins stays
// whatever keep says.
func TestBump_Version(t *testing.T) {
	f := newFixture(t, "")
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.0.5", 20*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.world.release("1.2.0", time.Hour, "amd64", "arm64")
	f.world.image("v1.0.5", "amd64", "arm64")
	f.world.image("v1.2.0", "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("1.1.0", "1.0.0")
	require.NoError(t, f.host.WriteFile(testDir+"/versions.lock", []byte(f.files["versions.lock"]), 0o644))

	report, err := f.bump(t, Options{Version: "1.0.5"})
	require.NoError(t, err)
	assert.Equal(t, "1.0.5", report.Tracks[0].Added)
	assert.Equal(t, []string{"1.0.0"}, report.Dropped)
	assert.Equal(t, []string{"1.1.0", "1.0.5"}, versionsOf(f.lock(t)), "in its place by number")

	report, err = f.bump(t, Options{Version: "1.2.0", DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, "1.2.0", report.Tracks[0].Added, "a young version is pinned when it is named")

	report, err = f.bump(t, Options{Version: "1.1.0", DryRun: true})
	require.NoError(t, err)
	assert.False(t, report.Changed())
	assert.Equal(t, "1.1.0 is in the lock", report.Tracks[0].Detail)

	_, err = f.bump(t, Options{Version: "9.9.9", DryRun: true})
	require.Error(t, err)
	assert.True(t, errors.IsInvalid(err))
}

// A recipe of the binary, which has no directory, is looked at and never
// written. A lock that is a symlink is left alone.
func TestBump_NoWrite(t *testing.T) {
	f := newFixture(t, "")
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.world.image("v1.1.0", "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("1.0.0")

	target := f.target()
	target.Dir = ""

	report, err := f.bumper.Bump(context.Background(), target, Options{})
	require.NoError(t, err)
	assert.True(t, report.Changed())
	assert.False(t, report.Written)

	require.NoError(t, f.host.Remove(testDir+"/versions.lock"))
	require.NoError(t, f.host.Symlink("/elsewhere/versions.lock", testDir+"/versions.lock"))

	_, err = f.bump(t, Options{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a symlink")
}

const testVariantRecipe = `schema      = 1
name        = "app"
description = "An app for tests"
homepage    = "https://example.com"

[variants.lib]
values  = ["1.2", "2.1"]
default = "2.1"

[source]
default = "prebuilt"

[source.prebuilt]
format = "binary"
bins   = ["app"]

[service]
exec = "{{bin}}/app"

[health]
http = "/health"
port = "8080"
`

const testVariantUpstream = `schema = 1

[[track]]
from    = "github-release"
repo    = "example/app"
match   = '^release-(\d+\.\d+\.\d+)_v(?P<lib>\d+\.\d+)\.\d+$'
channel = "prerelease"
keep    = 3

[prebuilt]
amd64    = "https://github.com/example/app/releases/download/{{tag}}/x86_64-app"
arm64    = "https://github.com/example/app/releases/download/{{tag}}/aarch64-app"
checksum = ["github-digest"]
verify   = "attestation"
`

// variantRelease publishes a release of one version on one line of lib,
// with a binary per architecture.
func (w *world) variantRelease(tag string, age time.Duration, prerelease bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	assets := make([]map[string]any, 0, 2)

	for _, name := range []string{"x86_64-app", "aarch64-app"} {
		data := []byte(tag + " " + name)
		w.files["github.com/example/app/releases/download/"+tag+"/"+name] = data
		assets = append(assets, map[string]any{"name": name, "digest": "sha256:" + sha(data)})
	}

	w.releases["example/app"] = append([]map[string]any{{
		"tag_name":     tag,
		"prerelease":   prerelease,
		"published_at": testNow.Add(-age).Format(time.RFC3339),
		"assets":       assets,
	}}, w.releases["example/app"]...)
}

func variantLock(versions ...string) string {
	lock := recipe.Lock{Schema: 1}

	for _, version := range versions {
		v := recipe.LockVersion{Version: version}

		for _, lib := range []string{"1.2", "2.1"} {
			for _, arch := range []string{"amd64", "arm64"} {
				v.Prebuilt = append(v.Prebuilt, recipe.Artifact{
					Arch:     arch,
					Variants: map[string]string{"lib": lib},
					URL:      "https://github.com/example/app/releases/download/release-" + version + "_v" + lib + ".0/" + arch,
					SHA256:   strings.Repeat("1", 64),
				})
			}
		}

		lock.Versions = append(lock.Versions, v)
	}

	return string(lock.Format(map[string]recipe.Variant{"lib": {Values: []string{"1.2", "2.1"}}}))
}

func TestBump_Variants(t *testing.T) {
	f := newFixture(t, "")
	f.files["recipe.toml"] = testVariantRecipe
	f.files["upstream.toml"] = testVariantUpstream
	f.files["versions.lock"] = variantLock("1.0.0")

	f.world.variantRelease("release-1.0.0_v2.1.3", 30*24*time.Hour, false)
	f.world.variantRelease("release-1.1.0_v1.2.20", 10*24*time.Hour, true)
	// A line the recipe does not offer is read no further.
	f.world.variantRelease("release-1.1.0_v2.0.16", 10*24*time.Hour, true)

	report, err := f.bump(t, Options{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, StatusIncomplete, report.Tracks[0].Status, "lib 2.1 of 1.1.0 is not out")
	assert.Equal(t, "1.1.0 has no release for lib=2.1", report.Tracks[0].Detail)
	assert.False(t, f.world.asked("github.com/"))

	f.world.variantRelease("release-1.1.0_v2.1.2", 9*24*time.Hour, false)
	// The newest tag per line is taken.
	f.world.variantRelease("release-1.1.0_v2.1.3", 3*24*time.Hour, false)

	report, err = f.bump(t, Options{})
	require.NoError(t, err)
	require.Len(t, report.Added, 1)

	urls := make([]string, 0, len(report.Added[0].Prebuilt))
	for _, pin := range report.Added[0].Prebuilt {
		urls = append(urls, pin.Variants["lib"]+" "+pin.Arch+" "+pin.URL)
	}

	assert.Equal(t, []string{
		"1.2 amd64 https://github.com/example/app/releases/download/release-1.1.0_v1.2.20/x86_64-app",
		"1.2 arm64 https://github.com/example/app/releases/download/release-1.1.0_v1.2.20/aarch64-app",
		"2.1 amd64 https://github.com/example/app/releases/download/release-1.1.0_v2.1.3/x86_64-app",
		"2.1 arm64 https://github.com/example/app/releases/download/release-1.1.0_v2.1.3/aarch64-app",
	}, urls)

	// gh checks each download's attestation against the repository.
	var verified []string

	for _, cmd := range f.host.Commands() {
		if len(cmd.Args) > 2 && cmd.Args[0] == "attestation" {
			assert.Equal(t, []string{"--repo", "example/app"}, cmd.Args[3:])
			verified = append(verified, cmd.Args[2])
		}
	}

	assert.Len(t, verified, 4)
	assert.Equal(t, "attestation of example/app", report.Added[0].Prebuilt[0].Verified)
	assert.Equal(t, []string{"1.1.0", "1.0.0"}, versionsOf(f.lock(t)), "keep is three")
}

// Two tracks of one repository: each version of the lock is of the track
// upstream lists it under, and keep counts within a track.
func TestBump_Tracks(t *testing.T) {
	f := newFixture(t, "")
	f.files["upstream.toml"] = strings.Replace(testUpstream, `match = '^v(\d+\.\d+\.\d+)$'`, `match = '^v(2\.\d+\.\d+)$'
keep  = 1`, 1) + `
[[track]]
from  = "github-release"
repo  = "example/app"
match = '^v(1\.\d+\.\d+)$'
keep  = 1
`
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("2.0.0", 20*24*time.Hour, "amd64", "arm64")
	f.world.release("1.0.1", 10*24*time.Hour, "amd64", "arm64")
	f.world.image("v1.0.1", "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("2.0.0", "1.0.0")
	require.NoError(t, f.host.WriteFile(testDir+"/versions.lock", []byte(f.files["versions.lock"]), 0o644))

	report, err := f.bump(t, Options{})
	require.NoError(t, err)
	assert.Equal(t, StatusCurrent, report.Tracks[0].Status)
	assert.Equal(t, "2.0.0", report.Tracks[0].Locked)
	assert.Equal(t, StatusAdded, report.Tracks[1].Status)
	assert.Equal(t, []string{"1.0.0"}, report.Dropped, "2.0.0 is no newer version of 1's track")
	assert.Equal(t, []string{"2.0.0", "1.0.1"}, versionsOf(f.lock(t)))

	// A version of the lock upstream lists under no track cannot be
	// counted, and fails the run.
	f.files["versions.lock"] = f.world.lockOf("2.0.0", "0.9.0")

	_, err = f.bump(t, Options{DryRun: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "version 0.9.0 of the lock is in no track")
}

// A version goes only once every kind of source it has has keep newer
// versions, so a build waiting for its download never pushes out the last
// download.
func TestDrop(t *testing.T) {
	prebuilt := []recipe.Artifact{{Arch: "amd64"}}
	build := []recipe.LockBuild{{}}

	lock := &recipe.Lock{Versions: []recipe.LockVersion{
		{Version: "4", Builds: build},
		{Version: "3", Builds: build},
		{Version: "2", Prebuilt: prebuilt, Builds: build},
		{Version: "1", Prebuilt: prebuilt, Builds: build},
		{Version: "0", Prebuilt: prebuilt},
	}}
	all := []string{"4", "3", "2", "1", "0"}

	assert.Equal(t, []string{"0"}, drop(lock, all, "4", 2), "1 is one of the two newest downloads")
	assert.Empty(t, drop(lock, all, "4", 3))
	assert.Equal(t, []string{"3", "1", "0"}, drop(lock, all, "4", 1), "2 has the newest download")
	assert.Empty(t, drop(lock, []string{"1", "0"}, "1", 2), "a version of another track is not counted")
}

func TestCompareVersions(t *testing.T) {
	assert.Positive(t, compareVersions("1.10.0", "1.9.0"))
	assert.Positive(t, compareVersions("5.0.0.3119", "5.0.0.3041"))
	assert.Positive(t, compareVersions("1.0.0", "1.0.0-rc1"), "a release goes after its candidates")
	assert.Negative(t, compareVersions("1.0", "1.0.1"))
	assert.Zero(t, compareVersions("2.11.9", "2.11.9"))
}

func TestChecksumLine(t *testing.T) {
	sum256, sum512 := strings.Repeat("a", 64), strings.Repeat("B", 128)
	file := []byte(sum256 + "  app-1.0.0.tar.gz\n" + sum512 + " *app-1.0.0.zip\nnot a line\n" + strings.Repeat("c", 63) + "  short.tar.gz\n")

	got, ok := checksumLine(file, "app-1.0.0.tar.gz")
	assert.True(t, ok)
	assert.Equal(t, sum256, got)

	got, ok = checksumLine(file, "app-1.0.0.zip")
	assert.True(t, ok)
	assert.Equal(t, strings.ToLower(sum512), got, "binary mode, and upper case")

	_, ok = checksumLine(file, "short.tar.gz")
	assert.False(t, ok)

	_, ok = checksumLine(file, "app-1.0.0")
	assert.False(t, ok)
}

// The sha512 of Caddy's checksum file is held to the bytes as a sha256 is.
func TestBump_ChecksumSHA512(t *testing.T) {
	f := newFixture(t, "")
	f.world.release("1.0.0", 30*24*time.Hour, "amd64", "arm64")
	f.world.release("1.1.0", 10*24*time.Hour, "amd64", "arm64")
	f.world.image("v1.1.0", "amd64", "arm64")
	f.files["versions.lock"] = f.world.lockOf("1.0.0")

	var sums strings.Builder

	for _, arch := range []string{"amd64", "arm64"} {
		sum := sha512.Sum512([]byte("app 1.1.0 " + arch))
		fmt.Fprintf(&sums, "%s  app-1.1.0-%s.tar.gz\n", hex.EncodeToString(sum[:]), arch)
	}

	f.world.set("github.com/example/app/releases/download/v1.1.0/checksums.txt", []byte(sums.String()))

	report, err := f.bump(t, Options{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"file (sha512)", "github-digest", "download"}, report.Added[0].Prebuilt[0].Checksums)
	assert.Equal(t, sha([]byte("app 1.1.0 amd64")), report.Added[0].Prebuilt[0].SHA256)
}

func TestBump_Refused(t *testing.T) {
	f := newFixture(t, "")
	f.files["recipe.toml"] = "schema      = 1\nname        = \"app\"\ndescription = \"Web server\"\nhomepage    = \"https://example.com\"\n\n[source]\ndefault = \"package\"\n\n[source.package]\nname = \"app\"\n"
	delete(f.files, "versions.lock")

	_, err := f.bump(t, Options{})
	require.Error(t, err)
	assert.True(t, errors.IsInvalid(err))
	assert.Contains(t, err.Error(), "comes as a package")
	assert.Empty(t, f.world.requests, "upstream is not asked")
}
