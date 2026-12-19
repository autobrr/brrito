//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	quiConfig  = ownerHome + "/.config/qui"
	quiSecrets = "/var/lib/brrito/secrets/" + owner + "/qui.json"
	quiUnit    = "brrito-qui.service"
	quiPort    = "7476"

	// quiPassword is what the test signs up with. Letters and digits need no
	// escape in JSON or in the shell.
	quiPassword = "a1b2c3d4e5f6g7h8"
)

// quiAPI asks qui's API on port and returns the status code, the session
// cookie qui set if it set one, and the body. The request sends cookie when
// there is one, and the header qui wants of a browser's request that
// changes something. bash speaks the HTTP, so the image needs no curl. body
// goes into the request as it is, so it may hold no single quote.
func quiAPI(t *testing.T, instance *incus.Instance, method, path, body, cookie string) (int, string, string) {
	t.Helper()

	header := ""
	if cookie != "" {
		header = `Cookie: ` + cookie + `\r\n`
	}

	out := sh(t, instance, `
exec 3<>/dev/tcp/127.0.0.1/`+quiPort+`
printf '%s %s HTTP/1.0\r\nHost: 127.0.0.1:%s\r\nContent-Type: application/json\r\nX-Requested-With: XMLHttpRequest\r\n%bContent-Length: %s\r\n\r\n%s' '`+method+`' '`+path+`' '`+quiPort+`' '`+header+`' '`+strconv.Itoa(len(body))+`' '`+body+`' >&3
# qui refuses some requests, such as a second signup, without reading their
# body. The kernel then resets the connection after the answer, and the read
# can end in an error with the whole answer read. A lost answer still fails
# the test, which finds no status line.
tr -d '\r' <&3 || true
`)

	head, respBody, _ := strings.Cut(out, "\n\n")
	statusLine, headers, _ := strings.Cut(head, "\n")

	fields := strings.Fields(statusLine)
	require.GreaterOrEqual(t, len(fields), 2, "no status line from qui: %s", out)

	code, err := strconv.Atoi(fields[1])
	require.NoError(t, err, statusLine)

	var session string

	for line := range strings.Lines(headers) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
		if strings.EqualFold(name, "Set-Cookie") && strings.HasPrefix(value, "qui_user_session=") {
			session, _, _ = strings.Cut(value, ";")
		}
	}

	return code, session, respBody
}

// TestQui installs qui with the apt package it needs, checks what it takes
// from brrito and from its unit, signs up its first user, and removes it.
func TestQui(t *testing.T) {
	uses(t, "qui", machinePodman)
	t.Parallel()

	eachSource(t, testQui)
}

