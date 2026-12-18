package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const demoBuildSource = `
[source.build]
script   = "build/build.sh"
bins     = ["bin/demo"]
builders = ["host"]

[source.build.host]
packages = ["build-essential"]
`

// demoBuildLock is the demo lock with a version that has a build alone.
const demoBuildLock = demoLock + demoBuildVersion

// demoBuildVersion is a version of the demo app that the lock has as a build
// alone, older than every download.
const demoBuildVersion = `
[[version]]
version = "0.9.0"

[[version.build]]

[[version.build.source]]
name   = "demo"
url    = "https://example.com/demo-0.9.0.tar.gz"
sha256 = "` + testSHA256 + `"
`

// withBuild gives the demo recipe a build beside its download, or as its one
// source when alone is set.
func withBuild(t *testing.T, e *Engine, defaultKind string, alone bool) {
	t.Helper()

	const prebuilt = "[source.prebuilt]\nbins = [\"demo\"]\n"
	require.Contains(t, demoRecipe, prebuilt)

	recipeTOML := strings.Replace(demoRecipe, prebuilt, prebuilt+demoBuildSource, 1)
	lock := demoBuildLock

	if alone {
		recipeTOML = strings.Replace(demoRecipe, prebuilt, demoBuildSource, 1)
		lock = "schema = 1\n" + demoBuildVersion
	}

	recipeTOML = strings.Replace(recipeTOML, `default = "prebuilt"`, `default = "`+defaultKind+`"`, 1)

	c, err := catalog.NewCatalog(fstest.MapFS{
		"demo/recipe.toml":            {Data: []byte(recipeTOML)},
		"demo/versions.lock":          {Data: []byte(lock)},
		"demo/build/build.sh":         {Data: []byte("#!/bin/sh\nmake install PREFIX=\"$BRRITO_OUT\"\n")},
		"demo/templates/config.toml":  {Data: []byte("host = \"{{inputs.host}}\"\nport = {{inputs.port}}\n")},
		"demo/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
	})
	require.NoError(t, err)

	e.recipes = c
}

// A recipe that lists a build beside its download installs the download.
func TestInstall_BuildBesideTheDownload(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)
	withBuild(t, e, recipe.SourcePrebuilt, false)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)
	assert.Equal(t, recipe.SourcePrebuilt, instance.Source)
	assert.Equal(t, "2.0.0", instance.Version)

	// A version the lock has as a build alone is no download.
	_, err = e.Plan(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "0.9.0"})
	require.Error(t, err)
	assert.True(t, errors.IsInvalid(err))
}

const (
	forgeDigest = "2222222222222222222222222222222222222222222222222222222222222222"
	forgeImage  = "docker.io/library/alpine@sha256:" + forgeDigest
	forgeUnit   = "brrito-forge.service"
	forgeLink   = testStateDir + "/instances/ze0s/forge/current"
	forgeTree   = testStateDir + "/cache/build/tree"
	forgePatch  = testPatchesDir + "/forge/010-mine.patch"

	testPatchesDir = "/etc/brrito/patches"

	debian13 = "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nVERSION_ID=\"13\"\nID=debian\n"

	// forgeRecipe is an app brrito can compile, in a container or on the
	// machine, beside a download of it. The container build compiles a
	// library the host build takes from apt, and the recipe patches it.
	forgeRecipe = `
schema      = 1
name        = "forge"
description = "An app brrito compiles"

[inputs.port]
type    = "port"
default = 9090

[variants.tls]
values  = ["openssl", "wolfssl"]
default = "openssl"

[source]
default = "prebuilt"

[source.prebuilt]
format = "binary"
bins   = ["forge"]

[source.build]
script   = "build/build.sh"
patches  = ["build/patches/qt/010-qt.patch"]
bins     = ["bin/forge"]
builders = ["container", "host"]

[source.build.container]
image    = "docker.io/library/alpine:3.23@sha256:` + forgeDigest + `"
packages = ["build-base"]

[source.build.host]
packages = ["build-essential"]
runtime  = ["libssl3"]

[source.build.host.unsupported]
debian-12                  = "it ships an old compiler"
"ubuntu-24.04 tls=wolfssl" = "its wolfSSL is too old"

[service]
exec = "{{bin}}/forge --port={{inputs.port}}"

[health]
http = "/"
port = "{{inputs.port}}"
`

	forgeDiff = `--- a/main.c
+++ b/main.c
@@ -1,3 +1,3 @@
 int main(void) {
-    return 0;
+    return 1;
 }
`
)

var (
	forgeKey     = state.Key{Owner: "ze0s", Name: "forge"}
	forgeRequest = Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild}
)

// forge is a machine that can build the forge recipe: its mirrors have the
// packages, its registry the builder image, and its fake compiler writes a
// program that says what it was built from.
type forge struct {
	e    *Engine
	f    *host.Fake
	repo *state.Repo
	// tarballs holds each source's tarball by its URL.
	tarballs map[string][]byte
	// compiles counts the runs of the build's script.
	compiles int
	events   *[]string
}

func (m *forge) Do(req *http.Request) (*http.Response, error) {
	data, ok := m.tarballs[req.URL.String()]
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: http.NoBody}, nil
	}

	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func forgeTarball(t *testing.T, name, version string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for _, file := range []struct{ name, body string }{{"VERSION", version + "\n"}, {"main.c", "int main(void) {\n    return 0;\n}\n"}} {
		require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name + "-" + version + "/" + file.name, Mode: 0o644, Size: int64(len(file.body))}))

		_, err := tw.Write([]byte(file.body))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	return buf.Bytes()
}

