package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testExportDir = "/srv/out"

var testBrrito = ManifestBrrito{Version: "1.2.3", Commit: "0123456789abcdef0123456789abcdef01234567"}

func hashOf(content string) string {
	sum := sha256.Sum256([]byte(content))

	return hex.EncodeToString(sum[:])
}

func (m *forge) read(t *testing.T, name string) string {
	t.Helper()

	data, err := m.f.ReadFile(name)
	require.NoError(t, err)

	return string(data)
}

// sourceSum is the sha256 the lock pins for a source of forge.
func (m *forge) sourceSum(name, version string) string {
	return hashOf(string(m.tarballs["https://example.com/"+name+"-"+version+".tar.gz"]))
}

// A build with no instance runs in a container on whatever Podman the
// machine has, and leaves three files and nothing of an instance.
func TestExport(t *testing.T) {
	m := newForge(t, debian13)

	// The admin's Podman: no instance of brrito's provides it.
	m.f.PutPackage("podman", false)

	export, err := m.e.Export(t.Context(), ExportRequest{Recipe: "forge", Output: testExportDir, Brrito: testBrrito})
	require.NoError(t, err)

	const name = testExportDir + "/forge-1.1.0-tls-openssl-amd64"

	assert.Equal(t, name+".tar.gz", export.Archive)
	assert.Equal(t, name+".tar.gz.sha256", export.Checksum)
	assert.Equal(t, name+".manifest.json", export.ManifestFile)
	assert.True(t, export.Built)

	names, err := m.f.ReadDir(testExportDir)
	require.NoError(t, err)
	assert.Equal(t, []string{path.Base(export.ManifestFile), path.Base(export.Archive), path.Base(export.Checksum)}, names)

	id := export.Manifest.Build.ID

	assert.Equal(t, []string{"build " + id + " container", "built " + id + " container"}, *m.events)
	assert.Equal(t, 1, m.compiles)
	assert.Equal(t, testStateDir+"/builds/forge/"+id+".log", export.Log)
	assert.Contains(t, m.read(t, export.Log), "compiled\n")

	// The checksum is the file's, in the line sha256sum reads.
	archive := m.read(t, export.Archive)
	assert.Equal(t, hashOf(archive)+"  forge-1.1.0-tls-openssl-amd64.tar.gz\n", m.read(t, export.Checksum))

	const program = "forge 1.1.0 container\n"

	assert.JSONEq(t, `{
  "schema": 1,
  "recipe": "forge",
  "version": "1.1.0",
  "variants": {"tls": "openssl"},
  "arch": "amd64",
  "file": "forge-1.1.0-tls-openssl-amd64.tar.gz",
  "sha256": "`+hashOf(archive)+`",
  "size": `+strconv.Itoa(len(archive))+`,
  "format": "tar.gz",
  "bins": ["bin/forge"],
  "build": {
    "id": "`+id+`",
    "hash": "`+export.Manifest.Build.Hash+`",
    "definition": "`+export.Manifest.Build.Definition+`",
    "builder": "container",
    "image": "`+forgeImage+`",
    "sources": [
      {"name": "forge", "url": "https://example.com/forge-1.1.0.tar.gz", "sha256": "`+m.sourceSum("forge", "1.1.0")+`"},
      {"name": "qt", "url": "https://example.com/qt-6.10.tar.gz", "sha256": "`+m.sourceSum("qt", "6.10")+`"}
    ],
    "outputs": {"bin/forge": "`+hashOf(program)+`"}
  },
  "brrito": {"version": "1.2.3", "commit": "0123456789abcdef0123456789abcdef01234567"}
}`, m.read(t, export.ManifestFile))

	assert.True(t, strings.HasPrefix(export.Manifest.Build.Hash, strings.TrimPrefix(id, "1.1.0-")))
	assert.Len(t, export.Manifest.Build.Hash, 64)
	assert.Len(t, export.Manifest.Build.Definition, 64)

	// No instance, and nothing of one.
	keys, err := m.repo.List()
	require.NoError(t, err)
	assert.Empty(t, keys)

	// The archive is a download a prebuilt source takes: the same program
	// at the path the build's bins name.
	downloads := store.NewStore(m.f, &forge{tarballs: map[string][]byte{"https://example.com/forge.tar.gz": []byte(archive)}}, "/opt/other/store", "/var/lib/other/cache")

	dir, err := downloads.Add(t.Context(), store.Artifact{
		App: "forge", Version: "1.1.0", URL: "https://example.com/forge.tar.gz", SHA256: export.Manifest.SHA256,
		Format: store.Format(export.Manifest.Format), Bins: export.Manifest.Bins,
	})
	require.NoError(t, err)
	assert.Equal(t, program, m.read(t, dir+"/bin/forge"))

	// A second build of the same takes the store's, and writes the same
	// bytes over the files.
	manifest := m.read(t, export.ManifestFile)

	again, err := m.e.Export(t.Context(), ExportRequest{Recipe: "forge", Version: "1.1.0", Set: map[string]string{"tls": "openssl", "builder": "container"}, Arch: "amd64", Output: testExportDir, Brrito: testBrrito})
	require.NoError(t, err)
	assert.False(t, again.Built)
	assert.Empty(t, again.Log)
	assert.Equal(t, 1, m.compiles)
	assert.Len(t, *m.events, 2)
	assert.Equal(t, archive, m.read(t, export.Archive))
	assert.Equal(t, manifest, m.read(t, export.ManifestFile))

	names, err = m.f.ReadDir(testExportDir)
	require.NoError(t, err)
	assert.Len(t, names, 3)

	// An instance of the same inputs installs from it without a compile.
	_, err = m.e.Install(t.Context(), Request{Recipe: "podman"})
	require.NoError(t, err)

	_, err = m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	assert.Equal(t, 1, m.compiles)
	assert.Equal(t, id, path.Base(m.built(t, forgeKey).Dir))
}

