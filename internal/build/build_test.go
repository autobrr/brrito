package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testStore = "/opt/brrito/store"
	testCache = "/var/lib/brrito/cache"
	testWork  = testCache + "/build"
	testTree  = testWork + "/tree"
	testLogs  = "/var/lib/brrito/builds"

	testDigest = "1111111111111111111111111111111111111111111111111111111111111111"
	testImage  = "docker.io/library/alpine@sha256:" + testDigest

	testRecipe = `schema      = 1
name        = "demo"
description = "A program built against one of two TLS libraries"

[variants.tls]
description = "TLS library the program links"
values      = ["openssl", "wolfssl"]
default     = "openssl"

[source]
default = "build"

[source.build]
script   = "build/build.sh"
patches  = ["build/patches/demo/010-fix.patch", "build/patches/demo/020-more.patch", "build/patches/qt/010-qt.patch"]
bins     = ["bin/demo", "bin/democtl"]
builders = ["container", "host"]

[source.build.container]
image    = "docker.io/library/alpine:3.23@sha256:` + testDigest + `"
packages = ["build-base", "cmake"]

[source.build.host]
packages = ["build-essential", "cmake"]
runtime  = ["libssl3"]

[source.build.host.release.debian-13]
packages = ["qt6-base-dev"]

[source.build.host.release."ubuntu-24.04"]
packages = ["qt6-base-dev"]

[source.build.host.release."ubuntu-26.04"]
packages = ["qt6-base-dev"]

[source.build.host.unsupported]
debian-12               = "it ships Qt 6.4"
"ubuntu-22.04"          = "it ships Qt 6.2"
"ubuntu-26.04 tls=wolfssl" = "its wolfSSL is too new"

[service]
exec = "{{bin}}/demo"
`

	testScript = "#!/bin/sh\nmake -C \"$BRRITO_SRC_DEMO\" install PREFIX=\"$BRRITO_OUT\"\n"

	testPatch = `--- a/main.c
+++ b/main.c
@@ -1,3 +1,3 @@
 int main(void) {
-    return 0;
+    return 1;
 }
`
)

func tarball(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range files {
			if !yield(name) {
				return
			}
		}
	}) {
		body := files[name]

		require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: top + "/" + name, Mode: 0o644, Size: int64(len(body))}))

		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	return buf.Bytes()
}

// fixture is a recipe with a build, and the tarballs its lock pins.
type fixture struct {
	recipe *recipe.Recipe
	// tarballs holds each source's tarball by its URL.
	tarballs map[string][]byte
}

func (f *fixture) sha(t *testing.T, name string) string {
	t.Helper()

	version, _ := f.recipe.Lock.Find("1.1.0")
	locked, ok := version.Build(map[string]string{"tls": "openssl"})
	require.True(t, ok)

	for _, src := range locked.Sources {
		if src.Name == name {
			return src.SHA256
		}
	}

	require.Fail(t, "no source", name)

	return ""
}

// newFixture returns the demo recipe. Version 1.1.0 has a build of both
// variant values, of the sources demo and lib, and of qt for the container
// builder alone. Version 1.0.0 has a build with openssl.
func newFixture(t *testing.T, change func(files map[string]string)) *fixture {
	t.Helper()

	f := &fixture{tarballs: make(map[string][]byte)}

	source := func(name, version, suffix string) string {
		url := "https://example.com/" + name + "-" + version + ".tar.gz"
		data := tarball(t, name+"-"+version, map[string]string{"main.c": "int main(void) {\n    return 0;\n}\n", "VERSION": version + "\n"})
		f.tarballs[url] = data

		return fmt.Sprintf("[[version.build.source]]\nname   = %q\nurl    = %q\nsha256 = %q\n%s\n", name, url, sum(string(data)), suffix)
	}

	lock := "schema = 1\n\n[[version]]\nversion = \"1.1.0\"\n\n" +
		"[[version.build]]\nvariants = { tls = \"openssl\" }\n\n" +
		source("demo", "1.1.0", "") + source("lib", "2.0", "") + source("qt", "6.10", "builder = \"container\"\n") +
		"[[version.build]]\nvariants = { tls = \"wolfssl\" }\n\n" +
		source("demo", "1.1.0", "") + source("lib", "2.0", "") + source("qt", "6.10", "builder = \"container\"\n") +
		"[[version]]\nversion = \"1.0.0\"\n\n" +
		"[[version.build]]\nvariants = { tls = \"openssl\" }\n\n" +
		source("demo", "1.0.0", "") + source("lib", "2.0", "")

	files := map[string]string{
		"recipe.toml":                       testRecipe,
		"versions.lock":                     lock,
		"build/build.sh":                    testScript,
		"build/patches/demo/010-fix.patch":  testPatch,
		"build/patches/demo/020-more.patch": "Subject: more\n\n" + testPatch,
		"build/patches/qt/010-qt.patch":     strings.ReplaceAll(testPatch, "main.c", "qt.c"),
	}

	if change != nil {
		change(files)
	}

	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}

	r, err := recipe.Parse(fsys)
	require.NoError(t, err)

	f.recipe = r

	return f
}

func (f *fixture) request(builder string) Request {
	req := Request{
		Recipe:   f.recipe,
		Version:  "1.1.0",
		Variants: map[string]string{"tls": "openssl"},
		Arch:     "amd64",
		Builder:  builder,
	}

	if builder == recipe.BuilderHost {
		req.Release = "debian-13"
	}

	return req
}

func (f *fixture) Do(req *http.Request) (*http.Response, error) {
	data, ok := f.tarballs[req.URL.String()]
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: http.NoBody}, nil
	}

	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(data))}, nil
}

// testMachine is a fake that can build: it has a shell, brrito's own packages,
// a mirror with the build's packages, and Podman with a registry that has
// the builder image.
type testMachine struct {
	*host.Fake
	builder *Builder
	// patches are the patch runs so far: the directory, then the content of
	// the patch.
	patches []string
	// patchResult is what patch answers, by the base name of its input.
	patchResult map[string]host.Result
}

func newMachine(t *testing.T, f *fixture) *testMachine {
	t.Helper()

	m := &testMachine{Fake: host.NewFake(), patchResult: make(map[string]host.Result)}

	require.NoError(t, m.MkdirAll("/bin", 0o755))
	require.NoError(t, m.WriteFile(shell, nil, 0o755))
	require.NoError(t, m.MkdirAll(testCache, 0o755))

	m.PutPackage(store.CAPackage, false)
	m.PutPackage(PatchPackage, false)
	m.PutPackage("podman", false)
	m.OfferImage(testImage)

	for _, name := range []string{store.CAPackage, PatchPackage, "build-essential", "cmake", "qt6-base-dev"} {
		m.AddMirrorPackage(name)
	}

	m.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name != patchProgram {
			return host.Result{}, errors.New("unexpected command %s", cmd)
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

		content, err := m.ReadFile(input)
		if err != nil {
			return host.Result{}, err
		}

		// The source is there by the time it is patched.
		if _, err := m.Stat(dir); err != nil {
			return host.Result{}, err
		}

		m.patches = append(m.patches, dir+" "+strings.TrimPrefix(input, testWork+"/")+" "+sum(string(content))[:8])

		if res, ok := m.patchResult[path.Base(input)]; ok {
			return res, nil
		}

		return host.Result{Stdout: "patching file main.c\n"}, nil
	})

	m.OnIsolated(m.script(t, "host output\n", 0))
	m.OnContainer(m.script(t, "container output\n", 0))

	artifacts := store.NewStore(m.Fake, f, testStore, testCache)
	m.builder = NewBuilder(m.Fake, artifacts, testWork, testLogs)
	m.builder.Jobs = 4

	return m
}

// script plays the build's script: it installs the recipe's bins from the
// patched source, and prints.
func (m *testMachine) script(t *testing.T, output string, code int) host.FakeCommand {
	t.Helper()

	return func(_ context.Context, command []string) (string, int) {
		// The setup of the container builder installs nothing.
		if path.Base(command[len(command)-1]) == setupFile {
			return "fetched\n", 0
		}

		if code != 0 {
			return output, code
		}

		source, err := m.ReadFile(testTree + "/src/demo/VERSION")
		if err != nil {
			return err.Error(), 1
		}

		for _, bin := range []string{"demo", "democtl"} {
			if err := m.MkdirAll(testTree+"/out/bin", 0o755); err != nil {
				return err.Error(), 1
			}

			if err := m.WriteFile(testTree+"/out/bin/"+bin, []byte(bin+" "+string(source)), 0o755); err != nil {
				return err.Error(), 1
			}
		}

		return output, 0
	}
}

func (m *testMachine) auto(t *testing.T, name string) string {
	t.Helper()

	packages, err := m.Packages(t.Context(), []string{name})
	require.NoError(t, err)

	switch {
	case !packages[0].Installed:
		return "missing"
	case packages[0].Auto:
		return "auto"
	default:
		return "manual"
	}
}

func (m *testMachine) exists(name string) bool {
	_, err := m.Lstat(name)

	return err == nil
}

func resolve(t *testing.T, req Request) *Spec {
	t.Helper()

	spec, err := Resolve(req)
	require.NoError(t, err)

	return spec
}

