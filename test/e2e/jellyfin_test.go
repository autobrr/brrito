//go:build e2e

package e2e

import (
	"regexp"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	jellyfinConfig = ownerHome + "/.config/jellyfin"
	jellyfinURL    = "http://127.0.0.1:8096"
)

// jellyfinCall asks Jellyfin's API with curl, which the recipe's hook
// installs, and returns the status code and the body. data is a jq program
// whose output is the request's body, made on the machine, so that the
// password brrito keeps there never passes through the test. With no data
// the request is a GET.
func jellyfinCall(t *testing.T, instance *incus.Instance, path, data string) (string, string) {
	t.Helper()

	request := `curl --silent --show-error --max-time 30 --output "$body" --write-out '%{http_code}' ` +
		`--header 'Authorization: MediaBrowser Client="brrito", Device="e2e", DeviceId="e2e", Version="1"' `
	if data != "" {
		request = `PASSWORD=$(brrito secret jellyfin webui_password) jq --null-input '` + data + `' | ` + request +
			`--header 'Content-Type: application/json' --data-binary @- `
	}

	// The status goes first, on a line of its own, since an answer can
	// have no body.
	out := sh(t, instance, "body=$(mktemp)\n"+request+jellyfinURL+path+"\nprintf '\\n'\ncat \"$body\"\nrm -f \"$body\"")
	code, body, _ := strings.Cut(out, "\n")

	return code, body
}

// TestJellyfin checks what TestRecipe does not: the hook finished Jellyfin's
// setup wizard with the owner and the password brrito made, the wizard
// takes a first user from no one after it, and Jellyfin transcodes with
// the jellyfin-ffmpeg its source brings.
func TestJellyfin(t *testing.T) {
	uses(t, "jellyfin", machinePodman)
	t.Parallel()

	eachSource(t, testJellyfin)
}

func testJellyfin(t *testing.T, src source) {
	instance := src.machine(t)

	out := src.install(t, instance, "jellyfin", "--owner", owner)
	assertUp(t, instance, "jellyfin")
	runsAs(t, instance, "jellyfin", owner)
	assert.Contains(t, out, "\nrun hook post_install\n")
	assert.Contains(t, out, "brrito secret jellyfin prints its webui_password\n")

	step(t, "wizard", func(t *testing.T) {
		code, body := jellyfinCall(t, instance, "/System/Info/Public", "")
		require.Equal(t, "200", code, body)
		assert.Contains(t, body, `"StartupWizardCompleted":true`)

		// The wizard's first user is an administrator's now, and Jellyfin
		// asks who wants it.
		code, body = jellyfinCall(t, instance, "/Startup/User", `{Name: "someone", Password: "theirs"}`)
		assert.Equal(t, "401", code, body)

		code, body = jellyfinCall(t, instance, "/Startup/Complete", `{}`)
		assert.Equal(t, "401", code, body)
	})

	step(t, "login", func(t *testing.T) {
		code, body := jellyfinCall(t, instance, "/Users/AuthenticateByName", `{Username: "`+owner+`", Pw: $ENV.PASSWORD}`)
		require.Equal(t, "200", code, body)
		assert.Contains(t, body, `"Name":"`+owner+`"`)
		assert.Contains(t, body, `"IsAdministrator":true`)
		assert.NotContains(t, body, `"HasPassword":false`)

		code, body = jellyfinCall(t, instance, "/Users/AuthenticateByName", `{Username: "`+owner+`", Pw: ($ENV.PASSWORD + "x")}`)
		assert.Equal(t, "401", code, body)

		// A second install finds the wizard finished, and runs no hook.
		assert.Contains(t, brrito(t, instance, "install", "jellyfin", "--owner", owner), "is up to date")
	})

	step(t, "ffmpeg", func(t *testing.T) {
		// Jellyfin writes the FFmpeg it found into encoding.xml at its start.
		ffmpeg := sh(t, instance, `sed --quiet 's:.*<EncoderAppPathDisplay>\(.*\)</EncoderAppPathDisplay>.*:\1:p' `+jellyfinConfig+`/config/encoding.xml`)

		run := "runuser --user " + owner + " -- " + ffmpeg

		if src == image {
			assert.Equal(t, "/usr/lib/jellyfin-ffmpeg/ffmpeg", ffmpeg)

			run = "podman exec brrito-jellyfin " + ffmpeg
		} else {
			// The extra download, through the link of the instance, which
			// keeps the path from one version to the next.
			assert.True(t, strings.HasSuffix(ffmpeg, "/current/extra/ffmpeg/ffmpeg"), ffmpeg)
			version := regexp.QuoteMeta(shipped(t, "jellyfin").Lock.Versions[0].Version)
			assert.Regexp(t, `^/opt/brrito/store/jellyfin/`+version+`-[0-9a-f]{12}/extra/ffmpeg/ffmpeg$`, sh(t, instance, "readlink --canonicalize "+ffmpeg))
		}

		assert.Contains(t, sh(t, instance, run+" -version | head -1"), "Jellyfin")
	})
}