// forgeCatalog is the forge recipe with a lock of the versions, each with a
// download and a build of both variant values, and a Podman recipe.
func (m *forge) catalog(t *testing.T, versions ...string) *catalog.Catalog {
	t.Helper()

	source := func(name, version, suffix string) string {
		url := "https://example.com/" + name + "-" + version + ".tar.gz"
		m.tarballs[url] = forgeTarball(t, name, version)
		sum := sha256.Sum256(m.tarballs[url])

		return fmt.Sprintf("[[version.build.source]]\nname   = %q\nurl    = %q\nsha256 = %q\n%s\n", name, url, hex.EncodeToString(sum[:]), suffix)
	}

	var lock strings.Builder

	lock.WriteString("schema = 1\n")

	for n, version := range versions {
		lock.WriteString("\n[[version]]\nversion = \"" + version + "\"\n\n")

		for v, tls := range []string{"openssl", "wolfssl"} {
			fmt.Fprintf(&lock, "[[version.prebuilt]]\narch = \"amd64\"\nvariants = { tls = %q }\nurl = \"https://example.com/%s/%s/forge\"\nsha256 = \"%064d\"\n\n", tls, version, tls, n*2+v+1)
			fmt.Fprintf(&lock, "[[version.build]]\nvariants = { tls = %q }\n\n", tls)
			lock.WriteString(source("forge", version, "") + source("qt", "6.10", "builder = \"container\"\n"))
		}
	}

	c, err := catalog.NewCatalog(fstest.MapFS{
		"forge/recipe.toml":                   {Data: []byte(forgeRecipe)},
		"forge/versions.lock":                 {Data: []byte(lock.String())},
		"forge/build/build.sh":                {Data: []byte("#!/bin/sh\nmake -C \"$BRRITO_SRC_FORGE\" install PREFIX=\"$BRRITO_OUT\"\n")},
		"forge/build/patches/qt/010-qt.patch": {Data: []byte(strings.ReplaceAll(forgeDiff, "main.c", "qt.c"))},
		"podman/recipe.toml":                  {Data: []byte(podRecipe + "\n[unsupported]\ndebian-12 = \"it ships Podman 4.3\"\n")},
	})
	require.NoError(t, err)

	return c
}

// newForge returns an engine that builds, on a machine of a release with
// the versions 1.1.0 and 1.0.0 of forge in the lock.
func newForge(t *testing.T, release string) *forge {
	t.Helper()

	e, f, repo := newEngine(t)
	m := &forge{e: e, f: f, repo: repo, tarballs: make(map[string][]byte)}

	e.recipes = m.catalog(t, "1.1.0", "1.0.0")

	require.NoError(t, f.WriteFile(osRelease, []byte(release), 0o644))
	require.NoError(t, f.MkdirAll("/bin", 0o755))
	require.NoError(t, f.WriteFile("/bin/sh", nil, 0o755))

	for _, name := range []string{"patch", "build-essential", "libssl3", "podman"} {
		f.AddMirrorPackage(name)
	}

	f.OfferImage(forgeImage)
	f.OnHTTP(func(string) (int, error) { return 200, nil })
	f.OnRun(m.patch)
	f.OnIsolated(m.script(t, recipe.BuilderHost))
	f.OnContainer(m.script(t, recipe.BuilderContainer))

	cache := testStateDir + "/cache"
	sources := store.NewStore(f, m, testStoreDir, cache)

	e.SetBuilder(build.NewBuilder(f, sources, cache+"/build", testStateDir+"/builds"), testPatchesDir)
	m.events = listen(e)

	return m
}

// patch plays the patch program: it notes the patch in the source, and
// fails one that says it does not apply to the source's version.
func (m *forge) patch(cmd host.Command) (host.Result, error) {
	if cmd.Name != "patch" {
		return host.Result{}, errors.New("unexpected command %s", cmd.Name)
	}

	var dir, input string

	for _, arg := range cmd.Args {
		if value, ok := strings.CutPrefix(arg, "--directory="); ok {
			dir = value
		}

		if value, ok := strings.CutPrefix(arg, "--input="); ok {
			input = value
		}
	}

	content, err := m.f.ReadFile(input)
	if err != nil {
		return host.Result{}, err
	}

	version, err := m.f.ReadFile(dir + "/VERSION")
	if err != nil {
		return host.Result{}, err
	}

	if strings.Contains(string(content), "stale since "+strings.TrimSpace(string(version))) {
		return host.Result{Stdout: "patching file main.c\nHunk #1 FAILED at 133.\n1 out of 1 hunk FAILED -- saving rejects to file main.c.rej\n", ExitCode: 1}, nil
	}

	applied, _ := m.f.ReadFile(dir + "/PATCHED")
	sum := sha256.Sum256(content)
	applied = fmt.Appendf(applied, " %s:%s", path.Base(input), hex.EncodeToString(sum[:])[:8])

	return host.Result{Stdout: "patching file main.c\n"}, m.f.WriteFile(dir+"/PATCHED", applied, 0o644)
}

// script plays the build's script: it installs a program that says its
// version, its builder and the patches its source got.
func (m *forge) script(t *testing.T, builder string) host.FakeCommand {
	t.Helper()

	return func(_ context.Context, command []string) (string, int) {
		// The setup of the container builder installs nothing here.
		if path.Base(command[len(command)-1]) == "setup.sh" {
			return "fetched\n", 0
		}

		m.compiles++

		version, err := m.f.ReadFile(forgeTree + "/src/forge/VERSION")
		if err != nil {
			return err.Error(), 1
		}

		patched, _ := m.f.ReadFile(forgeTree + "/src/forge/PATCHED")

		if err := m.f.MkdirAll(forgeTree+"/out/bin", 0o755); err != nil {
			return err.Error(), 1
		}

		program := "forge " + strings.TrimSpace(string(version)) + " " + builder + string(patched) + "\n"
		if err := m.f.WriteFile(forgeTree+"/out/bin/forge", []byte(program), 0o755); err != nil {
			return err.Error(), 1
		}

		return "compiled\n", 0
	}
}

// program is what the instance's link leads to.
func (m *forge) program(t *testing.T, link string) string {
	t.Helper()

	data, err := m.f.ReadFile(link + "/bin/forge")
	require.NoError(t, err)

	return string(data)
}

// built is what state keeps of the build an instance runs.
func (m *forge) built(t *testing.T, key state.Key) *resource.Artifact {
	t.Helper()

	instance, err := m.repo.FindByKey(key)
	require.NoError(t, err)

	artifact, err := m.e.recordedArtifact(instance)
	require.NoError(t, err)
	require.NotNil(t, artifact)
	require.NotNil(t, artifact.Build)

	return artifact
}