func TestResolve(t *testing.T) {
	f := newFixture(t, nil)

	t.Run("host", func(t *testing.T) {
		req := f.request(recipe.BuilderHost)
		req.Patches = []Patch{
			{Source: "lib", Name: "010-lib.patch", Content: testPatch},
			{Source: "demo", Name: "900-mine.patch", Content: testPatch},
			{Source: "demo", Name: "100-mine.patch", Content: testPatch + "\n"},
		}

		spec := resolve(t, req)

		assert.Equal(t, "demo", spec.App)
		assert.Empty(t, spec.Image)
		assert.Equal(t, "debian-13", spec.Release)
		assert.Equal(t, []string{"build-essential", "cmake", "qt6-base-dev"}, spec.Packages)

		// The host build takes Qt from apt, so it fetches no qt and leaves
		// the recipe's patch of it out.
		names := make([]string, 0, len(spec.Sources))
		for _, src := range spec.Sources {
			names = append(names, src.Name)
		}

		assert.Equal(t, []string{"demo", "lib"}, names)
		assert.Equal(t, []string{"build/patches/qt/010-qt.patch"}, spec.Skipped)
		assert.Equal(t, []Patch{
			{Source: "demo", Name: "010-fix.patch", Content: testPatch},
			{Source: "demo", Name: "020-more.patch", Content: "Subject: more\n\n" + testPatch},
		}, spec.RecipePatches)

		// The user's apply by source, and by name within one.
		assert.Equal(t, []Patch{req.Patches[2], req.Patches[1], req.Patches[0]}, spec.Patches)

		// What the hash is of is a contract with every later brrito: state
		// and the store hold the name it gives.
		want := "build\n" +
			"source demo " + f.sha(t, "demo") + "\n" +
			"source lib " + f.sha(t, "lib") + "\n" +
			"script " + sum(testScript) + "\n" +
			"patch build/patches/demo/010-fix.patch " + sum(testPatch) + "\n" +
			"patch build/patches/demo/020-more.patch " + sum("Subject: more\n\n"+testPatch) + "\n" +
			"bin bin/demo\n" +
			"bin bin/democtl\n" +
			"variants tls=openssl\n" +
			"arch amd64\n" +
			"builder host debian-13\n" +
			"user-patch demo 100-mine.patch " + sum(testPatch+"\n") + "\n" +
			"user-patch demo 900-mine.patch " + sum(testPatch) + "\n" +
			"user-patch lib 010-lib.patch " + sum(testPatch) + "\n"

		assert.Equal(t, sum(want), spec.Hash())
		assert.Equal(t, "1.1.0-"+sum(want)[:12], spec.ID())

		definition := "script " + sum(testScript) + "\n" +
			"patch build/patches/demo/010-fix.patch " + sum(testPatch) + "\n" +
			"patch build/patches/demo/020-more.patch " + sum("Subject: more\n\n"+testPatch) + "\n"
		assert.Equal(t, sum(definition), spec.Definition())
	})

	t.Run("container", func(t *testing.T) {
		spec := resolve(t, f.request(recipe.BuilderContainer))

		assert.Equal(t, testImage, spec.Image)
		assert.Empty(t, spec.Release)
		assert.Equal(t, []string{"build-base", "cmake"}, spec.Packages)
		assert.Len(t, spec.Sources, 3)
		assert.Empty(t, spec.Skipped)
		assert.Len(t, spec.RecipePatches, 3)

		want := "build\n" +
			"source demo " + f.sha(t, "demo") + "\n" +
			"source lib " + f.sha(t, "lib") + "\n" +
			"source qt " + f.sha(t, "qt") + "\n" +
			"script " + sum(testScript) + "\n" +
			"patch build/patches/demo/010-fix.patch " + sum(testPatch) + "\n" +
			"patch build/patches/demo/020-more.patch " + sum("Subject: more\n\n"+testPatch) + "\n" +
			"patch build/patches/qt/010-qt.patch " + sum(strings.ReplaceAll(testPatch, "main.c", "qt.c")) + "\n" +
			"bin bin/demo\n" +
			"bin bin/democtl\n" +
			"variants tls=openssl\n" +
			"arch amd64\n" +
			"builder container sha256:" + testDigest + "\n"

		assert.Equal(t, sum(want), spec.Hash())
	})
}

// A source for one architecture is part of the builds for it alone, under
// the name the other architecture's has.
func TestResolve_SourcePerArch(t *testing.T) {
	wheel := func(machine, arch, digit string) string {
		return fmt.Sprintf("[[version.build.source]]\nname   = \"ext\"\nurl    = \"https://example.com/ext-1.0-cp313-cp313-manylinux_2_17_%s.whl\"\nsha256 = %q\narch   = %q\n\n",
			machine, strings.Repeat(digit, 64), arch)
	}

	f := newFixture(t, func(files map[string]string) {
		files["versions.lock"] = strings.Replace(files["versions.lock"], "[[version.build]]\nvariants = { tls = \"openssl\" }\n\n",
			"[[version.build]]\nvariants = { tls = \"openssl\" }\n\n"+wheel("x86_64", "amd64", "a")+wheel("aarch64", "arm64", "b"), 1)
	})

	hashes := make(map[string]string)

	for arch, machine := range map[string]string{"amd64": "x86_64", "arm64": "aarch64"} {
		req := f.request(recipe.BuilderHost)
		req.Arch = arch

		spec := resolve(t, req)

		require.Len(t, spec.Sources, 3, arch)
		assert.Equal(t, "ext", spec.Sources[1].Name)
		assert.Equal(t, "ext-1.0-cp313-cp313-manylinux_2_17_"+machine+".whl", spec.Sources[1].File())

		hashes[arch] = spec.Hash()
	}

	assert.NotEqual(t, hashes["amd64"], hashes["arm64"])

	// A wheel stays one file, which a patch has nothing to apply to.
	req := f.request(recipe.BuilderHost)
	req.Patches = []Patch{{Source: "ext", Name: "a.patch", Content: testPatch}}

	_, err := Resolve(req)
	require.ErrorContains(t, err, "patch a.patch is for source ext, which is a file the build takes as it is and brrito does not unpack")
}

func TestResolve_Hash(t *testing.T) {
	base := newFixture(t, nil)
	hash := func(f *fixture, builder string, change func(req *Request)) string {
		req := f.request(builder)
		if change != nil {
			change(&req)
		}

		return resolve(t, req).Hash()
	}

	host0 := hash(base, recipe.BuilderHost, nil)
	container0 := hash(base, recipe.BuilderContainer, nil)

	userPatch := func(content string) func(req *Request) {
		return func(req *Request) { req.Patches = []Patch{{Source: "demo", Name: "a.patch", Content: content}} }
	}

	another := map[string]string{
		"builder":         container0,
		"arch":            hash(base, recipe.BuilderHost, func(req *Request) { req.Arch = "arm64" }),
		"variant":         hash(base, recipe.BuilderHost, func(req *Request) { req.Variants = map[string]string{"tls": "wolfssl"} }),
		"release":         hash(base, recipe.BuilderHost, func(req *Request) { req.Release = "ubuntu-24.04" }),
		"version":         hash(base, recipe.BuilderHost, func(req *Request) { req.Version = "1.0.0" }),
		"user patch":      hash(base, recipe.BuilderHost, userPatch(testPatch)),
		"user patch byte": hash(base, recipe.BuilderHost, userPatch(testPatch+" ")),
		"user patch name": hash(base, recipe.BuilderHost, func(req *Request) {
			req.Patches = []Patch{{Source: "demo", Name: "b.patch", Content: testPatch}}
		}),
		"user patch source": hash(base, recipe.BuilderHost, func(req *Request) {
			req.Patches = []Patch{{Source: "lib", Name: "a.patch", Content: testPatch}}
		}),
		"script": hash(newFixture(t, func(files map[string]string) {
			files["build/build.sh"] += "strip \"$BRRITO_OUT\"/bin/*\n"
		}), recipe.BuilderHost, nil),
		"recipe patch": hash(newFixture(t, func(files map[string]string) {
			files["build/patches/demo/010-fix.patch"] += "\n"
		}), recipe.BuilderHost, nil),
		"bins": hash(newFixture(t, func(files map[string]string) {
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], `"bin/democtl"`, `"bin/demo-ctl"`, 1)
		}), recipe.BuilderHost, nil),
		"image": hash(newFixture(t, func(files map[string]string) {
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], testDigest, strings.Repeat("2", 64), 1)
		}), recipe.BuilderContainer, nil),
	}

	seen := map[string]string{host0: "host"}

	for name, got := range another {
		if earlier, ok := seen[got]; ok {
			assert.Fail(t, "same hash", "%s and %s", name, earlier)
		}

		seen[got] = name
	}

	same := map[string]string{
		// The order a recipe lists its bins in changes nothing in the
		// program.
		"bins order": hash(newFixture(t, func(files map[string]string) {
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], `["bin/demo", "bin/democtl"]`, `["bin/democtl", "bin/demo"]`, 1)
		}), recipe.BuilderHost, nil),
		// A package apt has, or the compiler's version, rebuilds nothing.
		"packages": hash(newFixture(t, func(files map[string]string) {
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], `["build-essential", "cmake"]`, `["build-essential", "cmake", "ninja-build"]`, 1)
		}), recipe.BuilderHost, nil),
		// A patch of a source this builder does not fetch is no part of
		// the build.
		"skipped patch": hash(newFixture(t, func(files map[string]string) {
			files["build/patches/qt/010-qt.patch"] += "\n"
		}), recipe.BuilderHost, nil),
		// The image's tag is for people.
		"release of a container build": container0,
	}

	for name, got := range same {
		want := host0
		if name == "release of a container build" {
			got = hash(base, recipe.BuilderContainer, func(req *Request) { req.Release = "ubuntu-24.04" })
			want = container0
		}

		assert.Equal(t, want, got, name)
	}

	// The order the caller gives the user's patches in is not the order
	// they apply in.
	a := Patch{Source: "demo", Name: "a.patch", Content: testPatch}
	b := Patch{Source: "lib", Name: "b.patch", Content: testPatch}

	assert.Equal(t,
		hash(base, recipe.BuilderHost, func(req *Request) { req.Patches = []Patch{a, b} }),
		hash(base, recipe.BuilderHost, func(req *Request) { req.Patches = []Patch{b, a} }),
	)
}

// wheels are a source for each architecture under one name, as a wheel with
// a C extension is.
func wheels(amd64, arm64 string) string {
	wheel := func(machine, arch, digest string) string {
		return fmt.Sprintf("[[version.build.source]]\nname   = \"ext\"\nurl    = \"https://example.com/ext-1.0-cp313-cp313-manylinux_2_17_%s.whl\"\nsha256 = %q\narch   = %q\n\n",
			machine, digest, arch)
	}

	return wheel("x86_64", "amd64", amd64) + wheel("aarch64", "arm64", arm64)
}

