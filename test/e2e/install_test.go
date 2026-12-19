//go:build e2e

package e2e

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	installScript = "/root/install.sh"
	// releases holds a release as GitHub serves one, which curl reads from
	// disk, so the test needs no server.
	releases       = "/srv/releases"
	releaseVersion = "0.0.0-e2e"
)

// TestInstallScript runs install.sh on the machine as root, with no terminal,
// and has it install a release made from the binary under test. The script's
// own cases are in test/install. This is the check that it finds what it
// needs on each distro: the os-release, the tools and a brrito that runs.
func TestInstallScript(t *testing.T) {
	t.Parallel()

	instance := launch(t)
	online(t, instance)

	want := brrito(t, instance, "version", "--output=json")

	require.NoError(t, instance.PushFile(t.Context(), "../../install.sh", installScript, 0o644))

	// The one tool the script needs that a minimal image comes without. A
	// machine that fetched the script has it.
	ctx, cancel := context.WithTimeout(t.Context(), packageTimeout)
	defer cancel()

	_, err := instance.Exec(ctx, "sh", "-c", "command -v curl || { apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install --yes curl; }")
	require.NoError(t, err)

	archive := sh(t, instance, `set -eu
case "$(uname -m)" in
  x86_64) arch=x86_64 ;;
  aarch64) arch=arm64 ;;
esac
release=`+releases+`/download/v`+releaseVersion+`
mkdir -p "$release" `+releases+`/latest /srv/unpacked
mv `+brritoPath+` /srv/unpacked/brrito
archive="brrito_`+releaseVersion+`_linux_$arch.tar.gz"
tar -czf "$release/$archive" -C /srv/unpacked brrito
(cd "$release" && sha256sum "$archive" >checksums.txt)
cp -r "$release" `+releases+`/latest/download
echo "$release/$archive"`)

	install := "BRRITO_BASE_URL=file://" + releases + " sh"

	step(t, "latest_from_a_pipe", func(t *testing.T) {
		out := sh(t, instance, "curl -fsSL file://"+installScript+" | "+install)

		assert.Contains(t, out, "installed brrito "+releaseVersion+" to "+brritoPath)
		assert.Equal(t, want, brrito(t, instance, "version", "--output=json"))
		assert.Equal(t, "755 root", sh(t, instance, "stat --format='%a %U' "+brritoPath))
	})

	step(t, "pinned_version", func(t *testing.T) {
		sh(t, instance, "rm "+brritoPath)
		sh(t, instance, install+" "+installScript+" --version "+releaseVersion)

		assert.Equal(t, want, brrito(t, instance, "version", "--output=json"))
	})

	step(t, "checksum_mismatch", func(t *testing.T) {
		sh(t, instance, "echo tampered >>"+archive)

		res, err := instance.Exec(t.Context(), "bash", "-c", install+" "+installScript)
		require.Error(t, err)
		assert.Contains(t, res.Stderr, "checksum mismatch")

		// The brrito from the step before is still the one installed.
		assert.Equal(t, want, brrito(t, instance, "version", "--output=json"))
	})
}