// A host build is the release's, which its files say, and takes the patches
// of a directory the request names.
func TestExport_Host(t *testing.T) {
	m := newForge(t, debian13)

	const patches = "/root/patches"

	m.writePatch(t, patches+"/010-mine.patch", forgeDiff)

	export, err := m.e.Export(t.Context(), ExportRequest{
		Recipe:  "forge",
		Version: "1.0.0",
		Set:     map[string]string{"builder": "host", "tls": "wolfssl", "patches": patches},
		Output:  testExportDir,
	})
	require.NoError(t, err)

	assert.Equal(t, testExportDir+"/forge-1.0.0-tls-wolfssl-amd64-debian-13.tar.gz", export.Archive)
	assert.Equal(t, testExportDir+"/forge-1.0.0-tls-wolfssl-amd64-debian-13.manifest.json", export.ManifestFile)

	built := export.Manifest.Build

	assert.Equal(t, "host", built.Builder)
	assert.Equal(t, "debian-13", built.Release)
	assert.Empty(t, built.Image)
	assert.Equal(t, []ManifestSource{{Name: "forge", URL: "https://example.com/forge-1.0.0.tar.gz", SHA256: m.sourceSum("forge", "1.0.0")}}, built.Sources)
	assert.Equal(t, []string{"build/patches/qt/010-qt.patch"}, built.Skipped)
	require.Len(t, built.Patches, 1)
	assert.Equal(t, "forge", built.Patches[0].Source)
	assert.Equal(t, "010-mine.patch", built.Patches[0].Name)
	assert.Equal(t, hashOf(forgeDiff), built.Patches[0].SHA256)

	program := "forge 1.0.0 host 010-mine.patch:" + hashOf(forgeDiff)[:8] + "\n"
	assert.Equal(t, map[string]string{"bin/forge": hashOf(program)}, built.Outputs)

	manifest := m.read(t, export.ManifestFile)
	assert.Contains(t, manifest, `"release": "debian-13"`)
	assert.NotContains(t, manifest, `"image"`)
	assert.NotContains(t, manifest, patches)

	// The compiler goes back to apt. What fetched and patched the sources
	// stays, with no instance to own it.
	assert.Equal(t, map[string]string{"build-essential": "auto", "patch": "manual", "libssl3": "missing"}, m.installed(t, "build-essential", "patch", "libssl3"))

	// An instance on the same build, patches and all, compiles nothing.
	req := forgeRequest
	req.Version = "1.0.0"
	req.Set = map[string]string{"builder": "host", "tls": "wolfssl", "patches": patches}

	_, err = m.e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, 1, m.compiles)
}