// withWheels gives the openssl build of 1.1.0 wheels.
func withWheels(amd64, arm64 string) func(files map[string]string) {
	return func(files map[string]string) {
		const header = "[[version.build]]\nvariants = { tls = \"openssl\" }\n\n"

		files["versions.lock"] = strings.Replace(files["versions.lock"], header, header+wheels(amd64, arm64), 1)
	}
}

func TestResolve_Identity(t *testing.T) {
	amd64Wheel, arm64Wheel := strings.Repeat("a", 64), strings.Repeat("b", 64)
	f := newFixture(t, withWheels(amd64Wheel, arm64Wheel))

	t.Run("host", func(t *testing.T) {
		req := f.request(recipe.BuilderHost)
		req.Patches = []Patch{{Source: "demo", Name: "100-mine.patch", Content: testPatch}}

		// What the identity is of is a contract with every published
		// release: a later brrito that gives another for the same lock
		// publishes every build again.
		want := "publish\n" +
			"version 1.1.0\n" +
			"source demo " + f.sha(t, "demo") + "\n" +
			"source ext " + amd64Wheel + " amd64\n" +
			"source ext " + arm64Wheel + " arm64\n" +
			"source lib " + f.sha(t, "lib") + "\n" +
			"script " + sum(testScript) + "\n" +
			"patch build/patches/demo/010-fix.patch " + sum(testPatch) + "\n" +
			"patch build/patches/demo/020-more.patch " + sum("Subject: more\n\n"+testPatch) + "\n" +
			"bin bin/demo\n" +
			"bin bin/democtl\n" +
			"variants tls=openssl\n" +
			"builder host debian-13\n" +
			"package build-essential\n" +
			"package cmake\n" +
			"package qt6-base-dev\n"

		for _, arch := range []string{"amd64", "arm64"} {
			req.Arch = arch
			spec := resolve(t, req)

			assert.Equal(t, sum(want), spec.Identity(), arch)
		}
	})

	t.Run("container", func(t *testing.T) {
		want := "publish\n" +
			"version 1.1.0\n" +
			"source demo " + f.sha(t, "demo") + "\n" +
			"source ext " + amd64Wheel + " amd64\n" +
			"source ext " + arm64Wheel + " arm64\n" +
			"source lib " + f.sha(t, "lib") + "\n" +
			"source qt " + f.sha(t, "qt") + "\n" +
			"script " + sum(testScript) + "\n" +
			"patch build/patches/demo/010-fix.patch " + sum(testPatch) + "\n" +
			"patch build/patches/demo/020-more.patch " + sum("Subject: more\n\n"+testPatch) + "\n" +
			"patch build/patches/qt/010-qt.patch " + sum(strings.ReplaceAll(testPatch, "main.c", "qt.c")) + "\n" +
			"bin bin/demo\n" +
			"bin bin/democtl\n" +
			"variants tls=openssl\n" +
			"builder container sha256:" + testDigest + "\n" +
			"package build-base\n" +
			"package cmake\n"

		assert.Equal(t, sum(want), resolve(t, f.request(recipe.BuilderContainer)).Identity())
	})
}

// The amd64 and arm64 builds of one version have one identity, which is
// what lets one release hold both, where each has a hash and an ID of its
// own.
func TestResolve_IdentityAcrossArchs(t *testing.T) {
	f := newFixture(t, withWheels(strings.Repeat("a", 64), strings.Repeat("b", 64)))

	for _, builder := range []string{recipe.BuilderContainer, recipe.BuilderHost} {
		amd64 := f.request(builder)
		arm64 := f.request(builder)
		arm64.Arch = "arm64"

		a, b := resolve(t, amd64), resolve(t, arm64)

		require.NotEqual(t, a.Sources, b.Sources, builder)
		assert.NotEqual(t, a.Hash(), b.Hash(), builder)
		assert.NotEqual(t, a.ID(), b.ID(), builder)
		assert.Equal(t, a.Identity(), b.Identity(), builder)

		identity, err := Identity(f.recipe, "1.1.0", map[string]string{"tls": "openssl"}, builder, amd64.Release)
		require.NoError(t, err)
		assert.Equal(t, a.Identity(), identity, builder)
	}
}

func TestResolve_IdentityInputs(t *testing.T) {
	const (
		amd64Wheel = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		arm64Wheel = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)

	withChange := func(change func(files map[string]string)) *fixture {
		return newFixture(t, func(files map[string]string) {
			withWheels(amd64Wheel, arm64Wheel)(files)

			if change != nil {
				change(files)
			}
		})
	}

	base := withChange(nil)
	identity := func(f *fixture, builder string, change func(req *Request)) string {
		req := f.request(builder)
		if change != nil {
			change(&req)
		}

		return resolve(t, req).Identity()
	}

	host0 := identity(base, recipe.BuilderHost, nil)
	container0 := identity(base, recipe.BuilderContainer, nil)
	lib := base.sha(t, "lib")

	recipeChange := func(old, replacement string) func(files map[string]string) {
		return func(files map[string]string) {
			require.Contains(t, files["recipe.toml"], old)
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], old, replacement, 1)
		}
	}

	// Each input on its own gives another identity, and none gives one
	// another input gave.
	another := map[string]string{
		"builder": container0,
		// 1.1.0 under another version, with the same sources.
		"version": identity(withChange(func(files map[string]string) {
			files["versions.lock"] = strings.Replace(files["versions.lock"], "version = \"1.1.0\"", "version = \"1.1.1\"", 1)
		}), recipe.BuilderHost, func(req *Request) { req.Version = "1.1.1" }),
		// The wolfssl build, with the wheels the openssl one has.
		"variant": identity(withChange(func(files map[string]string) {
			const header = "[[version.build]]\nvariants = { tls = \"wolfssl\" }\n\n"

			files["versions.lock"] = strings.Replace(files["versions.lock"], header, header+wheels(amd64Wheel, arm64Wheel), 1)
		}), recipe.BuilderHost, func(req *Request) { req.Variants = map[string]string{"tls": "wolfssl"} }),
		"release": identity(base, recipe.BuilderHost, func(req *Request) { req.Release = "ubuntu-24.04" }),
		"source": identity(withChange(func(files map[string]string) {
			files["versions.lock"] = strings.ReplaceAll(files["versions.lock"], lib, strings.Repeat("3", 64))
		}), recipe.BuilderHost, nil),
		// A source of the other architecture is part of this one's
		// identity, or a release whose arm64 build is stale would read as
		// current from amd64.
		"other arch's source": identity(newFixture(t, withWheels(amd64Wheel, strings.Repeat("c", 64))), recipe.BuilderHost, nil),
		"script": identity(withChange(func(files map[string]string) {
			files["build/build.sh"] += "strip \"$BRRITO_OUT\"/bin/*\n"
		}), recipe.BuilderHost, nil),
		"recipe patch": identity(withChange(func(files map[string]string) {
			files["build/patches/demo/010-fix.patch"] += "\n"
		}), recipe.BuilderHost, nil),
		"bins": identity(withChange(recipeChange(`"bin/democtl"`, `"bin/demo-ctl"`)), recipe.BuilderHost, nil),
		"host packages": identity(withChange(recipeChange(`["build-essential", "cmake"]`, `["build-essential", "cmake", "ninja-build"]`)),
			recipe.BuilderHost, nil),
		"release packages": identity(withChange(func(files map[string]string) {
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source.build.host.release.debian-13]\npackages = [\"qt6-base-dev\"]",
				"[source.build.host.release.debian-13]\npackages = [\"qt6-base-dev\", \"libssl-dev\"]", 1)
		}), recipe.BuilderHost, nil),
		"image": identity(withChange(recipeChange(testDigest+`"`, strings.Repeat("2", 64)+`"`)), recipe.BuilderContainer, nil),
		"image packages": identity(withChange(recipeChange(`["build-base", "cmake"]`, `["build-base", "cmake", "ninja"]`)),
			recipe.BuilderContainer, nil),
		"container patch": identity(withChange(func(files map[string]string) {
			files["build/patches/qt/010-qt.patch"] += "\n"
		}), recipe.BuilderContainer, nil),
	}

	seen := map[string]string{host0: "host"}

	for name, got := range another {
		if earlier, ok := seen[got]; ok {
			assert.Fail(t, "same identity", "%s and %s", name, earlier)
		}

		seen[got] = name
	}

	assert.Len(t, seen, len(another)+1)

	userPatch := func(source, name, content string) func(req *Request) {
		return func(req *Request) { req.Patches = []Patch{{Source: source, Name: name, Content: content}} }
	}

	// What is of one build alone, and the order a recipe writes a list in,
	// leave the identity as it is.
	same := map[string]string{
		"arch":              identity(base, recipe.BuilderHost, func(req *Request) { req.Arch = "arm64" }),
		"user patch":        identity(base, recipe.BuilderHost, userPatch("demo", "a.patch", testPatch)),
		"user patch source": identity(base, recipe.BuilderHost, userPatch("lib", "b.patch", testPatch+" ")),
		"bins order":        identity(withChange(recipeChange(`["bin/demo", "bin/democtl"]`, `["bin/democtl", "bin/demo"]`)), recipe.BuilderHost, nil),
		"packages order":    identity(withChange(recipeChange(`["build-essential", "cmake"]`, `["cmake", "build-essential"]`)), recipe.BuilderHost, nil),
		// The runtime packages are the instance's and not the build's.
		"runtime packages": identity(withChange(recipeChange(`runtime  = ["libssl3"]`, `runtime  = ["libssl3", "zlib1g"]`)), recipe.BuilderHost, nil),
		// A patch of a source this builder does not fetch is no part of
		// the build.
		"skipped patch": identity(withChange(func(files map[string]string) {
			files["build/patches/qt/010-qt.patch"] += "\n"
		}), recipe.BuilderHost, nil),
		// Another build in the lock is another identity's.
		"other build": identity(withChange(func(files map[string]string) {
			files["versions.lock"] = strings.Replace(files["versions.lock"], "version = \"1.0.0\"", "version = \"0.9.0\"", 1)
		}), recipe.BuilderHost, nil),
	}

	for name, got := range same {
		assert.Equal(t, host0, got, name)
	}

	// The image's tag is for people, and a container build has no release.
	assert.Equal(t, container0, identity(withChange(recipeChange("alpine:3.23@", "alpine:3.24@")), recipe.BuilderContainer, nil))
	assert.Equal(t, container0, identity(base, recipe.BuilderContainer, func(req *Request) { req.Release = "ubuntu-24.04" }))
}

