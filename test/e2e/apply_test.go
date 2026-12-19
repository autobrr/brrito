//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const desiredPath = "/etc/brrito/brrito.toml"

// TestApply sets a machine up from a brrito.toml, as a provisioning tool does,
// applies it again, changes it through brrito install, and takes an app away
// by leaving it out of the file.
func TestApply(t *testing.T) {
	uses(t, "autobrr")
	t.Parallel()

	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	before := files(t, instance)

	sh(t, instance, `cat >/root/brrito.toml <<'EOF'
schema = 1

[[instance]]
recipe = "autobrr"
owner  = "`+owner+`"

[[instance]]
recipe = "autobrr"
owner  = "`+owner+`"
name   = "autobrr2"
set    = { port = 7480 }
EOF`)

	step(t, "dry_run", func(t *testing.T) {
		out := brrito(t, instance, "apply", "--config", "/root/brrito.toml", "--dry-run")
		assert.Contains(t, out, owner+"/autobrr ")
		assert.Contains(t, out, owner+"/autobrr2 ")

		// It changes nothing, and keeps no file.
		sh(t, instance, "! test -e "+desiredPath)
		assert.Equal(t, "[]", sh(t, instance, "brrito list --output=json"))
	})

	step(t, "apply", func(t *testing.T) {
		brrito(t, instance, "apply", "--config", "/root/brrito.toml")

		assertUp(t, instance, "autobrr")
		assertUp(t, instance, "autobrr2")
		assert.Equal(t, "7480", status(t, instance, "autobrr2").Inputs["port"])

		// The file becomes the machine's, and only root reads it.
		assert.Equal(t, "root 600", sh(t, instance, "stat --format='%U %a' "+desiredPath))
		assert.Contains(t, sh(t, instance, "cat "+desiredPath), "name = 'autobrr2'")
	})

	step(t, "apply_again", func(t *testing.T) {
		out := brrito(t, instance, "apply")
		assert.Regexp(t, `(?m)^`+owner+`/autobrr \S+ is up to date$`, out)
		assert.Regexp(t, `(?m)^`+owner+`/autobrr2 \S+ is up to date$`, out)
		assert.NotContains(t, out, "is installed")
	})

	step(t, "install_writes_the_file", func(t *testing.T) {
		brrito(t, instance, "install", "autobrr", "--owner", owner, "--name", "autobrr2", "--set", "port=7481")

		assert.Contains(t, sh(t, instance, "cat "+desiredPath), "port = 7481")
		assert.Equal(t, "7481", status(t, instance, "autobrr2").Inputs["port"])
		assert.Regexp(t, `(?m)^`+owner+`/autobrr2 \S+ is up to date$`, brrito(t, instance, "apply"))
	})

	step(t, "left_out_of_the_file", func(t *testing.T) {
		sh(t, instance, `cat >`+desiredPath+` <<'EOF'
schema = 1

[[instance]]
recipe = "autobrr"
owner  = "`+owner+`"
EOF`)

		assert.Contains(t, brrito(t, instance, "apply", "--dry-run"), "remove "+owner+"/autobrr2\n")
		assert.Contains(t, brrito(t, instance, "apply"), owner+"/autobrr2 is removed\n")

		// A remove that an apply makes keeps the app's config.
		sh(t, instance, "test -e "+autobrr2Config+"/config.toml")

		var list []instanceStatus
		require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "list", "--output=json")), &list))
		require.Len(t, list, 1)
		assert.Equal(t, "autobrr", list[0].Name)
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "autobrr", "--purge")

		assert.Equal(t, "0", sh(t, instance, "grep --count --fixed-strings '[[instance]]' "+desiredPath+" || true"))
		assert.Equal(t, "[]", sh(t, instance, "brrito list --output=json"))

		sh(t, instance, "rm /root/brrito.toml")
		assertNoStrays(t, before, files(t, instance), autobrr2Config)
	})
}

