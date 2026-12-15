// Package install tests install.sh against releases served from this machine.
//
// The script is told where releases are, which os-release to read and, through
// a uname of the test's own ahead on PATH, which architecture it is on, so the
// tests run on any machine with curl. The e2e suite runs the script on the
// distros themselves.
package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/recipe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	script = "../../install.sh"

	// envDist names a directory of goreleaser's output, for TestSnapshot.
	envDist = "BRRITO_INSTALL_DIST"

	older = "1.1.0"
	newer = "1.2.0"
)

// archives are the architectures a release has, as its archives name them.
var archives = []string{"x86_64", "arm64"}

// shells are the shells the script runs under: sh, which is bash on some
// machines and dash on Debian and Ubuntu, and dash where it is installed.
func shells(t *testing.T) []string {
	t.Helper()

	found := []string{"sh"}
	if _, err := exec.LookPath("dash"); err == nil {
		found = append(found, "dash")
	}

	return found
}

// archive returns a release archive that holds brrito with the given content,
// beside a file the script has to leave alone.
func archive(t *testing.T, binary string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for name, content := range map[string]string{"LICENSE": "license\n", "brrito": binary} {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}))
		_, err := tw.Write([]byte(content))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	return buf.Bytes()
}

// addRelease writes a release under root as GitHub serves one, at
// download/v<version>. Its brrito is a script that prints the version and the
// architecture it was built for, so a test can tell which archive was installed.
func addRelease(t *testing.T, root, version string) {
	t.Helper()

	dir := filepath.Join(root, "download", "v"+version)
	require.NoError(t, os.MkdirAll(dir, 0o755))

	var checksums strings.Builder

	for _, arch := range archives {
		name := fmt.Sprintf("brrito_%s_linux_%s.tar.gz", version, arch)
		data := archive(t, fmt.Sprintf("#!/bin/sh\necho %s %s\n", version, arch))

		require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
		fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256(data), name)
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(checksums.String()), 0o600))
}

// setLatest makes version the one latest/download serves.
func setLatest(t *testing.T, root, version string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Join(root, "latest"), 0o755))
	require.NoError(t, os.CopyFS(filepath.Join(root, "latest", "download"), os.DirFS(filepath.Join(root, "download", "v"+version))))
}

// machine is what one run of the script sees.
type machine struct {
	shell      string
	baseURL    string
	installDir string
	// arch is what uname -m prints, x86_64 when empty.
	arch string
	// release is the ID-VERSION_ID of its os-release, debian-13 when empty.
	release string
	env     []string
	// path replaces PATH when set.
	path string
	// stdin feeds the script to the shell, as a pipe from curl does.
	stdin bool
}

// newMachine serves two releases, the newer one as the latest, to a Debian 13
// machine on x86_64 with an empty install directory.
func newMachine(t *testing.T, shell string) *machine {
	t.Helper()

	root := t.TempDir()
	addRelease(t, root, older)
	addRelease(t, root, newer)
	setLatest(t, root, newer)

	server := httptest.NewServer(http.FileServer(http.Dir(root)))
	t.Cleanup(server.Close)

	return &machine{shell: shell, baseURL: server.URL, installDir: t.TempDir()}
}

// fakeBin returns a directory with a uname that answers for the machine.
func (m *machine) fakeBin(t *testing.T) string {
	t.Helper()

	arch := m.arch
	if arch == "" {
		arch = "x86_64"
	}

	dir := t.TempDir()
	uname := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in\n-m) echo %s ;;\n*) echo Linux ;;\nesac\n", arch)
	//nolint:gosec // G306: a program has to be executable.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "uname"), []byte(uname), 0o755))

	return dir
}