// Every build the shipped locks hold has one identity on both
// architectures, Deluge's with a wheel for each among them.
func TestIdentity_Shipped(t *testing.T) {
	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	builds := 0

	for _, r := range c.List() {
		def := r.Source.Build
		if def == nil {
			continue
		}

		for _, version := range r.Lock.Versions {
			for _, locked := range version.Builds {
				for _, builder := range def.Builders {
					releases := []string{""}
					if builder == recipe.BuilderHost {
						releases = slices.DeleteFunc(slices.Clone(recipe.Releases), func(release string) bool {
							_, whole := r.Unsupported[release]
							_, host := def.Host.UnsupportedFor(release, locked.Variants)

							return whole || host
						})
					}

					for _, release := range releases {
						name := fmt.Sprintf("%s %s %s %s %s", r.Name, version.Version, recipe.FormatVariants(locked.Variants), builder, release)

						identity, err := Identity(r, version.Version, locked.Variants, builder, release)
						require.NoError(t, err, name)
						assert.Len(t, identity, 64, name)

						builds++
					}
				}
			}
		}
	}

	assert.NotZero(t, builds)
}

// Identity refuses what Resolve refuses, since a published build is one an
// architecture can make.
func TestIdentity_Refused(t *testing.T) {
	f := newFixture(t, nil)
	openssl := map[string]string{"tls": "openssl"}

	tests := []struct {
		name     string
		version  string
		variants map[string]string
		builder  string
		release  string
		want     string
	}{
		{"version", "9.9.9", openssl, recipe.BuilderContainer, "", "the lock of demo has no version 9.9.9"},
		{"variants", "1.0.0", map[string]string{"tls": "wolfssl"}, recipe.BuilderContainer, "", "the lock of demo has no build of version 1.0.0 with tls=wolfssl"},
		{"builder", "1.1.0", openssl, "chroot", "", "recipe demo does not build on builder 'chroot'"},
		{"no release", "1.1.0", openssl, recipe.BuilderHost, "", "release '' is not one a host build can be of"},
		{"unsupported release", "1.1.0", openssl, recipe.BuilderHost, "ubuntu-22.04", "recipe demo does not build on the host on ubuntu-22.04: it ships Qt 6.2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Identity(f.recipe, tt.version, tt.variants, tt.builder, tt.release)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// A recipe's patch of a source the build does not fetch is left out. The
// other two policies are there for the maintainer to pick from.
func TestResolve_PatchWithoutSource(t *testing.T) {
	f := newFixture(t, nil)

	const qtPatch = "build/patches/qt/010-qt.patch"

	// The host build of 1.1.0 has no qt, which the container build fetches.
	other := f.request(recipe.BuilderHost)

	// 1.0.0 has no qt on any builder.
	dropped := f.request(recipe.BuilderContainer)
	dropped.Version = "1.0.0"

	tests := []struct {
		name    string
		policy  patchPolicy
		req     Request
		skipped []string
		want    string
	}{
		{"skip_other_builder", patchSkip, other, []string{qtPatch}, ""},
		{"skip_dropped", patchSkip, dropped, []string{qtPatch}, ""},
		{"skip_other_builder_only_other_builder", patchSkipOtherBuilder, other, []string{qtPatch}, ""},
		{"skip_other_builder_only_dropped", patchSkipOtherBuilder, dropped, nil, "patch build/patches/qt/010-qt.patch of recipe demo is for source qt, which the build of version 1.0.0 on builder container does not fetch: it fetches demo, lib"},
		{"fail_other_builder", patchFail, other, nil, "which the build of version 1.1.0 on builder host does not fetch: it fetches demo, lib"},
		{"fail_dropped", patchFail, dropped, nil, "which the build of version 1.0.0 on builder container does not fetch"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy := recipePatchWithoutSource
			recipePatchWithoutSource = tt.policy

			t.Cleanup(func() { recipePatchWithoutSource = policy })

			spec, err := Resolve(tt.req)
			if tt.want != "" {
				require.ErrorContains(t, err, tt.want)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.skipped, spec.Skipped)
			assert.Len(t, spec.RecipePatches, 2)
		})
	}

	// A build with every source has every patch, whatever the policy.
	recipePatchWithoutSource = patchFail

	t.Cleanup(func() { recipePatchWithoutSource = patchSkip })

	spec, err := Resolve(f.request(recipe.BuilderContainer))
	require.NoError(t, err)
	assert.Empty(t, spec.Skipped)
	assert.Len(t, spec.RecipePatches, 3)
}

// The spec is the build's identity, and the caller's map is the caller's.
func TestResolve_OwnsVariants(t *testing.T) {
	f := newFixture(t, nil)
	req := f.request(recipe.BuilderHost)
	spec := resolve(t, req)
	hash := spec.Hash()

	req.Variants["tls"] = "wolfssl"

	assert.Equal(t, hash, spec.Hash())
	assert.Equal(t, map[string]string{"tls": "openssl"}, spec.Variants)
}

func TestResolve_Refused(t *testing.T) {
	f := newFixture(t, nil)

	tests := []struct {
		name    string
		builder string
		change  func(req *Request)
		want    string
	}{
		{"no_recipe", recipe.BuilderHost, func(req *Request) { req.Recipe = nil }, "recipe has no build source"},
		{"builder_unknown", "docker", nil, "recipe demo does not build on builder 'docker': it lists container, host"},
		{"arch", recipe.BuilderHost, func(req *Request) { req.Arch = "amd64\narch arm64" }, "is not one a build can be of"},
		{"no_arch", recipe.BuilderHost, func(req *Request) { req.Arch = "" }, "is not one a build can be of"},
		{"version_not_in_lock", recipe.BuilderHost, func(req *Request) { req.Version = "0.9.0" }, "the lock of demo has no version 0.9.0, and a build needs the sources the lock pins"},
		{"no_build_of_variants", recipe.BuilderHost, func(req *Request) {
			req.Version = "1.0.0"
			req.Variants = map[string]string{"tls": "wolfssl"}
		}, "the lock of demo has no build of version 1.0.0 with tls=wolfssl"},
		{"no_variants", recipe.BuilderHost, func(req *Request) { req.Variants = nil }, "the lock of demo has no build of version 1.1.0"},
		{"no_release", recipe.BuilderHost, func(req *Request) { req.Release = "" }, "release '' is not one a host build can be of"},
		{"release_line_break", recipe.BuilderHost, func(req *Request) { req.Release = "debian-13\nuser-patch" }, "is not one a host build can be of"},
		{"release_unsupported", recipe.BuilderHost, func(req *Request) { req.Release = "debian-12" }, "recipe demo does not build on the host on debian-12: it ships Qt 6.4"},
		{"release_unsupported_for_variant", recipe.BuilderHost, func(req *Request) {
			req.Release = "ubuntu-26.04"
			req.Variants = map[string]string{"tls": "wolfssl"}
		}, "does not build on the host on ubuntu-26.04: its wolfSSL is too new"},
		{"release_unknown", recipe.BuilderHost, func(req *Request) { req.Release = "debian-14" }, "and not for this machine's release debian-14"},
		// The user asked for a program with this patch. The host build has
		// no qt to patch, and a build without the patch would look like one
		// with it.
		{"user_patch_of_source_not_fetched", recipe.BuilderHost, func(req *Request) {
			req.Patches = []Patch{{Source: "qt", Name: "a.patch", Content: testPatch}}
		}, "patch a.patch is for source qt, which this build of demo on builder host does not fetch: it fetches demo, lib"},
		{"user_patch_of_no_source", recipe.BuilderContainer, func(req *Request) {
			req.Patches = []Patch{{Source: "boost", Name: "a.patch", Content: testPatch}}
		}, "patch a.patch is for source boost, which this build of demo on builder container does not fetch: it fetches demo, lib, qt"},
		{"user_patch_twice", recipe.BuilderHost, func(req *Request) {
			req.Patches = []Patch{{Source: "demo", Name: "a.patch", Content: testPatch}, {Source: "lib", Name: "a.patch", Content: testPatch}, {Source: "demo", Name: "a.patch", Content: testPatch}}
		}, "patch a.patch of source demo is given twice"},
		{"user_patch_option", recipe.BuilderHost, func(req *Request) {
			req.Patches = []Patch{{Source: "demo", Name: "--directory=.patch", Content: testPatch}}
		}, "must be a .patch file"},
		{"user_patch_path", recipe.BuilderHost, func(req *Request) {
			req.Patches = []Patch{{Source: "demo", Name: "../../etc/a.patch", Content: testPatch}}
		}, "must be a .patch file"},
		{"user_patch_source_path", recipe.BuilderHost, func(req *Request) {
			req.Patches = []Patch{{Source: "../demo", Name: "a.patch", Content: testPatch}}
		}, "which is not the name of a source"},
		{"user_patch_no_diff", recipe.BuilderHost, func(req *Request) {
			req.Patches = []Patch{{Source: "demo", Name: "a.patch", Content: "1c1\n< a\n---\n> b\n"}}
		}, "patch a.patch of source demo holds no unified diff"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := f.request(tt.builder)
			if tt.change != nil {
				tt.change(&req)
			}

			_, err := Resolve(req)
			require.ErrorContains(t, err, tt.want)
		})
	}

	t.Run("no_build_source", func(t *testing.T) {
		req := f.request(recipe.BuilderHost)
		r := *f.recipe
		r.Source.Build = nil
		req.Recipe = &r

		_, err := Resolve(req)
		require.ErrorContains(t, err, "recipe has no build source")
	})
}

func TestBuilder_Build_Host(t *testing.T) {
	f := newFixture(t, nil)
	m := newMachine(t, f)

	// cmake was installed for another package's sake, and qt6-base-dev by
	// hand. build-essential is not there.
	m.PutPackage("cmake", true)
	m.PutPackage("qt6-base-dev", false)

	req := f.request(recipe.BuilderHost)
	req.Patches = []Patch{{Source: "lib", Name: "mine.patch", Content: testPatch}}
	spec := resolve(t, req)

	var during []string

	m.OnIsolated(func(ctx context.Context, command []string) (string, int) {
		for _, name := range []string{"build-essential", "cmake", "qt6-base-dev"} {
			during = append(during, name+" "+m.auto(t, name))
		}

		// The script and the patched sources are there, and nothing else of
		// the build's is in the tree.
		script, err := m.ReadFile(testTree + "/build.sh")
		require.NoError(t, err)
		assert.Equal(t, testScript, string(script))
		assert.False(t, m.exists(testTree+"/patches"))
		assert.False(t, m.exists(testTree+"/packages"))
		assert.True(t, m.exists(testWork+"/packages"))

		return m.script(t, "compiling\n", 0)(ctx, command)
	})

	res, err := m.builder.Build(t.Context(), spec)
	require.NoError(t, err)

	assert.Equal(t, Result{
		ID:    spec.ID(),
		Dir:   testStore + "/demo/" + spec.ID(),
		Log:   testLogs + "/demo/" + spec.ID() + ".log",
		Built: true,
		Outputs: map[string]string{
			"bin/demo":    sum("demo 1.1.0\n"),
			"bin/democtl": sum("democtl 1.1.0\n"),
		},
	}, res)

	env := []string{
		"BRRITO_OUT=" + testTree + "/out",
		"BRRITO_BUILDER=host",
		"BRRITO_ARCH=amd64",
		"BRRITO_VERSION=1.1.0",
		"BRRITO_JOBS=4",
		"HOME=" + testTree + "/home",
		"TMPDIR=" + testTree + "/tmp",
		"BRRITO_SRC_DEMO=" + testTree + "/src/demo",
		"BRRITO_SRC_LIB=" + testTree + "/src/lib",
		"BRRITO_VARIANT_TLS=openssl",
	}

	assert.Equal(t, []host.IsolatedRun{{
		Unit:    "brrito-build.service",
		Command: []string{"/bin/sh", "-eu", testTree + "/build.sh"},
		Env:     env,
		Dir:     testTree,
		Log:     res.Log,
	}}, m.IsolatedRuns())
	assert.Empty(t, m.ContainerRuns())

	// The recipe's patches, then the user's, each beside the tree.
	assert.Equal(t, []string{
		testTree + "/src/demo patches/recipe/demo/010-fix.patch " + sum(testPatch)[:8],
		testTree + "/src/demo patches/recipe/demo/020-more.patch " + sum("Subject: more\n\n" + testPatch)[:8],
		testTree + "/src/lib patches/user/lib/mine.patch " + sum(testPatch)[:8],
	}, m.patches)

	for _, cmd := range m.Commands() {
		assert.Equal(t, []string{"-p1", "--forward", "--batch", "--fuzz=0", "--unified", "--no-backup-if-mismatch"}, cmd.Args[:6])
		assert.Equal(t, []string{"LC_ALL=C"}, cmd.Env)
	}

	// The packages were all installed by hand while the script ran, and
	// each is afterwards what it was, or apt's to take.
	assert.Equal(t, []string{"build-essential manual", "cmake manual", "qt6-base-dev manual"}, during)
	assert.Equal(t, "auto", m.auto(t, "build-essential"))
	assert.Equal(t, "auto", m.auto(t, "cmake"))
	assert.Equal(t, "manual", m.auto(t, "qt6-base-dev"))

	// What a killed brrito may have left was ended before anything else.
	assert.Equal(t, []string{"brrito-build.service", "brrito-build"}, m.Ended())

	program, err := m.ReadFile(res.Dir + "/bin/democtl")
	require.NoError(t, err)
	assert.Equal(t, "democtl 1.1.0\n", string(program))

	log, err := m.ReadFile(res.Log)
	require.NoError(t, err)
	assert.Equal(t, "brrito build of demo 1.1.0 as "+spec.ID()+"\n"+
		"builder: host debian-13\n"+
		"variants: tls=openssl\n"+
		"patch build/patches/qt/010-qt.patch is left out: this build fetches no source of its name\n"+
		"source demo: https://example.com/demo-1.1.0.tar.gz sha256 "+f.sha(t, "demo")+"\n"+
		"source lib: https://example.com/lib-2.0.tar.gz sha256 "+f.sha(t, "lib")+"\n"+
		"patch build/patches/demo/010-fix.patch of source demo:\npatching file main.c\n"+
		"patch build/patches/demo/020-more.patch of source demo:\npatching file main.c\n"+
		"patch mine.patch of source lib:\npatching file main.c\n"+
		"installing the build's packages: build-essential, cmake\n"+
		"compiling\n", string(log))

	// The tree and the patches are gone, and the tarballs stay.
	assert.False(t, m.exists(testTree))
	assert.False(t, m.exists(testWork+"/patches"))
	assert.False(t, m.exists(testWork+"/packages"))

	sources, err := m.ReadDir(testCache + "/sources")
	require.NoError(t, err)
	assert.Len(t, sources, 2)

	// A build the store holds is not built again.
	again, err := m.builder.Build(t.Context(), spec)
	require.NoError(t, err)

	// Its log may be long gone, so none is named.
	res.Built = false
	res.Log = ""
	assert.Equal(t, res, again)
	assert.Len(t, m.IsolatedRuns(), 1)
	assert.Len(t, m.patches, 3)
}

func TestBuilder_Build_Container(t *testing.T) {
	f := newFixture(t, nil)
	m := newMachine(t, f)
	spec := resolve(t, f.request(recipe.BuilderContainer))

	scripts := map[string]string{}

	m.OnContainer(func(ctx context.Context, command []string) (string, int) {
		name := command[len(command)-1]

		content, err := m.ReadFile(name)
		require.NoError(t, err)

		scripts[path.Base(name)] = string(content)

		return m.script(t, "compiling in a container\n", 0)(ctx, command)
	})

	res, err := m.builder.Build(t.Context(), spec)
	require.NoError(t, err)

	assert.True(t, res.Built)
	assert.True(t, res.PulledImage)
	assert.Equal(t, []string{testImage}, m.Pulls())

	env := []string{
		"BRRITO_OUT=" + testTree + "/out",
		"BRRITO_BUILDER=container",
		"BRRITO_ARCH=amd64",
		"BRRITO_VERSION=1.1.0",
		"BRRITO_JOBS=4",
		"HOME=" + testTree + "/home",
		"TMPDIR=" + testTree + "/tmp",
		"BRRITO_SRC_DEMO=" + testTree + "/src/demo",
		"BRRITO_SRC_LIB=" + testTree + "/src/lib",
		"BRRITO_SRC_QT=" + testTree + "/src/qt",
		"BRRITO_VARIANT_TLS=openssl",
	}

	// The packages are fetched with a network, and the script runs with
	// none.
	assert.Equal(t, []host.ContainerRun{
		{Container: "brrito-build", Image: testImage, Command: []string{"/bin/sh", testTree + "/setup.sh"}, Dir: testTree, Network: true, Log: res.Log},
		{Container: "brrito-build", Image: testImage, Command: []string{"/bin/sh", testTree + "/run.sh"}, Env: env, Dir: testTree, Log: res.Log},
	}, m.ContainerRuns())
	assert.Empty(t, m.IsolatedRuns())

	assert.Equal(t, `#!/bin/sh
set -eu
command -v apk >/dev/null || { echo "brrito: the builder image has no apk, the package manager a build's packages come from" >&2; exit 1; }
mkdir -p `+testTree+`/apk
echo "brrito: fetching the builder's packages"
apk add --no-cache --simulate --quiet build-base cmake
apk fetch --no-cache --recursive --output `+testTree+`/apk build-base cmake
ls `+testTree+`/apk/*.apk >/dev/null 2>&1 || { echo "brrito: apk fetched no package" >&2; exit 1; }
`, scripts["setup.sh"])

	assert.Equal(t, `#!/bin/sh
set -eu
echo "brrito: installing the builder's packages"
apk add --no-network --repositories-file /dev/null `+testTree+`/apk/*.apk
echo "brrito: running the build script"
exec /bin/sh -eu `+testTree+`/build.sh
`, scripts["run.sh"])

	// The container build compiles Qt, so the recipe's patch of it applies.
	require.Len(t, m.patches, 3)
	assert.Contains(t, m.patches[2], testTree+"/src/qt patches/recipe/qt/010-qt.patch")

	// apt gave the build nothing.
	assert.Equal(t, "missing", m.auto(t, "build-essential"))
	assert.Equal(t, "missing", m.auto(t, "cmake"))

	log, err := m.ReadFile(res.Log)
	require.NoError(t, err)
	assert.Contains(t, string(log), "builder: container "+testImage+"\n")
	assert.Contains(t, string(log), "pulling "+testImage+"\nfetched\ncompiling in a container\n")

	// An image that is there is not pulled, and the next build says so.
	other := f.request(recipe.BuilderContainer)
	other.Version = "1.0.0"

	res, err = m.builder.Build(t.Context(), resolve(t, other))
	require.NoError(t, err)
	assert.False(t, res.PulledImage)
	assert.Len(t, m.Pulls(), 1)
}

func TestBuilder_Build_Container_NoPackages(t *testing.T) {
	f := newFixture(t, func(files map[string]string) {
		files["recipe.toml"] = strings.Replace(files["recipe.toml"], `packages = ["build-base", "cmake"]`, `packages = []`, 1)
	})
	m := newMachine(t, f)

	var script string

	m.OnContainer(func(ctx context.Context, command []string) (string, int) {
		content, err := m.ReadFile(command[len(command)-1])
		require.NoError(t, err)

		script = string(content)

		return m.script(t, "", 0)(ctx, command)
	})

	_, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderContainer)))
	require.NoError(t, err)

	// No setup, and so no run with a network at all.
	require.Len(t, m.ContainerRuns(), 1)
	assert.False(t, m.ContainerRuns()[0].Network)
	assert.NotContains(t, script, "apk")
}