// TestApplyImage sets a machine up from a brrito.toml that runs one app in a
// container and one natively, and names Podman last. It applies the file
// again, refuses one that takes Podman from under the container, and takes
// the container and Podman away by leaving both out.
func TestApplyImage(t *testing.T) {
	uses(t, "autobrr", machinePodman)
	t.Parallel()

	instance := containerMachine(t)

	native := `
[[instance]]
recipe = "autobrr"
owner  = "` + owner + `"
name   = "autobrr2"
`
	contained := `
[[instance]]
recipe = "autobrr"
owner  = "` + owner + `"
source = "image"
`
	podman := `
[[instance]]
recipe = "podman"
`

	write := func(path string, entries ...string) {
		t.Helper()

		sh(t, instance, "cat >"+path+" <<'EOF'\nschema = 1\n"+strings.Join(entries, "")+"EOF")
	}

	write("/root/brrito.toml", contained, native, podman)

	step(t, "dry_run", func(t *testing.T) {
		out := brrito(t, instance, "apply", "--config", "/root/brrito.toml", "--dry-run")

		// Podman comes before the app that runs under it, wherever the file
		// has it.
		first, app := strings.Index(out, "create package podman\n"), strings.Index(out, owner+"/autobrr ")
		require.NotEqual(t, -1, first, out)
		require.NotEqual(t, -1, app, out)
		assert.Less(t, first, app, out)

		sh(t, instance, "! test -e "+desiredPath)
		assert.Equal(t, "[]", sh(t, instance, "brrito list --output=json"))
		assert.Equal(t, map[string]string{"podman": "missing"}, aptMarks(t, instance, []string{"podman"}))
	})

	step(t, "apply", func(t *testing.T) {
		brrito(t, instance, "apply", "--config", "/root/brrito.toml")

		assertUp(t, instance, "autobrr")
		assertUp(t, instance, "autobrr2")

		assert.Equal(t, string(image), status(t, instance, "autobrr").Source)
		assert.Equal(t, string(prebuilt), status(t, instance, "autobrr2").Source)

		// One runs in a container and one on the machine, both as the owner.
		assert.Equal(t, "brrito-autobrr", sh(t, instance, "podman ps --format '{{.Names}}'"))
		sh(t, instance, "test -e "+image.unitFile("autobrr")+" && test -e "+prebuilt.unitFile("autobrr2"))
		runsAs(t, instance, "autobrr", owner)

		// The file that names a source keeps it, and the other names none.
		assert.Equal(t, "1", sh(t, instance, "grep --count '^source' "+desiredPath))
		brrito(t, instance, "doctor")
	})

	step(t, "apply_again", func(t *testing.T) {
		out := brrito(t, instance, "apply")
		assert.Regexp(t, `(?m)^podman is up to date$`, out)
		assert.Regexp(t, `(?m)^`+owner+`/autobrr \S+ is up to date$`, out)
		assert.Regexp(t, `(?m)^`+owner+`/autobrr2 \S+ is up to date$`, out)
		assert.NotContains(t, out, "is installed")
	})

	step(t, "podman_left_out", func(t *testing.T) {
		// The container cannot outlive what runs it, so Podman stays, and
		// both apps run on as they did. The file is refused before it
		// becomes the machine's, so the apply after goes by the one there.
		runs := sh(t, instance, "systemctl show brrito-autobrr.service brrito-autobrr2.service --property=InvocationID --value")
		before := sh(t, instance, "cat "+desiredPath)

		write("/root/without.toml", contained, native)

		for _, args := range [][]string{
			{"apply", "--config", "/root/without.toml", "--dry-run"},
			{"apply", "--config", "/root/without.toml"},
		} {
			res, err := runBrrito(t, instance, args...)
			require.Error(t, err, "%v: %s", args, res.Stdout)
			assert.Equal(t, 2, res.ExitCode, args)
			assert.Contains(t, res.Stderr, owner+"/autobrr requires container-runtime, which podman alone provides", args)
		}

		assert.Equal(t, before, sh(t, instance, "cat "+desiredPath))

		out := brrito(t, instance, "apply")
		assert.Regexp(t, `(?m)^podman is up to date$`, out)
		assert.NotContains(t, out, "is installed")

		assert.Equal(t, runs, sh(t, instance, "systemctl show brrito-autobrr.service brrito-autobrr2.service --property=InvocationID --value"))
		assert.Len(t, listed(t, instance), 2)
		assert.Empty(t, status(t, instance, machinePodman).Owner)
		assert.Equal(t, "manual", aptMarks(t, instance, []string{"podman"})["podman"])
		brrito(t, instance, "doctor")
	})

	step(t, "container_and_podman_left_out", func(t *testing.T) {
		run := sh(t, instance, "systemctl show brrito-autobrr2.service --property=InvocationID --value")

		write("/root/without.toml", native)

		// The app goes before Podman does.
		out := brrito(t, instance, "apply", "--config", "/root/without.toml")

		app, runtime := strings.Index(out, owner+"/autobrr is removed\n"), strings.Index(out, "podman is removed\n")
		require.NotEqual(t, -1, app, out)
		require.NotEqual(t, -1, runtime, out)
		assert.Less(t, app, runtime, out)

		// The native app is where it was, and no container is left.
		assert.Equal(t, run, sh(t, instance, "systemctl show brrito-autobrr2.service --property=InvocationID --value"))
		assertUp(t, instance, "autobrr2")
		assert.Empty(t, sh(t, instance, "podman ps --all --quiet"))
		sh(t, instance, "! test -e "+image.unitFile("autobrr"))

		var list []instanceStatus
		require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "list", "--output=json")), &list))
		require.Len(t, list, 1)
		assert.Equal(t, "autobrr2", list[0].Name)

		// A remove that an apply makes keeps the app's config.
		sh(t, instance, "test -e "+autobrrConfig+"/config.toml")
		brrito(t, instance, "doctor")
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "autobrr2", "--purge")

		assert.Equal(t, "[]", sh(t, instance, "brrito list --output=json"))
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/instances"))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*'"))
	})
}