func (m *forge) writePatch(t *testing.T, name, content string) {
	t.Helper()

	require.NoError(t, m.f.MkdirAll(path.Dir(name), 0o755))
	require.NoError(t, m.f.WriteFile(name, []byte(content), 0o644))
}

func (m *forge) installed(t *testing.T, names ...string) map[string]string {
	t.Helper()

	packages, err := m.f.Packages(t.Context(), names)
	require.NoError(t, err)

	got := make(map[string]string, len(packages))

	for _, pkg := range packages {
		switch {
		case !pkg.Installed:
			got[pkg.Name] = "missing"
		case pkg.Auto:
			got[pkg.Name] = "auto"
		default:
			got[pkg.Name] = "manual"
		}
	}

	return got
}

// An install from a build compiles before it touches anything, on the host
// where nothing runs a container, and records what went into the build.
func TestInstall_Built(t *testing.T) {
	m := newForge(t, debian13)

	plan, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)

	assert.Equal(t, recipe.SourceBuild, plan.Instance.Source)
	assert.Equal(t, "1.1.0", plan.Instance.Version)
	assert.Equal(t, map[string]string{"port": "9090", "builder": "host"}, plan.Instance.Inputs)
	assert.Equal(t, &Build{Builder: "host", Skipped: []string{"build/patches/qt/010-qt.patch"}}, plan.Build)

	artifact := m.built(t, forgeKey)

	// The build is the first thing the apply does, ahead of every step.
	require.NotEmpty(t, *m.events)
	assert.Equal(t, "build "+path.Base(artifact.Dir)+" host", (*m.events)[0])
	assert.Equal(t, "built "+path.Base(artifact.Dir)+" host", (*m.events)[1])
	assert.Equal(t, 1, m.compiles)

	target, err := m.f.Readlink(forgeLink)
	require.NoError(t, err)
	assert.Equal(t, artifact.Dir, target)
	assert.Equal(t, "forge 1.1.0 host\n", m.program(t, forgeLink))
	assert.Equal(t, host.UnitActive, m.f.Unit(forgeUnit).Active)

	sum := sha256.Sum256([]byte("forge 1.1.0 host\n"))

	assert.Equal(t, resource.FormatBuild, artifact.Format)
	assert.Equal(t, []string{"bin/forge"}, artifact.Bins)
	assert.Equal(t, "host", artifact.Build.Builder)
	assert.Equal(t, "debian-13", artifact.Build.Release)
	assert.Empty(t, artifact.Build.Image)
	assert.Len(t, artifact.Build.Sources, 1)
	assert.Equal(t, "forge", artifact.Build.Sources[0].Name)
	assert.Len(t, artifact.Build.Definition, 64)
	assert.Empty(t, artifact.Build.Patches)
	assert.Equal(t, []string{"build/patches/qt/010-qt.patch"}, artifact.Build.Skipped)
	assert.Equal(t, map[string]string{"bin/forge": hex.EncodeToString(sum[:])}, artifact.Build.Outputs)

	// What the program links stays, as a package of the instance. What
	// compiled it is apt's to take again.
	assert.Equal(t, map[string]string{"libssl3": "manual", "patch": "manual", "build-essential": "auto"}, m.installed(t, "libssl3", "patch", "build-essential"))
	assert.Contains(t, recordedOf(t, m.repo, forgeKey), "package libssl3")
	assert.Contains(t, recordedOf(t, m.repo, forgeKey), "package patch")

	status, err := m.e.Status(t.Context(), forgeKey)
	require.NoError(t, err)
	require.NotNil(t, status.Build)
	assert.Equal(t, "built on the host, no patches of your own", status.Build.Summary())

	// The same request again compiles nothing and keeps the hashes.
	*m.events = nil

	plan, err = m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.NotContains(t, strings.Join(*m.events, "\n"), "build")
	assert.Equal(t, 1, m.compiles)
	assert.Equal(t, artifact.Build.Outputs, m.built(t, forgeKey).Build.Outputs)

	// The request state makes of the instance is the instance.
	plan, err = m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
}

