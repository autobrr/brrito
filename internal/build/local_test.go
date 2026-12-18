package build

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// envIsolated runs the host builder on this machine, as root: it makes
	// a transient unit, and installs and hands back an apt package. It is
	// the variable the host's suite of RunIsolated goes by.
	envIsolated = "BRRITO_TEST_SYSTEMD"
	// envPodman runs the container builder on this machine, as root: it
	// pulls an image and runs containers. It is the variable the host's
	// Podman suite goes by.
	envPodman = "BRRITO_TEST_PODMAN"

	// localImage is Alpine 3.23 by the digest of its index, from a registry
	// that does not limit pulls.
	localImage = "public.ecr.aws/docker/library/alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2"

	localSource = "int main(void) {\n    return 0;\n}\n"
)

// noApt is the machine without its packages, for a test that runs as any
// user on a machine that may have no apt.
type noApt struct {
	*host.Local
}

func (noApt) Packages(_ context.Context, names []string) ([]host.Package, error) {
	packages := make([]host.Package, 0, len(names))
	for _, name := range names {
		packages = append(packages, host.Package{Name: name, Installed: true})
	}

	return packages, nil
}

// serve offers a tarball of the demo source over https and returns the
// source the lock would pin, and the client that trusts the server.
func serve(t *testing.T, files map[string]string) (recipe.BuildSource, *http.Client) {
	t.Helper()

	data := tarball(t, "demo-1.1.0", files)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)

	return recipe.BuildSource{Name: "demo", URL: server.URL + "/demo-1.1.0.tar.gz", SHA256: sum(string(data))}, server.Client()
}

// TestLocal_Patch holds the patch command to what the build promises of
// it, with GNU patch on real files: a hunk may move and never applies to
// context that changed, and every failure stops the build.
func TestLocal_Patch(t *testing.T) {
	if _, err := exec.LookPath(patchProgram); err != nil {
		t.Skip("patch is not installed")
	}

	const (
		moved   = "// a comment\n// that moved the code down\n\n" + localSource
		changed = "int main(void) {\n    // changed since\n    return 0;\n}\n"
	)

	tests := []struct {
		name   string
		source string
		patch  string
		want   string
		hunks  string
		// older is what a patch before 2.8 says instead.
		older string
	}{
		{name: "applies", source: localSource, patch: testPatch, want: "int main(void) {\n    return 1;\n}\n"},
		{name: "moved", source: moved, patch: testPatch, want: strings.Replace(moved, "return 0", "return 1", 1)},
		{name: "mail", source: localSource, patch: "From 1234 Mon Sep 17 00:00:00 2001\nSubject: [PATCH] return 1\n\n---\n main.c | 2 +-\n\n" + testPatch + "-- \n2.50\n", want: "int main(void) {\n    return 1;\n}\n"},
		{name: "new_file", source: localSource, patch: "--- /dev/null\n+++ b/new.c\n@@ -0,0 +1 @@\n+int new;\n", want: localSource},
		// With the fuzz patch has by default, this one applies.
		{name: "context_changed", source: changed, patch: testPatch, hunks: "Hunk #1 FAILED at 1"},
		{name: "applied_already", source: "int main(void) {\n    return 1;\n}\n", patch: testPatch, hunks: "Reversed (or previously applied) patch detected"},
		{name: "no_such_file", source: localSource, patch: strings.ReplaceAll(testPatch, "main.c", "other.c"), hunks: "can't find file to patch"},
		// Both of the patch's names lead to a file above the source. patch
		// 2.8 says so, and 2.7.6 finds no file of the name it cut down.
		{name: "leads_out", source: localSource, patch: strings.NewReplacer("a/main.c", "a/../../../../main.c", "b/main.c", "b/../../../../main.c").Replace(testPatch), hunks: "Ignoring potentially dangerous file name", older: "can't find file to patch"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, client := serve(t, map[string]string{"main.c": tt.source})
			root := t.TempDir()
			local := host.NewLocal()

			// A file the patch that leads out would reach.
			require.NoError(t, os.WriteFile(filepath.Join(root, "main.c"), []byte(localSource), 0o600))

			b := NewBuilder(noApt{local}, store.NewStore(local, client, filepath.Join(root, "store"), filepath.Join(root, "cache")), filepath.Join(root, "work"), filepath.Join(root, "logs"))

			spec := &Spec{
				App: "demo", Version: "1.1.0", Arch: "amd64", Builder: recipe.BuilderHost, Release: "debian-13",
				Sources: []recipe.BuildSource{src},
				Bins:    []string{"bin/demo"},
				Patches: []Patch{{Source: "demo", Name: "mine.patch", Content: tt.patch}},
				script:  "#!/bin/sh\n",
			}

			r := &run{b: b, spec: spec, logFile: b.LogPath(spec)}
			err := r.prepare(t.Context())

			dir := filepath.Join(root, "work", "tree", "src", "demo")

			outside, readErr := os.ReadFile(filepath.Join(root, "main.c"))
			require.NoError(t, readErr)
			assert.Equal(t, localSource, string(outside))

			if tt.hunks != "" {
				patchErr, ok := errors.AsType[*PatchError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, "mine.patch", patchErr.Patch)
				assert.Equal(t, "demo", patchErr.Source)
				assert.True(t, patchErr.User)
				hunks := strings.Join(patchErr.Hunks, "\n")
				if tt.older == "" || !strings.Contains(hunks, tt.older) {
					assert.Contains(t, hunks, tt.hunks)
				}

				return
			}

			require.NoError(t, err)

			got, err := os.ReadFile(filepath.Join(dir, "main.c"))
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))

			// A hunk that moved leaves no copy of the file from before.
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)

			for _, entry := range entries {
				assert.NotContains(t, entry.Name(), ".orig")
				assert.NotContains(t, entry.Name(), ".rej")
			}
		})
	}
}