// A machine without D-Bus's system bus cannot run the container builder.
// The build is refused before it fetches a source or pulls the image, with
// what to do, and the host builder still runs there.
func TestBuilder_Build_Container_NoSystemBus(t *testing.T) {
	f := newFixture(t, nil)

	m := newMachine(t, f)
	m.DropSystemBus()

	_, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderContainer)))
	require.ErrorContains(t, err, "could not build demo 1.1.0: the container builder runs podman, which needs D-Bus's system bus, and this machine has none: sudo brrito repair podman installs dbus, or build with --set builder=host")

	assert.Empty(t, m.Pulls())
	assert.Empty(t, m.ContainerRuns())
	assert.False(t, m.exists(testCache+"/sources"), "no source was fetched")

	res, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderHost)))
	require.NoError(t, err)
	assert.True(t, res.Built)
}

// Debian's dbus package starts no bus until the next boot. The builder
// starts its socket, as the boot would, and builds.
func TestBuilder_Build_Container_SystemBusNotStarted(t *testing.T) {
	f := newFixture(t, nil)

	m := newMachine(t, f)
	m.DropSystemBus()
	m.PutPackage("dbus", false)
	m.ShipUnit("dbus", host.SystemBusUnit, false)

	res, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderContainer)))
	require.NoError(t, err)
	assert.True(t, res.Built)

	assert.Equal(t, host.UnitActive, m.Unit(host.SystemBusUnit).Active)
	assert.Len(t, m.ContainerRuns(), 2)

	log, err := m.ReadFile(res.Log)
	require.NoError(t, err)
	assert.Contains(t, string(log), "started dbus.socket")
}