// The builder is the first the recipe lists that the machine can run, the
// one the request sets, or the one the instance was built on.
func TestInstall_Built_Builder(t *testing.T) {
	t.Run("container_where_podman_is", func(t *testing.T) {
		m := newForge(t, debian13)

		_, err := m.e.Install(t.Context(), Request{Recipe: "podman"})
		require.NoError(t, err)

		plan, err := m.e.Install(t.Context(), forgeRequest)
		require.NoError(t, err)
		assert.Equal(t, "container", plan.Instance.Inputs["builder"])
		assert.Equal(t, "forge 1.1.0 container\n", m.program(t, forgeLink))

		artifact := m.built(t, forgeKey)
		assert.Equal(t, forgeImage, artifact.Build.Image)
		assert.Empty(t, artifact.Build.Release)
		assert.Empty(t, artifact.Build.Skipped)
		assert.Len(t, artifact.Build.Sources, 2)

		// A static program needs no library of the release.
		assert.NotContains(t, recordedOf(t, m.repo, forgeKey), "package libssl3")

		// Podman stays while the instance does: an upgrade builds again.
		err = m.e.Remove(t.Context(), state.Key{Name: "podman"}, false)
		require.ErrorContains(t, err, "ze0s/forge requires container-runtime, which podman alone provides: remove ze0s/forge first")
	})

	t.Run("container_once_podman_is_planned", func(t *testing.T) {
		m := newForge(t, debian13)

		req := forgeRequest
		req.Provided = []string{recipe.CapabilityContainerRuntime}

		plan, err := m.e.Plan(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "container", plan.Instance.Inputs["builder"])
	})

	t.Run("host_stays_once_podman_comes", func(t *testing.T) {
		m := newForge(t, debian13)

		_, err := m.e.Install(t.Context(), forgeRequest)
		require.NoError(t, err)

		_, err = m.e.Install(t.Context(), Request{Recipe: "podman"})
		require.NoError(t, err)

		plan, err := m.e.Install(t.Context(), forgeRequest)
		require.NoError(t, err)
		assert.False(t, plan.Changes())
		assert.Equal(t, "host", plan.Instance.Inputs["builder"])
		assert.Equal(t, 1, m.compiles)

		// A host build needs no Podman, so Podman can go.
		require.NoError(t, m.e.Remove(t.Context(), state.Key{Name: "podman"}, false))

		// Until the request moves it, which compiles the other program.
		_, err = m.e.Install(t.Context(), Request{Recipe: "podman"})
		require.NoError(t, err)

		req := forgeRequest
		req.Set = map[string]string{"builder": "container"}

		plan, err = m.e.Plan(t.Context(), req)
		require.NoError(t, err)

		n := slices.IndexFunc(plan.Steps, func(step Step) bool { return step.Kind == resource.KindArtifact })
		require.GreaterOrEqual(t, n, 0)
		assert.Equal(t, ActionUpdate, plan.Steps[n].Action)
		assert.Equal(t, resource.Difference{Field: "builder", Have: "host", Want: "container"}, plan.Steps[n].Differences[0])

		_, err = m.e.Install(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "forge 1.1.0 container\n", m.program(t, forgeLink))
		assert.Equal(t, 2, m.compiles)
	})

	refusals := []struct {
		name    string
		release string
		req     Request
		wantErr string
	}{
		{
			name:    "no_builder_runs",
			release: debian12,
			req:     forgeRequest,
			wantErr: "recipe forge cannot be built on this machine: the container builder requires container-runtime, which nothing installed provides to ze0s/forge: " +
				"recipe podman does not install on debian-12: it ships Podman 4.3: forge installs here from its prebuilt source, without --source build; " +
				"the host builder does not run on debian-12: it ships an old compiler: install it with --source prebuilt",
		},
		{
			name:    "no_builder_runs_for_the_variant",
			release: ubuntu24,
			req:     Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild, Set: map[string]string{"tls": "wolfssl"}},
			wantErr: "recipe forge cannot be built on this machine: the container builder requires container-runtime, which nothing installed provides to ze0s/forge: install podman first; " +
				"the host builder does not run on ubuntu-24.04 with tls=wolfssl: its wolfSSL is too old: install it with --source prebuilt",
		},
		{
			name:    "container_asked_without_podman",
			release: debian13,
			req:     Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild, Set: map[string]string{"builder": "container"}},
			wantErr: "instance ze0s/forge cannot be built on the container builder: requires container-runtime, which nothing installed provides to ze0s/forge: install podman first",
		},
		{
			name:    "host_asked_where_it_does_not_run",
			release: debian12,
			req:     Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild, Set: map[string]string{"builder": "host"}},
			wantErr: "instance ze0s/forge cannot be built on the host builder: does not run on debian-12: it ships an old compiler",
		},
		{
			name:    "unknown_builder",
			release: debian13,
			req:     Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild, Set: map[string]string{"builder": "docker"}},
			wantErr: "builder is 'docker' and has to be one of the builders recipe forge lists: container, host",
		},
		{
			name:    "url",
			release: debian13,
			req:     Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild, URL: "/root/forge", SHA256: testSHA256},
			wantErr: "instance ze0s/forge is built from the sources the recipe's lock pins, and takes no url or sha256",
		},
		{
			name:    "builder_of_a_download",
			release: debian13,
			req:     Request{Recipe: "forge", Owner: "ze0s", Set: map[string]string{"builder": "host"}},
			wantErr: "builder is a setting of an app brrito builds, and instance ze0s/forge runs from the recipe's prebuilt source",
		},
		{
			name:    "patches_of_a_download",
			release: debian13,
			req:     Request{Recipe: "forge", Owner: "ze0s", Set: map[string]string{"patches": "/root/racing"}},
			wantErr: "patches is a setting of an app brrito builds, and instance ze0s/forge runs from the recipe's prebuilt source",
		},
		{
			name:    "patches_not_absolute",
			release: debian13,
			req:     Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild, Set: map[string]string{"patches": "racing"}},
			wantErr: "patches 'racing' has to be the absolute path of a directory, written without . or .. or a slash at its end",
		},
		{
			name:    "patches_not_there",
			release: debian13,
			req:     Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild, Set: map[string]string{"patches": "/root/racing"}},
			wantErr: "patches '/root/racing' is not there: make the directory first, or set patches to /etc/brrito/patches/forge for no patches",
		},
		{
			name:    "version_without_a_build",
			release: debian13,
			req:     Request{Recipe: "forge", Owner: "ze0s", Source: recipe.SourceBuild, Version: "0.5.0"},
			wantErr: "recipe forge has no version 0.5.0",
		},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			m := newForge(t, tt.release)

			_, err := m.e.Plan(t.Context(), tt.req)
			require.EqualError(t, err, tt.wantErr)
			assert.True(t, errors.IsInvalid(err))

			_, err = m.e.Install(t.Context(), tt.req)
			require.EqualError(t, err, tt.wantErr)

			instances, err := m.repo.List()
			require.NoError(t, err)
			assert.Empty(t, instances)
			assert.Zero(t, m.compiles)
		})
	}
}

// An instance from the download stays on it: brrito moves no instance to
// another source, a build included.
func TestInstall_Built_ForAnInstanceOfTheDownload(t *testing.T) {
	m := newForge(t, debian13)

	_, err := m.e.Install(t.Context(), Request{Recipe: "forge", Owner: "ze0s"})
	require.NoError(t, err)

	_, err = m.e.Plan(t.Context(), forgeRequest)
	require.EqualError(t, err, "instance ze0s/forge runs from the recipe's prebuilt source, and brrito moves no instance to another: remove it and install it with --source build, which keeps its config directory")
	assert.Zero(t, m.compiles)
}

