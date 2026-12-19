package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/acme"
	builder "github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/buildinfo"
	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testBuiltLink  = "/var/lib/brrito/instances/ze0s/built/current"
	testBuiltPatch = engine.DefaultPatchesDir + "/built/010-mine.patch"
	testBuiltTree  = buildDir + "/tree"

	testDiff = `--- a/main.c
+++ b/main.c
@@ -1,3 +1,3 @@
 int main(void) {
-    return 0;
+    return 1;
 }
`
)

// testBuiltRecipe is the demo app with a build beside its download, on the
// host builder alone.
var testBuiltRecipe = strings.NewReplacer(
	`name        = "demo"`, `name        = "built"`,
	"default = 7474", "default = 7495",
	"bins = [\"demo\"]\n", "bins = [\"demo\"]\n\n[source.build]\nscript   = \"build/build.sh\"\nbins     = [\"bin/demo\"]\nbuilders = [\"host\"]\n\n[source.build.host]\npackages = [\"build-essential\"]\n",
).Replace(testRecipe)

// sources serves one source tarball, whatever the URL.
type sources struct {
	tarball []byte
}

func (s *sources) Do(*http.Request) (*http.Response, error) {
	return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(s.tarball))}, nil
}

// newBuildApp returns the commands' app on a Debian 13 machine that can
// build the built recipe on the host. Its compiler writes a program that
// names the patches its source got.
func newBuildApp(t *testing.T) (*app, *host.Fake) {
	t.Helper()

	f := host.NewFake()
	f.AddUser(host.User{Name: "ze0s", UID: 1000, GID: 1000, Home: testHome})
	require.NoError(t, f.MkdirAll(testHome, 0o755))
	require.NoError(t, f.Chown(testHome, 1000, 1000))
	require.NoError(t, f.MkdirAll(testUnitDir, 0o755))
	require.NoError(t, f.MkdirAll("/bin", 0o755))
	require.NoError(t, f.WriteFile("/bin/sh", nil, 0o755))
	require.NoError(t, f.WriteFile("/etc/os-release", []byte("ID=debian\nVERSION_ID=\"13\"\n"), 0o644))
	f.PutPackage("ca-certificates", false)
	f.AddMirrorPackage("patch")
	f.AddMirrorPackage("build-essential")

	f.OnHTTP(func(string) (int, error) { return http.StatusOK, nil })

	// patch notes each patch in the source it is run in.
	f.OnRun(func(cmd host.Command) (host.Result, error) {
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

		applied, _ := f.ReadFile(dir + "/PATCHED")

		return host.Result{Stdout: "patching file main.c\n"}, f.WriteFile(dir+"/PATCHED", append(applied, " "+path.Base(input)...), 0o644)
	})

	f.OnIsolated(func(context.Context, []string) (string, int) {
		patched, _ := f.ReadFile(testBuiltTree + "/src/built/PATCHED")

		if err := f.MkdirAll(testBuiltTree+"/out/bin", 0o755); err != nil {
			return err.Error(), 1
		}

		if err := f.WriteFile(testBuiltTree+"/out/bin/demo", append([]byte("built"), patched...), 0o755); err != nil {
			return err.Error(), 1
		}

		return "compiled\n", 0
	})

	var tarball bytes.Buffer

	zw := gzip.NewWriter(&tarball)
	tw := tar.NewWriter(zw)
	body := []byte("int main(void) {\n    return 0;\n}\n")

	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "built-2.0.0/main.c", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}))

	_, err := tw.Write(body)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, zw.Close())

	sum := sha256.Sum256(tarball.Bytes())

	lock := `
schema = 1

[[version]]
version = "2.0.0"

[[version.build]]

[[version.build.source]]
name   = "built"
url    = "https://example.com/built-2.0.0.tar.gz"
sha256 = "` + hex.EncodeToString(sum[:]) + `"
`

	recipes, err := catalog.NewCatalog(fstest.MapFS{
		"built/recipe.toml":            {Data: []byte(strings.Replace(testBuiltRecipe, `default = "prebuilt"`, `default = "build"`, 1))},
		"built/versions.lock":          {Data: []byte(lock)},
		"built/build/build.sh":         {Data: []byte("#!/bin/sh\nmake install PREFIX=\"$BRRITO_OUT\"\n")},
		"built/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"built/templates/managed.conf": {Data: []byte("port={{inputs.port}}\n")},
	})
	require.NoError(t, err)

	artifacts := store.NewStore(f, &sources{tarball: tarball.Bytes()}, storeDir, cacheDir)

	e := engine.NewEngine(f, recipes, state.NewRepo(f, stateDir), artifacts)
	e.SetHealthInterval(time.Millisecond)
	e.SetCertificates(&acme.Fake{}, "/usr/local/bin/brrito")
	f.ServeDir(proxy.LocalChallengeURL(""), proxy.ChallengeDir)
	e.SetBuilder(builder.NewBuilder(f, artifacts, buildDir, buildLogDir), engine.DefaultPatchesDir)

	return &app{
		engine:   func() (engineService, error) { return e, nil },
		desired:  desired.NewRepo(f, desiredPath, desiredLock),
		machine:  f,
		terminal: func(io.Reader, io.Writer) bool { return false },
	}, f
}