func TestBuilder_Build_Container_Errors(t *testing.T) {
	f := newFixture(t, nil)

	t.Run("no_podman", func(t *testing.T) {
		m := newMachine(t, f)
		m.RemovePackage("podman")

		_, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderContainer)))
		require.ErrorIs(t, err, host.ErrNoPodman)
		assert.Empty(t, m.ContainerRuns())
	})

	t.Run("pull", func(t *testing.T) {
		m := newMachine(t, f)
		m.FailPulls(errors.New("registry is down"))

		res, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderContainer)))
		require.ErrorContains(t, err, "could not pull builder image")
		assert.Empty(t, m.ContainerRuns())
		assert.False(t, res.PulledImage)
	})

	t.Run("setup", func(t *testing.T) {
		m := newMachine(t, f)
		m.OnContainer(func(context.Context, []string) (string, int) { return "ERROR: unable to select packages\n", 1 })

		spec := resolve(t, f.request(recipe.BuilderContainer))

		res, err := m.builder.Build(t.Context(), spec)
		require.ErrorContains(t, err, "could not fetch the builder's packages")

		// The image is on the machine for whoever keeps track of it, and
		// the failed build says so.
		assert.Equal(t, Result{ID: spec.ID(), Log: m.builder.LogPath(spec), PulledImage: true}, res)

		// The script never ran.
		assert.Len(t, m.ContainerRuns(), 1)

		log, err := m.ReadFile(m.builder.LogPath(spec))
		require.NoError(t, err)
		assert.Contains(t, string(log), "ERROR: unable to select packages\n")
	})
}

func TestBuilder_Build_PatchFails(t *testing.T) {
	f := newFixture(t, nil)

	const failed = "patching file main.c\nHunk #1 FAILED at 133.\n1 out of 1 hunk FAILED -- saving rejects to file main.c.rej\n"

	tests := []struct {
		name  string
		patch string
		want  PatchError
		msg   string
	}{
		{
			name:  "recipe",
			patch: "020-more.patch",
			want:  PatchError{Patch: "build/patches/demo/020-more.patch", Source: "demo", Hunks: []string{"Hunk #1 FAILED at 133", "1 out of 1 hunk FAILED"}},
			msg:   "the recipe's patch build/patches/demo/020-more.patch does not apply to source demo: Hunk #1 FAILED at 133. 1 out of 1 hunk FAILED",
		},
		{
			name:  "user",
			patch: "mine.patch",
			want:  PatchError{Patch: "mine.patch", Source: "lib", User: true, Hunks: []string{"Hunk #1 FAILED at 133", "1 out of 1 hunk FAILED"}},
			msg:   "patch mine.patch does not apply to source lib: Hunk #1 FAILED at 133. 1 out of 1 hunk FAILED",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t, f)
			m.patchResult[tt.patch] = host.Result{Stdout: failed, ExitCode: 1}

			req := f.request(recipe.BuilderHost)
			req.Patches = []Patch{{Source: "lib", Name: "mine.patch", Content: testPatch}}
			spec := resolve(t, req)

			res, err := m.builder.Build(t.Context(), spec)

			patchErr, ok := errors.AsType[*PatchError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tt.want, *patchErr)
			assert.Equal(t, Result{ID: spec.ID(), Log: m.builder.LogPath(spec)}, res)
			require.ErrorContains(t, err, "could not build demo 1.1.0, the log is "+m.builder.LogPath(spec)+": "+tt.msg)

			// It stopped at the patch: nothing after it applied, nothing was
			// installed, and nothing ran.
			assert.Contains(t, m.patches[len(m.patches)-1], tt.patch)
			assert.Equal(t, "missing", m.auto(t, "build-essential"))
			assert.Empty(t, m.IsolatedRuns())

			has, err := m.builder.store.HasBuild(spec.stored())
			require.NoError(t, err)
			assert.False(t, has)
			assert.False(t, m.exists(testTree))
			assert.False(t, m.exists(testWork+"/patches"))

			// The log has all patch said.
			log, err := m.ReadFile(m.builder.LogPath(spec))
			require.NoError(t, err)
			assert.Contains(t, string(log), "saving rejects to file main.c.rej")
		})
	}

	t.Run("patch_missing", func(t *testing.T) {
		m := newMachine(t, f)
		m.OnRun(func(host.Command) (host.Result, error) {
			return host.Result{}, errors.New("executable file not found in $PATH")
		})

		_, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderHost)))
		require.ErrorContains(t, err, "could not apply patch build/patches/demo/010-fix.patch to source demo")

		_, ok := errors.AsType[*PatchError](err)
		assert.False(t, ok)
	})

	// patch was killed half way through a hunk, which is no hunk that
	// failed.
	t.Run("canceled", func(t *testing.T) {
		m := newMachine(t, f)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		m.OnRun(func(host.Command) (host.Result, error) {
			cancel()

			return host.Result{Stdout: "patching file main.c\nHunk #1 FAILED at 133.\n", ExitCode: 1}, nil
		})

		_, err := m.builder.Build(ctx, resolve(t, f.request(recipe.BuilderHost)))
		require.ErrorIs(t, err, context.Canceled)

		_, ok := errors.AsType[*PatchError](err)
		assert.False(t, ok)
	})
}

func TestFailedHunks(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   []string
	}{
		{"hunks", "patching file a.c\nHunk #1 succeeded at 10 (offset 2 lines).\nHunk #2 FAILED at 133.\nHunk #3 FAILED at 150.\n2 out of 3 hunks FAILED -- saving rejects to file a.c.rej\npatching file b.c\n", []string{"Hunk #2 FAILED at 133", "Hunk #3 FAILED at 150", "2 out of 3 hunks FAILED"}},
		{"no_file", "can't find file to patch at input line 3\nPerhaps you used the wrong -p or --strip option?\nNo file to patch.  Skipping patch.\n1 out of 1 hunk ignored\n", []string{"can't find file to patch at input line 3", "Perhaps you used the wrong -p or --strip option?", "No file to patch.  Skipping patch", "1 out of 1 hunk ignored"}},
		{"applied_already", "patching file a.c\nReversed (or previously applied) patch detected!  Skipping patch.\n1 out of 1 hunk ignored -- saving rejects to file a.c.rej\n", []string{"patching file a.c", "Reversed (or previously applied) patch detected!  Skipping patch", "1 out of 1 hunk ignored -- saving rejects to file a.c.rej"}},
		{"nothing", "\n", []string{"patch said nothing"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, failedHunks(strings.TrimSpace(tt.output)))
		})
	}

	long := strings.Repeat("a line\n", 50)
	assert.Len(t, failedHunks(long), patchMaxLines)
}