// A build that fails leaves no trace of a new instance: no state, no
// journal, no step and nothing to undo.
func TestInstall_Built_FailedBuild(t *testing.T) {
	m := newForge(t, debian13)
	m.writePatch(t, forgePatch, "stale since 1.1.0\n"+forgeDiff)

	before := picture(t, m.f, testHome, "/etc/systemd/system")

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.ErrorContains(t, err, "could not apply instance: ze0s/forge: could not build forge 1.1.0, the log is "+testStateDir+"/builds/forge/1.1.0-")
	require.ErrorContains(t, err, "patch 010-mine.patch does not apply to source forge: Hunk #1 FAILED at 133. 1 out of 1 hunk FAILED")

	patchErr, ok := errors.AsType[*build.PatchError](err)
	require.True(t, ok)
	assert.True(t, patchErr.User)

	instances, err := m.repo.List()
	require.NoError(t, err)
	assert.Empty(t, instances)

	assert.Equal(t, before, picture(t, m.f, testHome, "/etc/systemd/system"))
	assert.Empty(t, picture(t, m.f, testStateDir+"/instances/ze0s"))
	assert.Empty(t, picture(t, m.f, testStoreDir))
	assert.Zero(t, m.compiles)

	// The build was announced, and nothing else happened: no step, and no
	// undo.
	require.Len(t, *m.events, 1)
	assert.True(t, strings.HasPrefix((*m.events)[0], "build 1.1.0-"))
}

// An upgrade builds the newest version with the instance's patches. When a
// patch no longer applies the instance stays exactly as it was, the next
// plain apply leaves it alone, and the upgrade works once the patch does.
func TestUpgrade_Built(t *testing.T) {
	m := newForge(t, debian13)
	m.writePatch(t, forgePatch, "stale since 1.1.0\n"+forgeDiff)

	req := forgeRequest
	req.Version = "1.0.0"

	_, err := m.e.Install(t.Context(), req)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(m.program(t, forgeLink), "forge 1.0.0 host 010-mine.patch:"))

	roots := []string{testHome, "/etc/systemd/system", testStateDir + "/instances", testStoreDir}
	before := picture(t, m.f, roots...)
	unit := m.f.Unit(forgeUnit)
	*m.events = nil

	upgrade := forgeRequest
	upgrade.Upgrade = true

	_, err = m.e.Install(t.Context(), upgrade)
	require.ErrorContains(t, err, "patch 010-mine.patch does not apply to source forge: Hunk #1 FAILED at 133")

	assert.Equal(t, before, picture(t, m.f, roots...))
	assert.Equal(t, unit, m.f.Unit(forgeUnit))
	assert.Equal(t, 1, m.compiles)
	require.Len(t, *m.events, 1)
	assert.True(t, strings.HasPrefix((*m.events)[0], "build 1.1.0-"))

	// The entry's constraint allows the version it runs, so an apply that
	// is no upgrade has nothing to build.
	plan, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Equal(t, "1.0.0", plan.Instance.Version)
	assert.Equal(t, before, picture(t, m.f, roots...))

	// The user fixes the patch, which is another patch: the version the
	// instance runs is built with it too, were it not for the upgrade.
	m.writePatch(t, forgePatch, forgeDiff)

	plan, err = m.e.Install(t.Context(), upgrade)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", plan.Running)
	assert.Equal(t, "1.1.0", plan.Instance.Version)
	assert.True(t, strings.HasPrefix(m.program(t, forgeLink), "forge 1.1.0 host 010-mine.patch:"))
	assert.Equal(t, 2, m.compiles)
	assert.Greater(t, m.f.Unit(forgeUnit).Starts, unit.Starts)

	artifact := m.built(t, forgeKey)
	require.Len(t, artifact.Build.Patches, 1)
	assert.Equal(t, "forge", artifact.Build.Patches[0].Source)
	assert.Equal(t, "010-mine.patch", artifact.Build.Patches[0].Name)
}