// localScript is a build's script that needs no compiler: it checks what
// the builder promises it, and installs a program that says what it was
// built from.
const localScript = `#!/bin/sh
set -x
echo "building as $(id -u) on $BRRITO_BUILDER"
# No network but loopback.
[ "$(grep -c : /proc/net/dev)" = 1 ]
grep -q 'lo:' /proc/net/dev
# The builder's package is there.
command -v "$NEED"
touch "$HOME/home" "$TMPDIR/tmp"
[ "$BRRITO_JOBS" -ge 1 ]
[ "$BRRITO_ARCH" = amd64 ]
mkdir -p "$BRRITO_OUT/bin" "$BRRITO_OUT/share"
cp "$BRRITO_SRC_DEMO/main.c" "$BRRITO_OUT/share/main.c"
ln -s ../share/main.c "$BRRITO_OUT/bin/source"
printf '#!/bin/sh\necho "demo %s %s"\n' "$BRRITO_VERSION" "$BRRITO_VARIANT_TLS" > "$BRRITO_OUT/bin/demo"
# Root in a container can set an id. The unit's user is refused, and leaves
# the program for everyone to write.
chmod 4777 "$BRRITO_OUT/bin/demo" || chmod 0777 "$BRRITO_OUT/bin/demo"
`

func localSpec(src recipe.BuildSource, builder string) *Spec {
	spec := &Spec{
		App: "demo", Version: "1.1.0", Arch: "amd64", Builder: builder,
		Variants:      map[string]string{"tls": "openssl"},
		Sources:       []recipe.BuildSource{src},
		Bins:          []string{"bin/demo"},
		RecipePatches: []Patch{{Source: "demo", Name: "010-fix.patch", Content: testPatch}},
	}

	if builder == recipe.BuilderHost {
		spec.Release = "debian-13"
		spec.Packages = []string{"tree"}
		spec.script = strings.Replace(localScript, `"$NEED"`, "tree", 1)
	} else {
		spec.Image = localImage
		spec.Packages = []string{"make"}
		spec.script = strings.Replace(localScript, `"$NEED"`, "make", 1)
	}

	return spec
}

// localBuilder builds below /var/cache, which the host builder's unit sees
// and its user can pass through, as it can on a real machine.
func localBuilder(t *testing.T, client *http.Client) (*Builder, *host.Local) {
	t.Helper()

	root, err := os.MkdirTemp("/var/cache", "brrito-build-test-")
	require.NoError(t, err)

	t.Cleanup(func() { _ = os.RemoveAll(root) })

	// The unit's user has to pass through.
	require.NoError(t, os.Chmod(root, 0o755))

	local := host.NewLocal()
	artifacts := store.NewStore(local, client, filepath.Join(root, "store"), filepath.Join(root, "cache"))

	return NewBuilder(local, artifacts, filepath.Join(root, "cache", "build"), filepath.Join(root, "builds")), local
}