// An install from a build says that it compiles and where the output goes,
// status shows what the instance was built on and with, and a changed patch
// is what doctor reports and an apply builds.
func TestInstall_Build(t *testing.T) {
	a, f := newBuildApp(t)

	require.NoError(t, f.MkdirAll(path.Dir(testBuiltPatch), 0o755))
	require.NoError(t, f.WriteFile(testBuiltPatch, []byte(testDiff), 0o644))

	out := mustRun(t, a, "install", "built", "--owner", "ze0s", "--dry-run")
	assert.Contains(t, out, "create artifact "+testBuiltLink+"\n  build: on the host, 1 patch of your own\n")

	_, err := f.Stat(desiredPath)
	require.Error(t, err)

	out = mustRun(t, a, "install", "built", "--owner", "ze0s")

	target, err := f.Readlink(testBuiltLink)
	require.NoError(t, err)

	id := path.Base(target)

	assert.Equal(t, "build "+id+" on the host builder, which can take a while: its output goes to "+buildLogDir+"/built/"+id+".log", lines(out)[0])
	assert.Contains(t, out, "ze0s/built 2.0.0 is installed\n")
	assert.Equal(t, "built 010-mine.patch", readFile(t, f, testBuiltLink+"/bin/demo"))
	assert.Contains(t, readFile(t, f, buildLogDir+"/built/"+id+".log"), "compiled\n")

	// The entry holds what the user asked for, and the builder was the
	// machine's to pick.
	assert.Equal(t, []desired.Instance{{Recipe: "built", Owner: "ze0s"}}, readDesired(t, f))

	assert.Equal(t, `Instance: ze0s/built
Recipe:   built
Source:   build
Version:  2.0.0
Build:    built on the host, 1 patch of your own
Unit:     brrito-built.service, active, enabled
Health:   healthy at http://127.0.0.1:7495/healthz
Patches:
  built/010-mine.patch
Inputs:
  builder = host
  port = 7495
`, mustRun(t, a, "status", "built"))

	assert.Contains(t, mustRun(t, a, "status", "built", "--output=json"), `"build":{"builder":"host","patches":["built/010-mine.patch"]}`)
	assert.Equal(t, "ze0s/built: ok\n", mustRun(t, a, "doctor"))

	// Another patch beside the first is another build.
	require.NoError(t, f.WriteFile(path.Dir(testBuiltPatch)+"/020-more.patch", []byte(testDiff), 0o644))

	out, err = run(t, a, "doctor")
	require.EqualError(t, err, "found problems with 1 of 1 instances")

	short := sha256.Sum256([]byte(testDiff))
	sum := hex.EncodeToString(short[:])[:8]

	assert.Equal(t, []string{
		"ze0s/built: needs repair",
		"  artifact " + testBuiltLink + " is changed",
		"    patches: built/010-mine.patch " + sum + ", and should be built/010-mine.patch " + sum + ", built/020-more.patch " + sum,
		"    artifact: " + id + ", and should be " + path.Base(builtTarget(t, a)),
	}, lines(out))

	out = mustRun(t, a, "apply")
	assert.Contains(t, out, "build 2.0.0-")
	assert.Equal(t, "built 010-mine.patch 020-more.patch", readFile(t, f, testBuiltLink+"/bin/demo"))
	assert.Equal(t, "ze0s/built: ok\n", mustRun(t, a, "doctor"))

	// A builder the user names goes into the entry.
	mustRun(t, a, "install", "built", "--owner", "ze0s", "--set", "builder=host")
	assert.Equal(t, []desired.Instance{{Recipe: "built", Owner: "ze0s", Set: map[string]string{"builder": "host"}}}, readDesired(t, f))

	_, err = run(t, a, "install", "built", "--owner", "ze0s", "--url", "/root/demo", "--sha256", strings.Repeat("1", 64))
	require.EqualError(t, err, "instance ze0s/built is built from the sources the recipe's lock pins, and takes no url or sha256")
	assert.Equal(t, []desired.Instance{{Recipe: "built", Owner: "ze0s", Set: map[string]string{"builder": "host"}}}, readDesired(t, f))
}

