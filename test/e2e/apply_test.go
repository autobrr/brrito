//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const desiredPath = "/etc/brrito/brrito.toml"

// TestApply sets a machine up from a brrito.toml, as a provisioning tool does,
// applies it again, changes it through brrito install, and takes an app away
// by leaving it out of the file.
func TestApply(t *testing.T) {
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
		assertNoStrays(t, before, files(t, instance))
	})
}