func checkLocalBuild(t *testing.T, local *host.Local, b *Builder, res Result) {
	t.Helper()

	assert.True(t, res.Built)

	// The program runs from the store, built from the patched source.
	out, err := local.Run(t.Context(), host.Command{Name: filepath.Join(res.Dir, "bin", "demo")})
	require.NoError(t, err)
	assert.Equal(t, "demo 1.1.0 openssl\n", out.Stdout)

	source, err := os.ReadFile(filepath.Join(res.Dir, "files", "bin", "source"))
	require.NoError(t, err)
	assert.Equal(t, "int main(void) {\n    return 1;\n}\n", string(source))

	// Root's, with nothing of the mode the script gave it but that it runs.
	info, err := local.Lstat(filepath.Join(res.Dir, "files", "bin", "demo"))
	require.NoError(t, err)
	assert.Zero(t, info.UID)
	assert.Equal(t, os.FileMode(0o755), info.Mode)

	program, err := os.ReadFile(filepath.Join(res.Dir, "files", "bin", "demo"))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"bin/demo": sum(string(program))}, res.Outputs)

	_, err = os.Stat(filepath.Join(b.workDir, treeDir))
	require.ErrorIs(t, err, os.ErrNotExist)

	log, err := os.ReadFile(res.Log)
	require.NoError(t, err)
	t.Logf("log:\n%s", log)
	assert.Contains(t, string(log), "patch build/patches/demo/010-fix.patch of source demo:\npatching file main.c\n")
}

func TestLocal_Build_Host(t *testing.T) {
	if os.Getenv(envIsolated) != "1" {
		t.Skipf("set %s=1 to build in a transient unit on this machine, as root", envIsolated)
	}

	src, client := serve(t, map[string]string{"main.c": localSource})
	b, local := localBuilder(t, client)
	spec := localSpec(src, recipe.BuilderHost)

	before, err := local.Packages(t.Context(), spec.Packages)
	require.NoError(t, err)

	res, err := b.Build(t.Context(), spec)
	if err != nil {
		log, _ := os.ReadFile(b.LogPath(spec))
		t.Logf("log:\n%s", log)
	}

	require.NoError(t, err)

	checkLocalBuild(t, local, b, res)

	log, err := os.ReadFile(res.Log)
	require.NoError(t, err)
	assert.Contains(t, string(log), "builder: host debian-13\n")
	// A user of its own, and never root.
	assert.NotContains(t, string(log), "building as 0 on host")
	assert.Contains(t, string(log), " on host\n")

	// The package is there for apt to take, unless someone had installed
	// it by hand.
	after, err := local.Packages(t.Context(), spec.Packages)
	require.NoError(t, err)
	assert.True(t, after[0].Installed)
	assert.Equal(t, !before[0].Installed || before[0].Auto, after[0].Auto)

	// A script that fails leaves nothing in the store, and the log says
	// why.
	failing := localSpec(src, recipe.BuilderHost)
	failing.script = "#!/bin/sh\necho 'main.c:2: error' >&2\nfalse\necho not reached\n"

	_, err = b.Build(t.Context(), failing)

	exitErr, ok := errors.AsType[*host.ExitError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, 1, exitErr.Result.ExitCode)

	log, err = os.ReadFile(b.LogPath(failing))
	require.NoError(t, err)
	assert.Contains(t, string(log), "main.c:2: error\n")
	assert.NotContains(t, string(log), "not reached")

	has, err := b.store.HasBuild(failing.stored())
	require.NoError(t, err)
	assert.False(t, has)

	_, err = os.Stat(filepath.Join(b.workDir, treeDir))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestLocal_Build_Container(t *testing.T) {
	if os.Getenv(envPodman) != "1" {
		t.Skipf("set %s=1 to pull an image and build in a container on this machine, as root", envPodman)
	}

	src, client := serve(t, map[string]string{"main.c": localSource})
	b, local := localBuilder(t, client)
	spec := localSpec(src, recipe.BuilderContainer)

	res, err := b.Build(t.Context(), spec)
	if err != nil {
		log, _ := os.ReadFile(b.LogPath(spec))
		t.Logf("log:\n%s", log)
	}

	require.NoError(t, err)

	checkLocalBuild(t, local, b, res)

	log, err := os.ReadFile(res.Log)
	require.NoError(t, err)
	assert.Contains(t, string(log), "builder: container "+localImage+"\n")
	assert.Contains(t, string(log), "building as 0 on container\n")
	// What the setup fetched is what the build installed, with no network.
	assert.Contains(t, string(log), "Installing make")

	// A package the image's branch does not have fails the setup, before
	// the script.
	missing := localSpec(src, recipe.BuilderContainer)
	missing.Packages = []string{"no-such-package-of-brrito"}
	missing.script += "echo reached\n"

	_, err = b.Build(t.Context(), missing)
	require.ErrorContains(t, err, "could not fetch the builder's packages")

	log, err = os.ReadFile(b.LogPath(missing))
	require.NoError(t, err)
	assert.Contains(t, string(log), "no-such-package-of-brrito (no such package)")
	assert.NotContains(t, string(log), "reached")
}