// builtTarget is the store directory a plan of the built instance leads to.
func builtTarget(t *testing.T, a *app) string {
	t.Helper()

	e, err := a.engine()
	require.NoError(t, err)

	plan, err := e.Plan(t.Context(), engine.Request{Recipe: "built", Owner: "ze0s"})
	require.NoError(t, err)

	for _, step := range plan.Steps {
		if step.Kind == "artifact" {
			for _, difference := range step.Differences {
				if difference.Field == "artifact" {
					return difference.Want
				}
			}
		}
	}

	require.Fail(t, "the plan moves no artifact")

	return ""
}

// A build that fails leaves the file as it was, and the machine without the
// instance.
func TestInstall_Build_Failed(t *testing.T) {
	a, f := newBuildApp(t)

	f.OnIsolated(func(context.Context, []string) (string, int) { return "make: *** [all] Error 2\n", 2 })

	_, err := run(t, a, "install", "built", "--owner", "ze0s")
	require.ErrorContains(t, err, "could not build built 2.0.0, the log is "+buildLogDir+"/built/2.0.0-")

	assert.Empty(t, readDesired(t, f))
	assert.Equal(t, "NAME  OWNER  RECIPE  VERSION  STATE\n", mustRun(t, a, "list"))
}

// A build with no instance writes its three files and says where, and
// leaves the machine without an instance or an entry in brrito.toml.
func TestBuild(t *testing.T) {
	a, f := newBuildApp(t)

	const dir = "/srv/out"

	name := dir + "/built-2.0.0-" + runtime.GOARCH + "-debian-13"

	out := mustRun(t, a, "build", "built", "--set", "builder=host", "--out-dir", dir)

	got := lines(out)
	require.Len(t, got, 4)

	id := strings.TrimSuffix(path.Base(strings.Fields(got[0])[len(strings.Fields(got[0]))-1]), ".log")

	assert.Equal(t, []string{
		"build " + id + " on the host builder, which can take a while: its output goes to " + buildLogDir + "/built/" + id + ".log",
		"wrote " + name + ".tar.gz",
		"wrote " + name + ".tar.gz.sha256",
		"wrote " + name + ".manifest.json",
	}, got)

	archive := readFile(t, f, name+".tar.gz")
	sum := sha256.Sum256([]byte(archive))

	assert.Equal(t, hex.EncodeToString(sum[:])+"  "+path.Base(name)+".tar.gz\n", readFile(t, f, name+".tar.gz.sha256"))

	manifest := readFile(t, f, name+".manifest.json")
	assert.Contains(t, manifest, `"sha256": "`+hex.EncodeToString(sum[:])+`"`)
	assert.Contains(t, manifest, `"id": "`+id+`"`)
	assert.Contains(t, manifest, `"version": "`+buildinfo.Version+`"`)
	assert.Regexp(t, `"identity": "[0-9a-f]{64}"`, manifest)

	assert.Equal(t, "NAME  OWNER  RECIPE  VERSION  STATE\n", mustRun(t, a, "list"))

	_, err := f.Stat(desiredPath)
	require.Error(t, err)

	// The store has the build now, and the files come from there.
	out = mustRun(t, a, "build", "built", "--version", "2.0.0", "--arch", runtime.GOARCH, "--set", "builder=host", "--out-dir", dir)
	assert.Equal(t, "build "+id+" is in the store already, and was not compiled again", lines(out)[0])
	assert.Equal(t, archive, readFile(t, f, name+".tar.gz"))

	// A program gets one value for a build from the store, and no line of
	// text beside it. A build from the store has no identity, since it may
	// have been compiled with other packages than the recipe has now.
	assert.JSONEq(t, `{
  "id": "`+id+`",
  "compiled": false,
  "archive": "`+name+`.tar.gz",
  "checksum": "`+name+`.tar.gz.sha256",
  "manifest": "`+name+`.manifest.json",
  "sha256": "`+hex.EncodeToString(sum[:])+`",
  "size": `+strconv.Itoa(len(archive))+`
}`, mustRun(t, a, "build", "built", "--set", "builder=host", "--out-dir", dir, "--output=json"))

	// And an instance of the same inputs installs from it.
	out = mustRun(t, a, "install", "built", "--owner", "ze0s")
	assert.NotContains(t, out, "which can take a while")
	assert.Equal(t, "built", readFile(t, f, testBuiltLink+"/bin/demo"))
}