func TestBuilder_Build_ScriptFails(t *testing.T) {
	f := newFixture(t, nil)

	tests := []struct {
		name  string
		code  int
		check func(t *testing.T, err error)
	}{
		{"exit", 2, func(t *testing.T, err error) {
			t.Helper()

			exitErr, ok := errors.AsType[*host.ExitError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, 2, exitErr.Result.ExitCode)
		}},
		// The kernel's when the compile ran the machine out of memory.
		{"killed", -9, func(t *testing.T, err error) {
			t.Helper()
			require.ErrorIs(t, err, host.ErrKilled)
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t, f)
			m.OnIsolated(m.script(t, "main.c:2: error: expected ';'\n", tt.code))

			spec := resolve(t, f.request(recipe.BuilderHost))

			_, err := m.builder.Build(t.Context(), spec)
			require.ErrorContains(t, err, "could not build demo 1.1.0, the log is "+testLogs+"/demo/"+spec.ID()+".log: host build failed")
			tt.check(t, err)

			has, err := m.builder.store.HasBuild(spec.stored())
			require.NoError(t, err)
			assert.False(t, has)
			assert.False(t, m.exists(testTree))

			// The packages go back to apt after a build that failed too.
			assert.Equal(t, "auto", m.auto(t, "build-essential"))
			assert.False(t, m.exists(testWork+"/packages"))

			log, err := m.ReadFile(m.builder.LogPath(spec))
			require.NoError(t, err)
			assert.Contains(t, string(log), "main.c:2: error: expected ';'\n")

			// The next build starts over, with a log of its own.
			m.OnIsolated(m.script(t, "compiled\n", 0))

			res, err := m.builder.Build(t.Context(), spec)
			require.NoError(t, err)
			assert.True(t, res.Built)

			log, err = m.ReadFile(res.Log)
			require.NoError(t, err)
			assert.NotContains(t, string(log), "error: expected")
			assert.Equal(t, 1, strings.Count(string(log), "brrito build of demo"))
		})
	}
}

func TestBuilder_Build_Output(t *testing.T) {
	f := newFixture(t, nil)

	tests := []struct {
		name   string
		script func(m *testMachine) error
		want   string
	}{
		{"nothing_installed", func(*testMachine) error { return nil }, "the build's output has no file 'bin/demo'"},
		{"one_bin", func(m *testMachine) error {
			return errors.Join(m.MkdirAll(testTree+"/out/bin", 0o755), m.WriteFile(testTree+"/out/bin/demo", []byte("x"), 0o755))
		}, "the build's output has no file 'bin/democtl'"},
		{"link_out", func(m *testMachine) error {
			return errors.Join(m.MkdirAll(testTree+"/out/bin", 0o755), m.Symlink(testTree+"/src/demo/main.c", testTree+"/out/bin/demo"))
		}, "the symlink points out of the build's output"},
		// The script runs as an unprivileged user and brrito copies its
		// output as root, so a link in place of the output would have root
		// copy whatever it points at into the store.
		{"output_is_a_link", func(m *testMachine) error {
			return errors.Join(
				m.MkdirAll("/root/secret/bin", 0o700),
				m.WriteFile("/root/secret/bin/demo", []byte("x"), 0o700),
				m.WriteFile("/root/secret/bin/democtl", []byte("x"), 0o700),
				m.RemoveAll(testTree+"/out"),
				m.Symlink("/root/secret", testTree+"/out"),
			)
		}, "is not a directory"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t, f)
			m.OnIsolated(func(context.Context, []string) (string, int) {
				if err := tt.script(m); err != nil {
					return err.Error(), 1
				}

				return "", 0
			})

			spec := resolve(t, f.request(recipe.BuilderHost))

			_, err := m.builder.Build(t.Context(), spec)
			require.ErrorContains(t, err, tt.want)

			assert.False(t, m.exists(testStore+"/demo/"+spec.ID()))
			assert.False(t, m.exists(testTree))
		})
	}
}

func TestBuilder_Build_Sources(t *testing.T) {
	f := newFixture(t, nil)

	t.Run("checksum", func(t *testing.T) {
		m := newMachine(t, f)
		f.tarballs["https://example.com/lib-2.0.tar.gz"] = tarball(t, "lib-2.0", map[string]string{"main.c": "tampered"})

		t.Cleanup(func() { *f = *newFixture(t, nil) })

		spec := resolve(t, f.request(recipe.BuilderHost))

		_, err := m.builder.Build(t.Context(), spec)
		require.ErrorIs(t, err, store.ErrChecksum)

		// Before any patch, any package and any script.
		assert.Empty(t, m.patches)
		assert.Empty(t, m.IsolatedRuns())
		assert.Equal(t, "missing", m.auto(t, "build-essential"))
		assert.False(t, m.exists(testTree))
	})
}

func TestBuilder_Build_OwnPackages(t *testing.T) {
	f := newFixture(t, nil)

	t.Run("installed_when_missing", func(t *testing.T) {
		m := newMachine(t, f)
		m.RemovePackage(store.CAPackage)
		m.RemovePackage(PatchPackage)

		spec := resolve(t, f.request(recipe.BuilderHost))

		res, err := m.builder.Build(t.Context(), spec)
		require.NoError(t, err)

		// brrito's own stay, as packages of whatever is built here.
		assert.Equal(t, "manual", m.auto(t, store.CAPackage))
		assert.Equal(t, "manual", m.auto(t, PatchPackage))

		log, err := m.ReadFile(res.Log)
		require.NoError(t, err)
		assert.Contains(t, string(log), "installing ca-certificates, patch\n")
	})

	t.Run("no_patch_without_patches", func(t *testing.T) {
		plain := newFixture(t, func(files map[string]string) {
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], `patches  = ["build/patches/demo/010-fix.patch", "build/patches/demo/020-more.patch", "build/patches/qt/010-qt.patch"]`, `patches  = []`, 1)
			for name := range files {
				if strings.HasPrefix(name, "build/patches/") {
					delete(files, name)
				}
			}
		})

		m := newMachine(t, plain)
		m.RemovePackage(PatchPackage)

		_, err := m.builder.Build(t.Context(), resolve(t, plain.request(recipe.BuilderHost)))
		require.NoError(t, err)

		assert.Equal(t, "missing", m.auto(t, PatchPackage))
		assert.Empty(t, m.patches)
	})

	t.Run("left_as_they_are", func(t *testing.T) {
		m := newMachine(t, f)
		m.PutPackage(PatchPackage, true)

		_, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderHost)))
		require.NoError(t, err)

		assert.Equal(t, "auto", m.auto(t, PatchPackage))
	})

	t.Run("apt_locked", func(t *testing.T) {
		m := newMachine(t, f)
		m.RemovePackage(PatchPackage)
		m.LockApt(true)

		_, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderHost)))
		require.ErrorContains(t, err, "could not install patch")
		assert.Empty(t, m.patches)
	})
}

func TestBuilder_Build_PackagesFail(t *testing.T) {
	f := newFixture(t, func(files map[string]string) {
		files["recipe.toml"] = strings.Replace(files["recipe.toml"], `["build-essential", "cmake"]`, `["build-essential", "cmake", "no-such-package"]`, 1)
	})
	m := newMachine(t, f)
	m.PutPackage("cmake", true)

	spec := resolve(t, f.request(recipe.BuilderHost))

	_, err := m.builder.Build(t.Context(), spec)
	require.ErrorContains(t, err, "could not install the build's packages")

	// Nothing ran, and what was there is as it was.
	assert.Empty(t, m.IsolatedRuns())
	assert.Equal(t, "auto", m.auto(t, "cmake"))
	assert.Equal(t, "missing", m.auto(t, "build-essential"))
	assert.False(t, m.exists(testWork+"/packages"))
}

// asked is a machine that records the packages it was asked about, and
// fails where it is told to.
type asked struct {
	*host.Fake
	names        []string
	endIsolated  error
	endContainer error
}

func (a *asked) Packages(ctx context.Context, names []string) ([]host.Package, error) {
	a.names = append(a.names, names...)

	return a.Fake.Packages(ctx, names)
}

func (a *asked) EndIsolated(ctx context.Context, unit string) error {
	if a.endIsolated != nil {
		return a.endIsolated
	}

	return a.Fake.EndIsolated(ctx, unit)
}

func (a *asked) EndContainer(ctx context.Context, name string) error {
	if a.endContainer != nil {
		return a.endContainer
	}

	return a.Fake.EndContainer(ctx, name)
}

// on has the builder reach the machine through a.
func (m *testMachine) on(a *asked) {
	a.Fake = m.Fake
	m.builder = NewBuilder(a, m.builder.store, testWork, testLogs)
	m.builder.Jobs = 4
}