// A build that is compiled again after its directory left the store gives
// the instance that runs it the new program's hashes, as an instance's own
// rebuild does.
func TestExport_RebuildOfAnInstancesBuild(t *testing.T) {
	m := newForge(t, debian13)

	_, err := m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)

	before := m.built(t, forgeKey)
	require.NoError(t, m.f.RemoveAll(before.Dir))

	// A compile is not the same twice.
	m.f.OnIsolated(func(context.Context, []string) (string, int) {
		if err := m.f.MkdirAll(forgeTree+"/out/bin", 0o755); err != nil {
			return err.Error(), 1
		}

		if err := m.f.WriteFile(forgeTree+"/out/bin/forge", []byte("forge 1.1.0 host, again\n"), 0o755); err != nil {
			return err.Error(), 1
		}

		return "compiled\n", 0
	})

	export, err := m.e.Export(t.Context(), ExportRequest{Recipe: "forge", Set: map[string]string{"builder": "host"}, Output: testExportDir})
	require.NoError(t, err)
	assert.True(t, export.Built)
	assert.Equal(t, path.Base(before.Dir), export.Manifest.Build.ID)

	after := m.built(t, forgeKey)
	assert.Equal(t, map[string]string{"bin/forge": hashOf("forge 1.1.0 host, again\n")}, after.Build.Outputs)
	assert.Equal(t, after.Build.Outputs, export.Manifest.Build.Outputs)
}

func TestExport_Refused(t *testing.T) {
	tests := []struct {
		name    string
		release string
		podman  bool
		req     ExportRequest
		want    string
	}{
		{name: "unknown_recipe", podman: true, req: ExportRequest{Recipe: "nope"}, want: "could not find recipe: nope"},
		{name: "no_build_source", podman: true, req: ExportRequest{Recipe: "podman"}, want: "recipe podman has no build source, so there is nothing to compile"},
		{
			name: "another_architecture", podman: true, req: ExportRequest{Recipe: "forge", Arch: "arm64"},
			want: "this machine is amd64 and brrito builds for the machine it runs on alone, so it cannot build for 'arm64': run brrito build on a machine of that architecture",
		},
		{
			name: "an_architecture_by_another_name", podman: true, req: ExportRequest{Recipe: "forge", Arch: "x86_64"},
			want: "it cannot build for 'x86_64'",
		},
		{
			name: "input", podman: true, req: ExportRequest{Recipe: "forge", Set: map[string]string{"port": "9091"}},
			want: "'port' is an input of an instance of forge, and a build has no instance: it takes the recipe's variants, builder and patches",
		},
		{name: "unknown_name", podman: true, req: ExportRequest{Recipe: "forge", Set: map[string]string{"libtorrent": "1.2"}}, want: "recipe forge has no variant 'libtorrent'"},
		{name: "variant_value", podman: true, req: ExportRequest{Recipe: "forge", Set: map[string]string{"tls": "gnutls"}}, want: "variant 'tls' is 'gnutls' and has to be one of openssl, wolfssl"},
		{name: "builder_value", podman: true, req: ExportRequest{Recipe: "forge", Set: map[string]string{"builder": "docker"}}, want: "builder is 'docker' and has to be container or host"},
		{name: "version", podman: true, req: ExportRequest{Recipe: "forge", Version: "9.9.9"}, want: "could not build forge: the lock of forge has no version 9.9.9, and a build needs the sources the lock pins"},
		{name: "version_line", podman: true, req: ExportRequest{Recipe: "forge", Version: "1.1"}, want: "the lock of forge has no version 1.1"},
		{name: "no_output", podman: true, req: ExportRequest{Recipe: "forge", Output: "-"}, want: "a build needs a directory to write its files to"},
		{name: "relative_output", podman: true, req: ExportRequest{Recipe: "forge", Output: "out"}, want: "the output directory 'out' has to be the absolute path of a directory"},
		{name: "output_is_a_file", podman: true, req: ExportRequest{Recipe: "forge", Output: "/etc/os-release"}, want: "the output directory '/etc/os-release' is not a directory"},
		{name: "relative_patches", podman: true, req: ExportRequest{Recipe: "forge", Set: map[string]string{"patches": "patches"}}, want: "patches 'patches' has to be the absolute path of a directory"},
		{name: "no_patches", podman: true, req: ExportRequest{Recipe: "forge", Set: map[string]string{"patches": "/root/none"}}, want: "patches '/root/none' is not there"},
		{name: "patches_is_a_file", podman: true, req: ExportRequest{Recipe: "forge", Set: map[string]string{"patches": "/etc/os-release"}}, want: "patches '/etc/os-release' is not a directory"},
		{
			name: "host_on_a_release_it_leaves_out", release: "ID=debian\nVERSION_ID=\"12\"\n",
			req:  ExportRequest{Recipe: "forge", Set: map[string]string{"builder": "host"}},
			want: "could not build forge: recipe forge does not build on the host on debian-12: it ships an old compiler",
		},
		{
			name: "host_for_values_it_leaves_out", release: "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
			req:  ExportRequest{Recipe: "forge", Set: map[string]string{"builder": "host", "tls": "wolfssl"}},
			want: "recipe forge does not build on the host on ubuntu-24.04: its wolfSSL is too old",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newForge(t, cmp.Or(tt.release, debian13))

			if tt.podman {
				m.f.PutPackage("podman", false)
			}

			switch tt.req.Output {
			case "":
				tt.req.Output = testExportDir
			case "-":
				tt.req.Output = ""
			}

			_, err := m.e.Export(t.Context(), tt.req)
			require.ErrorContains(t, err, tt.want)
			assert.True(t, errors.IsInvalid(err), "the request is what is wrong")

			// Refused before anything was fetched, compiled or written.
			assert.Zero(t, m.compiles)
			assert.Empty(t, *m.events)

			_, err = m.f.Stat(testStateDir + "/cache/sources")
			require.Error(t, err)

			_, err = m.f.Stat(testExportDir)
			require.Error(t, err)
		})
	}
}