// A build compiled with --output=json says what it is published by, as its
// manifest does.
func TestBuild_Identity(t *testing.T) {
	a, f := newBuildApp(t)

	const dir = "/srv/out"

	got := lines(mustRun(t, a, "build", "built", "--set", "builder=host", "--out-dir", dir, "--output=json"))
	require.NotEmpty(t, got)

	var result struct {
		Compiled bool   `json:"compiled"`
		Identity string `json:"identity"`
		Manifest string `json:"manifest"`
	}

	require.NoError(t, json.Unmarshal([]byte(got[len(got)-1]), &result))
	assert.True(t, result.Compiled)
	assert.Regexp(t, `^[0-9a-f]{64}$`, result.Identity)
	assert.Contains(t, readFile(t, f, result.Manifest), `"identity": "`+result.Identity+`"`)
}

// A directory given by a relative path is the one under where brrito runs.
func TestBuild_RelativeOutput(t *testing.T) {
	a, f := newBuildApp(t)

	wd, err := os.Getwd()
	require.NoError(t, err)

	out := mustRun(t, a, "build", "built", "--set", "builder=host", "--out-dir", "out/")
	assert.Contains(t, out, "wrote "+wd+"/out/built-2.0.0-"+runtime.GOARCH+"-debian-13.tar.gz\n")

	_, err = f.Stat(wd + "/out/built-2.0.0-" + runtime.GOARCH + "-debian-13.manifest.json")
	require.NoError(t, err)
}