// A brrito that was killed during a build left the tree, the list of
// packages it installed, and a log. The next build hands the packages back
// and starts from nothing.
func TestBuilder_Build_Leftover(t *testing.T) {
	f := newFixture(t, nil)

	t.Run("killed_during_the_build", func(t *testing.T) {
		m := newMachine(t, f)
		spec := resolve(t, f.request(recipe.BuilderHost))

		require.NoError(t, m.MkdirAll(testTree+"/src/demo/build", 0o755))
		require.NoError(t, m.WriteFile(testTree+"/src/demo/build/main.o", []byte("stale"), 0o644))
		require.NoError(t, m.MkdirAll(testWork+"/patches/user/demo", 0o755))
		require.NoError(t, m.WriteFile(testWork+"/patches/user/demo/old.patch", []byte(testPatch), 0o644))
		require.NoError(t, m.MkdirAll(path.Dir(m.builder.LogPath(spec)), 0o755))
		require.NoError(t, m.WriteFile(m.builder.LogPath(spec), []byte("the build before\n"), 0o644))

		// ninja-build was installed by that build, libfoo-dev has been
		// removed since, and a line that names no package is passed over.
		m.PutPackage("ninja-build", false)
		m.PutPackage("build-essential", false)
		require.NoError(t, m.WriteFile(testWork+"/packages", []byte("installed\nninja-build\nlibfoo-dev\n--purge\n\n"), 0o644))

		a := &asked{}
		m.on(a)

		var stale bool

		m.OnIsolated(func(ctx context.Context, command []string) (string, int) {
			stale = m.exists(testTree + "/src/demo/build/main.o")

			return m.script(t, "compiled\n", 0)(ctx, command)
		})

		res, err := m.builder.Build(t.Context(), spec)
		require.NoError(t, err)

		assert.False(t, stale)
		assert.Equal(t, "auto", m.auto(t, "ninja-build"))
		assert.Equal(t, "missing", m.auto(t, "libfoo-dev"))
		// build-essential was by then installed by hand, as far as this
		// build could tell, and stays so.
		assert.Equal(t, "manual", m.auto(t, "build-essential"))

		// A line of the list that is no package's name reaches no command.
		assert.Contains(t, a.names, "ninja-build")
		assert.NotContains(t, a.names, "--purge")
		assert.NotContains(t, a.names, "")
		assert.NotContains(t, a.names, "installed")

		log, err := m.ReadFile(res.Log)
		require.NoError(t, err)
		assert.NotContains(t, string(log), "the build before")
		assert.Len(t, m.patches, 2)
	})

	// Killed before apt was done, brrito cannot tell what apt installed.
	// The admin may have installed one of the packages by hand since, and
	// that one is theirs.
	t.Run("killed_during_apt", func(t *testing.T) {
		// The second list has a first line that says nothing of apt.
		for _, list := range []string{"installing\nninja-build\ncmake\n", "half a li\nninja-build\ncmake\n"} {
			m := newMachine(t, f)
			spec := resolve(t, f.request(recipe.BuilderHost))

			m.PutPackage("ninja-build", false)
			require.NoError(t, m.MkdirAll(testWork, 0o755))
			require.NoError(t, m.WriteFile(testWork+"/packages", []byte(list), 0o644))

			res, err := m.builder.Build(t.Context(), spec)
			require.NoError(t, err)

			assert.Equal(t, "manual", m.auto(t, "ninja-build"))
			assert.False(t, m.exists(testWork+"/packages"))

			log, err := m.ReadFile(res.Log)
			require.NoError(t, err)
			assert.Contains(t, string(log), "they are left as they are: ")
			assert.Contains(t, string(log), "cmake\nmark the ones nothing else needs")
		}
	})

	// The list says so once apt is done, and a brrito killed after that
	// leaves one the next build acts on.
	t.Run("list_after_apt", func(t *testing.T) {
		m := newMachine(t, f)

		var list []byte

		m.OnIsolated(func(ctx context.Context, command []string) (string, int) {
			list, _ = m.ReadFile(testWork + "/packages")

			return m.script(t, "compiled\n", 0)(ctx, command)
		})

		_, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderHost)))
		require.NoError(t, err)
		assert.Equal(t, "installed\nbuild-essential\ncmake\nqt6-base-dev\n", string(list))
	})

	t.Run("unit_cannot_be_stopped", func(t *testing.T) {
		m := newMachine(t, f)
		spec := resolve(t, f.request(recipe.BuilderHost))

		require.NoError(t, m.MkdirAll(path.Dir(m.builder.LogPath(spec)), 0o755))
		require.NoError(t, m.WriteFile(m.builder.LogPath(spec), []byte("the build before\n"), 0o644))

		m.on(&asked{endIsolated: errors.New("systemd is not answering")})

		res, err := m.builder.Build(t.Context(), spec)
		require.ErrorContains(t, err, "could not build demo 1.1.0: could not stop the build before: systemd is not answering")

		// The error names no log, since this build has none: the one of
		// the build before is gone.
		assert.NotContains(t, err.Error(), "the log is")
		assert.Equal(t, Result{ID: spec.ID()}, res)
		assert.False(t, m.exists(m.builder.LogPath(spec)))
	})
}

// A build on the host needs no Podman, and one that is not there or is
// broken does not stop it. A container build needs it to work.
func TestBuilder_Build_Podman(t *testing.T) {
	f := newFixture(t, nil)
	broken := errors.New("podman rm: exit status 125")

	t.Run("host_without_podman", func(t *testing.T) {
		m := newMachine(t, f)
		m.RemovePackage("podman")

		res, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderHost)))
		require.NoError(t, err)
		assert.True(t, res.Built)

		log, err := m.ReadFile(res.Log)
		require.NoError(t, err)
		assert.NotContains(t, string(log), "podman")
	})

	t.Run("host_with_broken_podman", func(t *testing.T) {
		m := newMachine(t, f)
		m.on(&asked{endContainer: broken})

		res, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderHost)))
		require.NoError(t, err)
		assert.True(t, res.Built)

		log, err := m.ReadFile(res.Log)
		require.NoError(t, err)
		assert.Contains(t, string(log), "podman could not be asked for a container the build before may have left: podman rm: exit status 125\n")
	})

	t.Run("container_with_broken_podman", func(t *testing.T) {
		m := newMachine(t, f)
		m.on(&asked{endContainer: broken})

		_, err := m.builder.Build(t.Context(), resolve(t, f.request(recipe.BuilderContainer)))
		require.ErrorContains(t, err, "could not stop the build before: podman rm: exit status 125")
		assert.Empty(t, m.ContainerRuns())
	})

	t.Run("host_canceled", func(t *testing.T) {
		m := newMachine(t, f)
		m.on(&asked{endContainer: context.Canceled})

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := m.builder.Build(ctx, resolve(t, f.request(recipe.BuilderHost)))
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, m.IsolatedRuns())
	})
}

func TestBuilder_Build_Canceled(t *testing.T) {
	f := newFixture(t, nil)

	t.Run("before", func(t *testing.T) {
		m := newMachine(t, f)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := m.builder.Build(ctx, resolve(t, f.request(recipe.BuilderHost)))
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, m.IsolatedRuns())
	})

	t.Run("during", func(t *testing.T) {
		m := newMachine(t, f)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		m.OnIsolated(func(ctx context.Context, _ []string) (string, int) {
			cancel()
			<-ctx.Done()

			return "", -15
		})

		spec := resolve(t, f.request(recipe.BuilderHost))

		_, err := m.builder.Build(ctx, spec)
		require.ErrorIs(t, err, context.Canceled)

		// The packages still go back to apt, and the tree still goes.
		assert.Equal(t, "auto", m.auto(t, "build-essential"))
		assert.False(t, m.exists(testWork+"/packages"))
		assert.False(t, m.exists(testTree))
		assert.False(t, m.exists(testStore+"/demo/"+spec.ID()))
	})
}

func TestLoadPatches(t *testing.T) {
	const dir = "/etc/brrito/patches/demo"

	write := func(t *testing.T, f *host.Fake, name, content string) {
		t.Helper()

		require.NoError(t, f.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		require.NoError(t, f.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}

	t.Run("none", func(t *testing.T) {
		patches, err := LoadPatches(host.NewFake(), dir, "demo")
		require.NoError(t, err)
		assert.Empty(t, patches)
	})

	t.Run("loaded", func(t *testing.T) {
		f := host.NewFake()
		write(t, f, "lib/020-b.patch", "b")
		write(t, f, "lib/010-a.patch", "a")
		write(t, f, "demo/010-version.patch", "v")
		// Straight in the directory, for the source named after the recipe.
		write(t, f, "005-top.patch", "top")
		// A git checkout of the patches, and an editor's file.
		write(t, f, ".git/config", "x")
		write(t, f, "lib/.010-a.patch.swp", "x")
		// A patch shared with another instance through a link.
		write(t, f, "shared/s.patch", "shared")
		require.NoError(t, f.Symlink("../shared/s.patch", dir+"/demo/020-shared.patch"))
		require.NoError(t, f.RemoveAll(dir+"/shared"))
		require.NoError(t, f.MkdirAll("/etc/brrito/patches/shared", 0o755))
		require.NoError(t, f.WriteFile("/etc/brrito/patches/shared/s.patch", []byte("shared"), 0o644))
		require.NoError(t, f.Remove(dir+"/demo/020-shared.patch"))
		require.NoError(t, f.Symlink("/etc/brrito/patches/shared/s.patch", dir+"/demo/020-shared.patch"))

		patches, err := LoadPatches(f, dir, "demo")
		require.NoError(t, err)
		assert.Equal(t, []Patch{
			{Source: "demo", Name: "005-top.patch", Content: "top"},
			{Source: "demo", Name: "010-version.patch", Content: "v"},
			{Source: "demo", Name: "020-shared.patch", Content: "shared"},
			{Source: "lib", Name: "010-a.patch", Content: "a"},
			{Source: "lib", Name: "020-b.patch", Content: "b"},
		}, patches)
	})

	refused := []struct {
		name  string
		setup func(t *testing.T, f *host.Fake)
		want  string
	}{
		{"not_a_patch", func(t *testing.T, f *host.Fake) {
			t.Helper()
			write(t, f, "demo/010-a.patch.orig", "x")
		}, dir + "/demo/010-a.patch.orig is not a .patch file"},
		{"note_at_top", func(t *testing.T, f *host.Fake) {
			t.Helper()
			write(t, f, "README", "x")
		}, dir + "/README is not a .patch file"},
		{"directory_in_source", func(t *testing.T, f *host.Fake) {
			t.Helper()
			write(t, f, "demo/old/a.patch", "x")
		}, dir + "/demo/old is not a patch"},
		{"too_large", func(t *testing.T, f *host.Fake) {
			t.Helper()
			write(t, f, "demo/big.patch", strings.Repeat("x", patchMaxSize+1))
		}, "is larger than 8 MiB"},
		{"dangling_link", func(t *testing.T, f *host.Fake) {
			t.Helper()
			require.NoError(t, f.MkdirAll(dir+"/demo", 0o755))
			require.NoError(t, f.Symlink("/nowhere.patch", dir+"/demo/a.patch"))
		}, "could not read patches"},
	}

	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			tt.setup(t, f)

			_, err := LoadPatches(f, dir, "demo")
			require.ErrorContains(t, err, tt.want)
		})
	}

	// What it loads is held to a patch's rules by Resolve, such as a
	// directory that names no source.
	t.Run("resolve_checks", func(t *testing.T) {
		f := host.NewFake()
		write(t, f, "Demo/a.patch", testPatch)

		patches, err := LoadPatches(f, dir, "demo")
		require.NoError(t, err)

		fix := newFixture(t, nil)
		req := fix.request(recipe.BuilderHost)
		req.Patches = patches

		_, err = Resolve(req)
		require.ErrorContains(t, err, "patch a.patch is for 'Demo', which is not the name of a source")
	})
}