func testQui(t *testing.T, src source) {
	instance := src.machine(t)

	// online installs ca-certificates where the image lacks it, which marks
	// it as installed by hand, and an image can ship it so. Marked as there
	// for another's sake, it shows what the install and the remove do. From
	// its image qui needs no package, and Podman holds this one.
	packages := []string{"ca-certificates"}
	if src == prebuilt {
		sh(t, instance, "apt-mark auto ca-certificates")
	}

	before := files(t, instance)
	marksBefore := aptMarks(t, instance, packages)

	step(t, "install", func(t *testing.T) {
		out := src.install(t, instance, "qui", "--owner", owner)
		assertUp(t, instance, "qui")
		runsAs(t, instance, "qui", owner)

		// The session secret is as long as the recipe asks, and in the
		// config qui reads at its start, and not in the output.
		secret := brrito(t, instance, "secret", "qui", "session_secret")
		require.Regexp(t, `^[A-Z2-7]{64}\n$`, secret)
		secret = strings.TrimSpace(secret)

		assert.Contains(t, out, "brrito secret qui prints its session_secret\n")
		assert.NotContains(t, out, secret)
		assert.Equal(t, "1", sh(t, instance, "grep --count --fixed-strings 'sessionSecret = \""+secret+"\"' "+quiConfig+"/config.toml"))

		// qui warns about a secret under 32 characters.
		assert.Equal(t, "0", sh(t, instance, "journalctl --unit="+quiUnit+" --output=cat | grep --count 'sessionSecret is shorter' || true"))

		assert.Equal(t, "manual", aptMarks(t, instance, packages)["ca-certificates"])

		// The web UI listens on loopback alone, which the unit or the
		// container's environment sets. qui listens on every address by
		// default in a Docker or Podman container.
		assert.Equal(t, []string{"127.0.0.1:" + quiPort}, slices.DeleteFunc(listening(t, instance), func(addr string) bool {
			_, port, err := net.SplitHostPort(addr)

			return err != nil || port != quiPort
		}))

		// qui's database and the passwords of qBittorrent instances in it are
		// the owner's alone.
		assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+quiConfig))
		assert.Equal(t, owner+" 600", sh(t, instance, "stat --format='%U %a' "+quiConfig+"/config.toml"))
		assert.Equal(t, "root 600", sh(t, instance, "stat --format='%U %a' "+quiSecrets))

		assert.Contains(t, brrito(t, instance, "install", "qui", "--owner", owner), "is up to date")
		brrito(t, instance, "doctor")
	})

	var session string

	step(t, "first_user", func(t *testing.T) {
		// qui asks for its one user in the web UI, and takes it once.
		code, _, body := quiAPI(t, instance, "GET", "/api/auth/check-setup", "", "")
		require.Equal(t, 200, code, body)
		assert.JSONEq(t, `{"setupRequired":true}`, body)

		code, _, body = quiAPI(t, instance, "POST", "/api/auth/setup", `{"username":"`+owner+`","password":"`+quiPassword+`"}`, "")
		require.Equal(t, 201, code, body)

		code, _, body = quiAPI(t, instance, "POST", "/api/auth/setup", `{"username":"someone","password":"`+quiPassword+`"}`, "")
		assert.Equal(t, 400, code, body)
		assert.Contains(t, body, "Setup already completed")

		code, _, body = quiAPI(t, instance, "POST", "/api/auth/login", `{"username":"`+owner+`","password":"`+quiPassword[1:]+`"}`, "")
		assert.Equal(t, 401, code, body)

		code, session, body = quiAPI(t, instance, "POST", "/api/auth/login", `{"username":"`+owner+`","password":"`+quiPassword+`"}`, "")
		require.Equal(t, 200, code, body)
		require.NotEmpty(t, session)

		code, _, body = quiAPI(t, instance, "GET", "/api/auth/me", "", session)
		require.Equal(t, 200, code, body)
		assert.Contains(t, body, `"username":"`+owner+`"`)
	})

	step(t, "settings_from_the_unit", func(t *testing.T) {
		// What the environment of the unit or the container says wins over
		// config.toml, which brrito writes once and leaves to the app.
		sh(t, instance, `
systemctl stop `+quiUnit+`
printf 'host = "0.0.0.0"\nport = 9000\ncheckForUpdates = true\ndisableSelfUpdate = false\n' | runuser --user `+owner+` -- tee --append `+quiConfig+`/config.toml >/dev/null
systemctl start `+quiUnit+`

for _ in $(seq 120); do
	(exec 3<>/dev/tcp/127.0.0.1/`+quiPort+`) 2>/dev/null && exit 0
	sleep 0.5
done

echo "qui did not come up on port `+quiPort+`" >&2
exit 1
`)

		assertUp(t, instance, "qui")
		assert.Equal(t, []string{"127.0.0.1:" + quiPort}, slices.DeleteFunc(listening(t, instance), func(addr string) bool {
			_, port, err := net.SplitHostPort(addr)

			return err != nil || (port != quiPort && port != "9000")
		}))

		// The sign-in outlives a restart.
		code, _, body := quiAPI(t, instance, "GET", "/api/version", "", session)
		require.Equal(t, 200, code, body)

		var version struct {
			Version    string `json:"version"`
			SelfUpdate bool   `json:"selfUpdate"`
			Reason     string `json:"selfUpdateUnavailableReason"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &version))

		// qui leaves versions to brrito and offers no update. Without the
		// setting it would name the directory it cannot write. Whether it
		// checks for updates shows only in a trace log, which the test
		// leaves out. The image's build puts a v before its version, and
		// gives its container as the reason before it reads the setting.
		running, reason := version.Version, "disabled"
		if src == image {
			running, reason = strings.TrimPrefix(running, "v"), "container"
		}

		assert.Equal(t, status(t, instance, "qui").Version, running)
		assert.False(t, version.SelfUpdate)
		assert.Equal(t, reason, version.Reason)

		brrito(t, instance, "doctor")
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "qui", "--purge")

		sh(t, instance, "! test -e "+quiConfig)
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/secrets"))

		// brrito removes no package. One it marked as installed by hand goes
		// back to apt as installed for another's sake, and one Podman holds
		// stays as it was.
		want := map[string]string{"ca-certificates": "auto"}
		if src == image {
			want = marksBefore
		}

		assert.Equal(t, want, aptMarks(t, instance, packages))

		src.leave(t, instance)
		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))

		assertNoStrays(t, before, files(t, instance))
	})
}