func TestBuild_Refused(t *testing.T) {
	other := "arm64"
	if runtime.GOARCH == other {
		other = "amd64"
	}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no_output", []string{"build", "built"}, "build writes files and needs --out-dir, a directory for them"},
		{"no_recipe", []string{"build", "--out-dir", "/srv/out"}, "accepts 1 arg(s), received 0"},
		{"set_twice", []string{"build", "built", "--set", "builder=host", "--set", "builder=host", "--out-dir", "/srv/out"}, "invalid --set 'builder=host': 'builder' is set twice"},
		{"container_by_default", []string{"build", "built", "--out-dir", "/srv/out"}, "recipe built does not build on the container builder, which brrito build takes unless told otherwise: build it with --set builder=host"},
		{"another_architecture", []string{"build", "built", "--set", "builder=host", "--arch", other, "--out-dir", "/srv/out"}, "so it cannot build for '" + other + "'"},
		{"input", []string{"build", "built", "--set", "builder=host", "--set", "port=7000", "--out-dir", "/srv/out"}, "'port' is an input of an instance of built, and a build has no instance"},
		{"output_is_no_directory", []string{"build", "built", "--set", "builder=host", "--out-dir", "/srv/out", "--output", "/srv/out"}, "unsupported output '/srv/out': must be text or json"},
		{"owner", []string{"build", "built", "--owner", "ze0s", "--out-dir", "/srv/out"}, "unknown flag: --owner"},
		{"version", []string{"build", "built", "--set", "builder=host", "--version", "9.9.9", "--out-dir", "/srv/out"}, "the lock of built has no version 9.9.9"},
		{"output_in_the_store", []string{"build", "built", "--set", "builder=host", "--out-dir", storeDir + "/built/out"}, "--out-dir '" + storeDir + "/built/out' is inside " + storeDir + ", which is brrito's own: name a directory outside it"},
		{"output_is_the_work_directory", []string{"build", "built", "--set", "builder=host", "--out-dir", buildDir + "/tree/out"}, "is inside " + stateDir + ", which is brrito's own"},
		{"output_is_the_state_directory", []string{"build", "built", "--set", "builder=host", "--out-dir", stateDir + "/"}, "is inside " + stateDir + ", which is brrito's own"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, f := newBuildApp(t)

			_, err := run(t, a, tt.args...)
			require.ErrorContains(t, err, tt.want)
			assert.Equal(t, exitInvalid, exitCode(err))

			_, err = f.Stat("/srv/out")
			require.Error(t, err)
		})
	}
}

// A build that fails is a failure of the machine's, with the log named,
// and writes no file.
func TestBuild_Failed(t *testing.T) {
	a, f := newBuildApp(t)

	f.OnIsolated(func(context.Context, []string) (string, int) { return "make: *** [all] Error 2\n", 2 })

	_, err := run(t, a, "build", "built", "--set", "builder=host", "--out-dir", "/srv/out")
	require.ErrorContains(t, err, "could not build built 2.0.0, the log is "+buildLogDir+"/built/2.0.0-")
	assert.Equal(t, exitFailed, exitCode(err))

	names, err := f.ReadDir("/srv/out")
	require.NoError(t, err)
	assert.Empty(t, names)
}

// A run that compiles says so in its JSON result, with the log.
func TestBuild_JSON(t *testing.T) {
	a, f := newBuildApp(t)

	out := mustRun(t, a, "build", "built", "--set", "builder=host", "--out-dir", "/srv/out", "-o", "json")

	// The events of the compile come first, as an install's do, and the
	// result is the last line.
	got3 := lines(out)
	require.Len(t, got3, 3)
	assert.Contains(t, got3[0], `"type":"build"`)
	assert.Contains(t, got3[1], `"type":"built"`)

	var got builtJSON

	require.NoError(t, json.Unmarshal([]byte(got3[2]), &got))
	assert.True(t, got.Compiled)
	assert.Equal(t, buildLogDir+"/built/"+got.ID+".log", got.Log)
	assert.Equal(t, "/srv/out/built-2.0.0-"+runtime.GOARCH+"-debian-13.tar.gz", got.Archive)

	archive := readFile(t, f, got.Archive)
	sum := sha256.Sum256([]byte(archive))

	assert.Equal(t, hex.EncodeToString(sum[:]), got.SHA256)
	assert.Equal(t, int64(len(archive)), got.Size)
}