func (m *machine) osRelease(t *testing.T) string {
	t.Helper()

	release := m.release
	if release == "" {
		release = "debian-13"
	}

	id, version, _ := strings.Cut(release, "-")
	content := fmt.Sprintf("PRETTY_NAME=\"Some Linux\"\nID=%s\n", id)
	// Debian's testing and unstable have no VERSION_ID.
	if version != "" {
		content += fmt.Sprintf("VERSION_ID=\"%s\"\n", version)
	}

	file := filepath.Join(t.TempDir(), "os-release")
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))

	return file
}

// run runs the script and returns what it printed, both streams together.
func (m *machine) run(t *testing.T, args ...string) (string, error) {
	t.Helper()

	path := m.path
	if path == "" {
		path = os.Getenv("PATH")
	}

	var cmd *exec.Cmd

	if m.stdin {
		file, err := os.Open(script)
		require.NoError(t, err)

		defer file.Close()

		//nolint:gosec // G204: the shell is one the test names.
		cmd = exec.CommandContext(t.Context(), m.shell, append([]string{"-s", "--"}, args...)...)
		cmd.Stdin = file
	} else {
		//nolint:gosec // G204: the shell is one the test names.
		cmd = exec.CommandContext(t.Context(), m.shell, append([]string{script}, args...)...)
	}

	cmd.Env = append([]string{
		"PATH=" + m.fakeBin(t) + string(os.PathListSeparator) + path,
		"BRRITO_BASE_URL=" + m.baseURL,
		"BRRITO_INSTALL_DIR=" + m.installDir,
		"BRRITO_OS_RELEASE=" + m.osRelease(t),
	}, m.env...)

	out, err := cmd.CombinedOutput()

	return string(out), err
}

// installed runs the brrito the script installed and returns what it prints.
func (m *machine) installed(t *testing.T) string {
	t.Helper()

	binary := filepath.Join(m.installDir, "brrito")

	info, err := os.Stat(binary)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())

	out, err := exec.CommandContext(t.Context(), binary).Output()
	require.NoError(t, err)

	return strings.TrimSpace(string(out))
}