// The container builder needs a Podman, any Podman, and a machine without
// one is told before a source is fetched.
func TestExport_NoPodman(t *testing.T) {
	m := newForge(t, debian13)

	_, err := m.e.Export(t.Context(), ExportRequest{Recipe: "forge", Output: testExportDir})
	require.EqualError(t, err, "could not build forge in a container: install it with brrito install podman or from the release's packages, or build on the host with --set builder=host: could not look for image: "+forgeImage+": podman 4.4 or later is not installed")
	assert.False(t, errors.IsInvalid(err))
	assert.Zero(t, m.compiles)

	_, err = m.f.Stat(testStateDir + "/cache/sources")
	require.Error(t, err)
}

// A recipe that builds on the host alone is not built there without a
// word: its program is one release's.
func TestExport_NoContainerBuilder(t *testing.T) {
	e, f, _ := newEngine(t)
	withBuild(t, e, recipe.SourcePrebuilt, false)

	cache := testStateDir + "/cache"
	e.SetBuilder(build.NewBuilder(f, store.NewStore(f, nil, testStoreDir, cache), cache+"/build", testStateDir+"/builds"), testPatchesDir)

	_, err := e.Export(t.Context(), ExportRequest{Recipe: "demo", Output: testExportDir})
	require.EqualError(t, err, "recipe demo does not build on the container builder, which brrito build takes unless told otherwise: build it with --set builder=host")
	assert.True(t, errors.IsInvalid(err))

	_, err = e.Export(t.Context(), ExportRequest{Recipe: "demo", Set: map[string]string{"builder": "container"}, Output: testExportDir})
	require.EqualError(t, err, "recipe demo does not build on the container builder: it lists host")
}

// A build that fails names its log and writes no file.
func TestExport_Failed(t *testing.T) {
	m := newForge(t, debian13)
	m.f.PutPackage("podman", false)

	m.f.OnContainer(func(_ context.Context, command []string) (string, int) {
		if path.Base(command[len(command)-1]) == "setup.sh" {
			return "fetched\n", 0
		}

		return "make: *** [all] Error 2\n", 2
	})

	_, err := m.e.Export(t.Context(), ExportRequest{Recipe: "forge", Output: testExportDir})
	require.ErrorContains(t, err, "could not build forge 1.1.0, the log is "+testStateDir+"/builds/forge/1.1.0-")
	assert.False(t, errors.IsInvalid(err))

	names, err := m.f.ReadDir(testExportDir)
	require.NoError(t, err)
	assert.Empty(t, names)

	// Only one brrito builds at a time, and the lock is free again.
	unlock, err := m.repo.Lock()
	require.NoError(t, err)
	require.NoError(t, unlock())
}

// A second brrito does not build beside an apply.
func TestExport_Locked(t *testing.T) {
	m := newForge(t, debian13)
	m.f.PutPackage("podman", false)

	unlock, err := m.repo.Lock()
	require.NoError(t, err)

	_, err = m.e.Export(t.Context(), ExportRequest{Recipe: "forge", Output: testExportDir})
	require.ErrorContains(t, err, "could not start build")
	require.NoError(t, unlock())
}