// A change to the patches is a change of build: a check reports it, any
// apply builds it, and going back finds the build from before in the store.
func TestApply_Built_PatchChange(t *testing.T) {
	m := newForge(t, debian13)

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)

	plain := m.built(t, forgeKey).Dir

	m.writePatch(t, forgePatch, forgeDiff)
	m.writePatch(t, testPatchesDir+"/forge/.git/config", "no patch\n")

	sum := sha256.Sum256([]byte(forgeDiff))
	short := hex.EncodeToString(sum[:])[:8]

	plan, err := m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	require.True(t, plan.Changes())

	n := slices.IndexFunc(plan.Steps, func(step Step) bool { return step.Kind == resource.KindArtifact })
	require.GreaterOrEqual(t, n, 0)
	assert.Equal(t, ActionUpdate, plan.Steps[n].Action)
	assert.Equal(t, resource.Difference{Field: "patches", Have: "none", Want: "forge/010-mine.patch " + short}, plan.Steps[n].Differences[0])
	assert.Equal(t, []string{"forge/010-mine.patch"}, plan.Build.Patches)

	// A repair is an apply, and builds it.
	*m.events = nil

	_, err = m.e.Repair(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.Equal(t, "forge 1.1.0 host 010-mine.patch:"+short+"\n", m.program(t, forgeLink))
	assert.Equal(t, 2, m.compiles)
	assert.Contains(t, *m.events, "restart unit "+forgeUnit)

	status, err := m.e.Status(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.Equal(t, "built on the host, 1 patch of your own", status.Build.Summary())
	assert.Equal(t, []string{"forge/010-mine.patch"}, status.Build.Patches)

	// An edit of a byte is another patch under the same name.
	m.writePatch(t, forgePatch, "Subject: mine\n\n"+forgeDiff)

	plan, err = m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.Equal(t, "patches", plan.Steps[n].Differences[0].Field)
	assert.Equal(t, "forge/010-mine.patch "+short, plan.Steps[n].Differences[0].Have)
	assert.NotEqual(t, plan.Steps[n].Differences[0].Want, "forge/010-mine.patch "+short)

	// Without the patch the instance is back on the build it had first,
	// which the store still holds.
	require.NoError(t, m.f.Remove(forgePatch))

	*m.events = nil

	_, err = m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	assert.Equal(t, plain, m.built(t, forgeKey).Dir)
	assert.Equal(t, "forge 1.1.0 host\n", m.program(t, forgeLink))
	assert.Equal(t, 2, m.compiles)
	assert.NotContains(t, strings.Join(*m.events, "\n"), "build ")

	// A file among the patches that is none stops the apply.
	m.writePatch(t, testPatchesDir+"/forge/notes.txt", "todo\n")

	_, err = m.e.Install(t.Context(), forgeRequest)
	require.EqualError(t, err, "could not use the patches of instance ze0s/forge in /etc/brrito/patches/forge: /etc/brrito/patches/forge/notes.txt is not a .patch file: every file among the patches is applied, so move it away or rename it")
	assert.True(t, errors.IsInvalid(err))
}

// Two instances that name one directory of patches share its build, and
// the directory stays with each in state.
func TestInstall_Built_SharedPatches(t *testing.T) {
	m := newForge(t, debian13)
	m.writePatch(t, "/root/racing/forge/010-fast.patch", forgeDiff)

	first := forgeRequest
	first.Set = map[string]string{"patches": "/root/racing"}

	second := first
	second.Name = "forge2"

	plan, err := m.e.Install(t.Context(), first)
	require.NoError(t, err)
	assert.Equal(t, "/root/racing", plan.Instance.Inputs["patches"])

	*m.events = nil

	plan, err = m.e.Install(t.Context(), second)
	require.NoError(t, err)
	assert.Equal(t, "/root/racing", plan.Instance.Inputs["patches"])
	assert.Equal(t, "9091", plan.Instance.Inputs["port"])
	assert.Equal(t, 1, m.compiles)
	assert.NotContains(t, strings.Join(*m.events, "\n"), "build ")

	forge2 := state.Key{Owner: "ze0s", Name: "forge2"}
	assert.Equal(t, m.built(t, forgeKey).Dir, m.built(t, forge2).Dir)
	assert.Equal(t, m.built(t, forgeKey).Build.Outputs, m.built(t, forge2).Build.Outputs)

	// A request that names no directory keeps the one the instance has.
	plan, err = m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Equal(t, "/root/racing", plan.Instance.Inputs["patches"])

	// Its own directory takes it back to no patches, and out of state.
	own := forgeRequest
	own.Set = map[string]string{"patches": testPatchesDir + "/forge"}

	plan, err = m.e.Install(t.Context(), own)
	require.NoError(t, err)
	assert.NotContains(t, plan.Instance.Inputs, "patches")
	assert.Equal(t, "forge 1.1.0 host\n", m.program(t, forgeLink))
	assert.True(t, strings.HasPrefix(m.program(t, testStateDir+"/instances/ze0s/forge2/current"), "forge 1.1.0 host 010-fast.patch:"))
}

// An instance runs on when the lock drops its version. Nothing can build it
// again, so a change to what went into it is refused with a way out.
func TestApply_Built_VersionLeftTheLock(t *testing.T) {
	m := newForge(t, debian13)

	req := forgeRequest
	req.Version = "1.0.0"

	_, err := m.e.Install(t.Context(), req)
	require.NoError(t, err)

	before := m.built(t, forgeKey)

	m.e.recipes = m.catalog(t, "1.1.0")

	plan, err := m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Equal(t, "1.0.0", plan.Instance.Version)

	_, err = m.e.Repair(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.Equal(t, before.Build, m.built(t, forgeKey).Build)

	m.writePatch(t, forgePatch, forgeDiff)

	_, err = m.e.Plan(t.Context(), forgeRequest)
	require.EqualError(t, err, "instance ze0s/forge runs forge 1.0.0, which the recipe no longer has the sources of, and its patches in /etc/brrito/patches/forge changed since it was built: "+
		"nothing can build it again, so move it to a version the recipe builds, such as 1.1.0")
	assert.True(t, errors.IsInvalid(err))

	require.NoError(t, m.f.Remove(forgePatch))

	_, err = m.e.Install(t.Context(), Request{Recipe: "podman"})
	require.NoError(t, err)

	other := forgeRequest
	other.Set = map[string]string{"builder": "container"}

	_, err = m.e.Plan(t.Context(), other)
	require.EqualError(t, err, "instance ze0s/forge runs forge 1.0.0, which the recipe no longer has the sources of, and its builder is set to container: "+
		"nothing can build it again, so move it to a version the recipe builds, such as 1.1.0")

	// The way out works.
	upgrade := forgeRequest
	upgrade.Upgrade = true

	plan, err = m.e.Install(t.Context(), upgrade)
	require.NoError(t, err)
	assert.Equal(t, "1.1.0", plan.Instance.Version)
	assert.Equal(t, 2, m.compiles)
}

// A check hashes the programs of a build against what was built. An apply
// does not: it finds the build in the store and has nothing to compile.
func TestDoctor_Built_AlteredProgram(t *testing.T) {
	m := newForge(t, debian13)

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)

	artifact := m.built(t, forgeKey)
	require.NoError(t, m.f.WriteFile(artifact.Dir+"/files/bin/forge", []byte("something else\n"), 0o755))

	plan, err := m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	require.True(t, plan.Changes())

	n := slices.IndexFunc(plan.Steps, func(step Step) bool { return step.Kind == resource.KindArtifact })
	require.GreaterOrEqual(t, n, 0)

	sum := sha256.Sum256([]byte("something else\n"))

	assert.Equal(t, ActionUpdate, plan.Steps[n].Action)
	assert.Equal(t, []resource.Difference{
		{Field: "bin/forge", Have: hex.EncodeToString(sum[:]), Want: artifact.Build.Outputs["bin/forge"] + ", as it was built"},
		{Field: "store", Have: "a build that changed after it was made", Want: "built again: remove " + artifact.Dir + " and run brrito repair"},
	}, plan.Steps[n].Differences)

	plan, err = m.e.Plan(t.Context(), forgeRequest)
	require.NoError(t, err)
	assert.False(t, plan.Changes())

	// What the check says to do works.
	require.NoError(t, m.f.RemoveAll(artifact.Dir))

	_, err = m.e.Repair(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.Equal(t, "forge 1.1.0 host\n", m.program(t, forgeLink))
	assert.Equal(t, 2, m.compiles)

	plan, err = m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
}

// notIsolated is a builder on a machine whose systemd leaves the sandbox
// of the host builder's unit out.
type notIsolated struct{ compiler }

func (notIsolated) Build(context.Context, *build.Spec) (build.Result, error) {
	return build.Result{}, errors.Wrap(host.ErrNotIsolated, "could not build forge 1.1.0")
}

// A machine that does not shut the host builder in gets the ways out, and
// no build with the network.
func TestInstall_Built_NotIsolated(t *testing.T) {
	m := newForge(t, debian13)
	m.e.builder = notIsolated{m.e.builder}

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.ErrorIs(t, err, host.ErrNotIsolated)
	require.ErrorContains(t, err, "brrito never builds with the network: build in a container with --set builder=container, or turn on nesting for the container this machine is")

	instances, err := m.repo.List()
	require.NoError(t, err)
	assert.Empty(t, instances)
}

// A build that is cut off mid-compile leaves no store directory, and the
// next apply starts it over.
func TestInstall_Built_Canceled(t *testing.T) {
	m := newForge(t, debian13)

	ctx, cancel := context.WithCancel(t.Context())

	m.f.OnIsolated(func(ctx context.Context, _ []string) (string, int) {
		cancel()
		<-ctx.Done()

		return "", 1
	})

	_, err := m.e.Install(ctx, forgeRequest)
	require.ErrorIs(t, err, context.Canceled)

	instances, err := m.repo.List()
	require.NoError(t, err)
	assert.Empty(t, instances)
	assert.Empty(t, picture(t, m.f, testStoreDir+"/forge"))

	m.f.OnIsolated(m.script(t, recipe.BuilderHost))

	_, err = m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	assert.Equal(t, "forge 1.1.0 host\n", m.program(t, forgeLink))
}

// A remove takes the link and leaves the build in the store, and what the
// program linked goes back to apt.
func TestRemove_Built(t *testing.T) {
	m := newForge(t, debian13)

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)

	dir := m.built(t, forgeKey).Dir

	require.NoError(t, m.e.Remove(t.Context(), forgeKey, false))

	_, err = m.f.Lstat(forgeLink)
	require.ErrorIs(t, err, fs.ErrNotExist)

	_, err = m.f.Stat(dir + "/bin/forge")
	require.NoError(t, err)
	assert.Equal(t, "auto", m.installed(t, "libssl3")["libssl3"])
}

const ubuntu2404 = "PRETTY_NAME=\"Ubuntu 24.04\"\nVERSION_ID=\"24.04\"\nID=ubuntu\n"

// Where an app answers does not depend on what it would be built from now:
// a file that is no patch among its patches, or a patch added to a version
// nothing can build again, keeps it from neither a status nor a restart.
func TestStatus_Built_PatchesNotRead(t *testing.T) {
	t.Run("stray_file", func(t *testing.T) {
		m := newForge(t, debian13)

		_, err := m.e.Install(t.Context(), forgeRequest)
		require.NoError(t, err)

		m.writePatch(t, testPatchesDir+"/forge/README", "notes\n")

		status, err := m.e.Status(t.Context(), forgeKey)
		require.NoError(t, err)
		assert.Equal(t, "built on the host, no patches of your own", status.Build.Summary())
		require.NoError(t, m.e.Restart(t.Context(), forgeKey))

		// An apply does read them, and says what is in the way.
		_, err = m.e.Doctor(t.Context(), forgeKey)
		require.ErrorContains(t, err, "could not use the patches of instance ze0s/forge")
	})

	t.Run("version_left_the_lock", func(t *testing.T) {
		m := newForge(t, debian13)

		req := forgeRequest
		req.Version = "1.0.0"

		_, err := m.e.Install(t.Context(), req)
		require.NoError(t, err)

		m.e.recipes = m.catalog(t, "1.1.0")
		m.writePatch(t, forgePatch, forgeDiff)

		_, err = m.e.Status(t.Context(), forgeKey)
		require.NoError(t, err)
		require.NoError(t, m.e.Restart(t.Context(), forgeKey))
	})
}

// A version the lock dropped is not compiled again, and need not be while
// the store holds its build: a repair puts back the link that is gone.
func TestRepair_Built_VersionLeftTheLock_LinkGone(t *testing.T) {
	m := newForge(t, debian13)

	req := forgeRequest
	req.Version = "1.0.0"

	_, err := m.e.Install(t.Context(), req)
	require.NoError(t, err)

	before := m.built(t, forgeKey)

	m.e.recipes = m.catalog(t, "1.1.0")
	require.NoError(t, m.f.Remove(forgeLink))

	_, err = m.e.Repair(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.Equal(t, "forge 1.0.0 host\n", m.program(t, forgeLink))
	assert.Equal(t, before.Build, m.built(t, forgeKey).Build)
	assert.Equal(t, 1, m.compiles)

	// With the build gone too, nothing is left to point at.
	require.NoError(t, m.f.Remove(forgeLink))
	require.NoError(t, m.f.RemoveAll(before.Dir))

	_, err = m.e.Repair(t.Context(), forgeKey)
	require.ErrorContains(t, err, "is gone from the store: install a version the recipe builds")
}

// unstable makes the compiler write another program at each compile, as a
// real one does.
func (m *forge) unstable() {
	m.f.OnIsolated(func(context.Context, []string) (string, int) {
		m.compiles++

		if err := m.f.MkdirAll(forgeTree+"/out/bin", 0o755); err != nil {
			return err.Error(), 1
		}

		if err := m.f.WriteFile(forgeTree+"/out/bin/forge", fmt.Appendf(nil, "forge compile %d\n", m.compiles), 0o755); err != nil {
			return err.Error(), 1
		}

		return "compiled\n", 0
	})
}

// Two instances share a build. When the store loses it and one of them
// compiles it again, to a program with other bytes, the other's record
// follows: its program is not one that changed after it was built.
func TestRepair_Built_SharedBuildCompiledAgain(t *testing.T) {
	m := newForge(t, debian13)
	m.unstable()

	second := forgeRequest
	second.Name = "forge2"
	forge2 := state.Key{Owner: "ze0s", Name: "forge2"}

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	_, err = m.e.Install(t.Context(), second)
	require.NoError(t, err)
	require.Equal(t, m.built(t, forgeKey).Dir, m.built(t, forge2).Dir)
	require.Equal(t, 1, m.compiles)

	first := m.built(t, forge2).Build.Outputs

	require.NoError(t, m.f.RemoveAll(m.built(t, forgeKey).Dir))

	_, err = m.e.Repair(t.Context(), forgeKey)
	require.NoError(t, err)
	require.Equal(t, 2, m.compiles)

	assert.NotEqual(t, first, m.built(t, forge2).Build.Outputs)
	assert.Equal(t, m.built(t, forgeKey).Build.Outputs, m.built(t, forge2).Build.Outputs)

	for _, key := range []state.Key{forgeKey, forge2} {
		plan, err := m.e.Doctor(t.Context(), key)
		require.NoError(t, err)
		assert.False(t, plan.Changes(), key.String())
	}
}

// A repair that leaves a build that changed after it was made does not say
// that all is well, as doctor does not.
func TestRepair_Built_AlteredProgram(t *testing.T) {
	m := newForge(t, debian13)

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)

	dir := m.built(t, forgeKey).Dir
	require.NoError(t, m.f.WriteFile(dir+"/bin/forge", []byte("something else\n"), 0o755))

	_, err = m.e.Repair(t.Context(), forgeKey)
	require.EqualError(t, err, "instance ze0s/forge runs a build that changed after it was made, and a repair compiles only what the store lacks: remove "+dir+" and run brrito repair again")
	assert.False(t, errors.IsInvalid(err))

	require.NoError(t, m.f.RemoveAll(dir))

	_, err = m.e.Repair(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.Equal(t, 2, m.compiles)
}

// An instance kept on the host builder that moves to a variant value the
// release has no library for is told so, and which builder has it.
func TestInstall_Built_KeptBuilderCannotBuildTheVariant(t *testing.T) {
	m := newForge(t, ubuntu2404)

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	require.Equal(t, recipe.BuilderHost, m.built(t, forgeKey).Build.Builder)

	req := forgeRequest
	req.Set = map[string]string{"tls": "wolfssl"}

	_, err = m.e.Plan(t.Context(), req)
	require.EqualError(t, err, "instance ze0s/forge is built on the host builder, which does not run on ubuntu-24.04 with tls=wolfssl: its wolfSSL is too old")
	assert.True(t, errors.IsInvalid(err))

	_, err = m.e.Install(t.Context(), Request{Recipe: "podman"})
	require.NoError(t, err)

	_, err = m.e.Plan(t.Context(), req)
	require.EqualError(t, err, "instance ze0s/forge is built on the host builder, which does not run on ubuntu-24.04 with tls=wolfssl: its wolfSSL is too old: build it in a container with --set builder=container")

	req.Set[recipe.SetBuilder] = recipe.BuilderContainer

	plan, err := m.e.Plan(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, recipe.BuilderContainer, plan.Build.Builder)

	// The instance as it is still plans, checks and answers.
	plan, err = m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes())
}

// An upgrade whose build works and whose app then does not answer goes back
// to the build it ran, in state too, whether the lock still has it or not.
func TestUpgrade_Built_RolledBack(t *testing.T) {
	for name, dropped := range map[string]bool{"listed": false, "version_left_the_lock": true} {
		t.Run(name, func(t *testing.T) {
			m := newForge(t, debian13)

			req := forgeRequest
			req.Version = "1.0.0"

			_, err := m.e.Install(t.Context(), req)
			require.NoError(t, err)

			before := m.built(t, forgeKey)

			if dropped {
				m.e.recipes = m.catalog(t, "1.1.0")
			}

			m.f.OnHTTP(func(string) (int, error) { return http.StatusInternalServerError, nil })
			m.e.healthTimeout = 1

			upgrade := forgeRequest
			upgrade.Upgrade = true

			_, err = m.e.Install(t.Context(), upgrade)
			require.ErrorContains(t, err, "did not become healthy")

			after := m.built(t, forgeKey)
			assert.Equal(t, before.Dir, after.Dir)
			assert.Equal(t, before.Build, after.Build)
			assert.Equal(t, "forge 1.0.0 host\n", m.program(t, forgeLink))

			m.f.OnHTTP(func(string) (int, error) { return http.StatusOK, nil })

			plan, err := m.e.Doctor(t.Context(), forgeKey)
			require.NoError(t, err)
			assert.False(t, plan.Changes())
		})
	}
}

// patch is the instance's whether the build or the instance's own step
// installed it: with a patch to apply the build does, ahead of every step.
func TestRemove_Built_PatchPackage(t *testing.T) {
	for name, patched := range map[string]bool{"no_patch": false, "patched": true} {
		t.Run(name, func(t *testing.T) {
			m := newForge(t, debian13)

			if patched {
				m.writePatch(t, forgePatch, forgeDiff)
			}

			_, err := m.e.Install(t.Context(), forgeRequest)
			require.NoError(t, err)
			assert.Equal(t, "manual", m.installed(t, "patch")["patch"])

			require.NoError(t, m.e.Remove(t.Context(), forgeKey, false))
			assert.Equal(t, "auto", m.installed(t, "patch")["patch"])
		})
	}
}

// An installed instance moves to another builder when asked, and what runs
// a container is its to require only while it is built in one.
func TestInstall_Built_BuilderChange(t *testing.T) {
	m := newForge(t, debian13)

	_, err := m.e.Install(t.Context(), Request{Recipe: "podman"})
	require.NoError(t, err)

	_, err = m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	require.Equal(t, recipe.BuilderContainer, m.built(t, forgeKey).Build.Builder)

	podman := state.Key{Name: "podman"}

	err = m.e.Remove(t.Context(), podman, false)
	require.ErrorContains(t, err, "ze0s/forge requires container-runtime, which podman alone provides: remove ze0s/forge first")

	req := forgeRequest
	req.Set = map[string]string{recipe.SetBuilder: recipe.BuilderHost}

	_, err = m.e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, recipe.BuilderHost, m.built(t, forgeKey).Build.Builder)
	assert.Equal(t, "manual", m.installed(t, "libssl3")["libssl3"])

	require.NoError(t, m.e.Remove(t.Context(), podman, false))

	plan, err := m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes())

	req.Set = map[string]string{recipe.SetBuilder: recipe.BuilderContainer}

	_, err = m.e.Plan(t.Context(), req)
	require.ErrorContains(t, err, "instance ze0s/forge cannot be built on the container builder: requires container-runtime")
}