// assertNothingInstalled checks that a refused run left the directory as it was.
func (m *machine) assertNothingInstalled(t *testing.T) {
	t.Helper()

	entries, err := os.ReadDir(m.installDir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestInstall(t *testing.T) {
	for _, shell := range shells(t) {
		t.Run(shell, func(t *testing.T) {
			t.Run("latest", func(t *testing.T) {
				m := newMachine(t, shell)

				out, err := m.run(t)
				require.NoError(t, err, out)
				assert.Equal(t, newer+" x86_64", m.installed(t))
				assert.Contains(t, out, "installed brrito "+newer+" to "+m.installDir+"/brrito")
			})

			t.Run("from a pipe", func(t *testing.T) {
				m := newMachine(t, shell)
				m.stdin = true

				out, err := m.run(t, "--version", older)
				require.NoError(t, err, out)
				assert.Equal(t, older+" x86_64", m.installed(t))
			})

			t.Run("arm64", func(t *testing.T) {
				m := newMachine(t, shell)
				m.arch = "aarch64"

				out, err := m.run(t)
				require.NoError(t, err, out)
				assert.Equal(t, newer+" arm64", m.installed(t))
			})

			t.Run("pinned version", func(t *testing.T) {
				for name, pin := range map[string]func(m *machine) []string{
					"flag":          func(*machine) []string { return []string{"--version", older} },
					"flag with a v": func(*machine) []string { return []string{"--version", "v" + older} },
					"environment":   func(m *machine) []string { m.env = []string{"BRRITO_VERSION=" + older}; return nil },
					"flag over the environment": func(m *machine) []string {
						m.env = []string{"BRRITO_VERSION=" + newer}

						return []string{"--version", older}
					},
				} {
					t.Run(name, func(t *testing.T) {
						m := newMachine(t, shell)

						out, err := m.run(t, pin(m)...)
						require.NoError(t, err, out)
						assert.Equal(t, older+" x86_64", m.installed(t))
					})
				}
			})

			t.Run("replaces the brrito that is there", func(t *testing.T) {
				m := newMachine(t, shell)

				out, err := m.run(t, "--version", older)
				require.NoError(t, err, out)

				out, err = m.run(t)
				require.NoError(t, err, out)
				assert.Equal(t, newer+" x86_64", m.installed(t))

				entries, err := os.ReadDir(m.installDir)
				require.NoError(t, err)
				assert.Len(t, entries, 1, "the staged copy is gone")
			})

			t.Run("version that is no release", func(t *testing.T) {
				m := newMachine(t, shell)

				out, err := m.run(t, "--version", "9.9.9")
				require.Error(t, err)
				assert.Contains(t, out, "is 9.9.9 a brrito release?")
				m.assertNothingInstalled(t)
			})

			t.Run("version that is no version", func(t *testing.T) {
				m := newMachine(t, shell)

				out, err := m.run(t, "--version", "../1.1.0")
				require.Error(t, err)
				assert.Contains(t, out, "invalid version '../1.1.0'")
				m.assertNothingInstalled(t)
			})

			t.Run("unknown argument", func(t *testing.T) {
				m := newMachine(t, shell)

				out, err := m.run(t, "--yes")
				require.Error(t, err)
				assert.Contains(t, out, "unknown argument '--yes'")
				m.assertNothingInstalled(t)
			})

			t.Run("unsupported architecture", func(t *testing.T) {
				m := newMachine(t, shell)
				m.arch = "riscv64"

				out, err := m.run(t)
				require.Error(t, err)
				assert.Contains(t, out, "unsupported architecture 'riscv64'")
				m.assertNothingInstalled(t)
			})

			t.Run("unsupported distro", func(t *testing.T) {
				for _, release := range []string{"debian-11", "debian", "fedora-45", "ubuntu-25.10"} {
					t.Run(release, func(t *testing.T) {
						m := newMachine(t, shell)
						m.release = release

						out, err := m.run(t)
						require.Error(t, err)
						assert.Contains(t, out, "unsupported distro '")
						m.assertNothingInstalled(t)
					})
				}
			})

			t.Run("install directory that is not there", func(t *testing.T) {
				m := newMachine(t, shell)
				m.installDir = filepath.Join(m.installDir, "missing")

				out, err := m.run(t)
				require.Error(t, err)
				assert.Contains(t, out, "is not a directory")
			})
		})
	}
}

// The script and the engine each name the releases brrito supports, and a new
// release has to reach both.
func TestInstall_Releases(t *testing.T) {
	content, err := os.ReadFile(script)
	require.NoError(t, err)

	match := regexp.MustCompile(`(?m)^RELEASES="(.*)"$`).FindSubmatch(content)
	require.NotNil(t, match, "install.sh sets RELEASES")
	assert.Equal(t, recipe.Releases, strings.Fields(string(match[1])))

	for _, release := range recipe.Releases {
		t.Run(release, func(t *testing.T) {
			m := newMachine(t, "sh")
			m.release = release

			out, err := m.run(t)
			require.NoError(t, err, out)
			assert.Equal(t, newer+" x86_64", m.installed(t))
		})
	}
}

// An archive that is not the one the release's checksums name is not unpacked,
// and the brrito that is there stays.
func TestInstall_ChecksumMismatch(t *testing.T) {
	for _, shell := range shells(t) {
		t.Run(shell, func(t *testing.T) {
			root := t.TempDir()
			addRelease(t, root, older)
			addRelease(t, root, newer)

			tampered := archive(t, "#!/bin/sh\necho tampered\n")
			name := fmt.Sprintf("brrito_%s_linux_x86_64.tar.gz", newer)
			require.NoError(t, os.WriteFile(filepath.Join(root, "download", "v"+newer, name), tampered, 0o600))
			setLatest(t, root, newer)

			server := httptest.NewServer(http.FileServer(http.Dir(root)))
			t.Cleanup(server.Close)

			m := &machine{shell: shell, baseURL: server.URL, installDir: t.TempDir()}

			out, err := m.run(t, "--version", older)
			require.NoError(t, err, out)

			for _, args := range [][]string{nil, {"--version", newer}} {
				out, err = m.run(t, args...)
				require.Error(t, err)
				assert.Contains(t, out, "checksum mismatch for "+name)
				assert.Equal(t, older+" x86_64", m.installed(t))
			}
		})
	}
}

// A release that has no archive for the machine's architecture, as one cut
// before the architecture was added.
func TestInstall_NoArchive(t *testing.T) {
	root := t.TempDir()
	addRelease(t, root, newer)

	dir := filepath.Join(root, "download", "v"+newer)
	checksums, err := os.ReadFile(filepath.Join(dir, "checksums.txt"))
	require.NoError(t, err)

	lines := strings.SplitAfter(string(checksums), "\n")
	require.Contains(t, lines[0], "x86_64")
	//nolint:gosec // G703: the path is in the test's own directory.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(lines[0]), 0o600))
	setLatest(t, root, newer)

	server := httptest.NewServer(http.FileServer(http.Dir(root)))
	t.Cleanup(server.Close)

	m := &machine{shell: "sh", baseURL: server.URL, installDir: t.TempDir(), arch: "aarch64"}

	out, err := m.run(t)
	require.Error(t, err)
	assert.Contains(t, out, "lists no brrito archive for linux arm64")
	m.assertNothingInstalled(t)
}

// A machine may have wget and no curl, as when the script was fetched with
// wget -O-.
func TestInstall_Wget(t *testing.T) {
	tools := []string{"sh", "wget", "sha256sum", "tar", "gzip", "mktemp", "install", "mv", "rm", "mkdir", "cat"}

	bin := t.TempDir()

	for _, tool := range tools {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is not installed", tool)
		}

		require.NoError(t, os.Symlink(path, filepath.Join(bin, tool)))
	}

	m := newMachine(t, filepath.Join(bin, "sh"))
	m.path = bin

	out, err := m.run(t)
	require.NoError(t, err, out)
	assert.Equal(t, newer+" x86_64", m.installed(t))

	out, err = m.run(t, "--version", "9.9.9")
	require.Error(t, err)
	assert.Contains(t, out, "is 9.9.9 a brrito release?")
}

// TestSnapshot installs from what `goreleaser release --snapshot` wrote, on
// this machine's architecture, and runs the result. It is the check that the
// script and .goreleaser.yml agree on what a release holds.
func TestSnapshot(t *testing.T) {
	dist := os.Getenv(envDist)
	if dist == "" {
		t.Skipf("%s is not set", envDist)
	}

	// Every file of a release sits in one directory, whatever the release.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, err := os.OpenInRoot(dist, filepath.Base(r.URL.Path))
		if err != nil {
			http.NotFound(w, r)

			return
		}
		defer file.Close()

		_, _ = io.Copy(w, file)
	}))
	t.Cleanup(server.Close)

	uname, err := exec.CommandContext(t.Context(), "uname", "-m").Output()
	require.NoError(t, err)

	for _, shell := range shells(t) {
		t.Run(shell, func(t *testing.T) {
			m := &machine{shell: shell, baseURL: server.URL, installDir: t.TempDir(), arch: strings.TrimSpace(string(uname))}

			out, err := m.run(t)
			require.NoError(t, err, out)

			match := regexp.MustCompile(`installed brrito (\S+) to `).FindStringSubmatch(out)
			require.NotNil(t, match, out)

			//nolint:gosec // G204: it runs the brrito the script installed.
			version, err := exec.CommandContext(t.Context(), filepath.Join(m.installDir, "brrito"), "version").Output()
			require.NoError(t, err)
			assert.Contains(t, string(version), "Version: "+match[1]+"\n")
		})
	}
}
