//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/bale/internal/catalog"
	"github.com/autobrr/bale/internal/incus"
	"github.com/autobrr/bale/internal/recipe"
	"github.com/autobrr/bale/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sonarrConfig  = ownerHome + "/.config/sonarr"
	sonarrSecrets = "/var/lib/bale/secrets/" + owner + "/sonarr.json"
	sonarrUnit    = "bale-sonarr.service"
	sonarrPort    = "8989"
)

// sonarrAPI asks Sonarr's API on port and returns the status code and the
// body. bash speaks the HTTP, so the image needs no curl. The key goes into
// the request as it is, which the letters and digits of a key from bale need
// no escape for.
func sonarrAPI(t *testing.T, instance *incus.Instance, method, port, path, key string) (int, string) {
	t.Helper()

	out := sh(t, instance, `
exec 3<>/dev/tcp/127.0.0.1/`+port+`
printf '%s %s HTTP/1.0\r\nHost: 127.0.0.1:%s\r\nX-Api-Key: %s\r\nContent-Length: 0\r\n\r\n' '`+method+`' '`+path+`' '`+port+`' '`+key+`' >&3
tr -d '\r' <&3
`)

	head, body, _ := strings.Cut(out, "\n\n")
	statusLine, _, _ := strings.Cut(head, "\n")

	fields := strings.Fields(statusLine)
	require.GreaterOrEqual(t, len(fields), 2, "no status line from Sonarr: %s", out)

	code, err := strconv.Atoi(fields[1])
	require.NoError(t, err, statusLine)

	return code, body
}

// sonarrLogin signs in to Sonarr's web UI on port and returns where Sonarr
// sends the browser after. The form goes as it is, which the owner's name and
// the letters and digits of a password from bale need no escape for.
func sonarrLogin(t *testing.T, instance *incus.Instance, port, user, password string) string {
	t.Helper()

	form := "username=" + user + "&password=" + password

	return sh(t, instance, `
exec 3<>/dev/tcp/127.0.0.1/`+port+`
printf 'POST /login HTTP/1.0\r\nHost: 127.0.0.1:%s\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %s\r\n\r\n%s' '`+port+`' '`+strconv.Itoa(len(form))+`' '`+form+`' >&3
tr -d '\r' <&3 | sed --quiet 's/^Location: //Ip'
`)
}

// apiKey returns the API key bale keeps for an instance.
func apiKey(t *testing.T, instance *incus.Instance, name string) string {
	t.Helper()

	out := bale(t, instance, "secret", name, "api_key")
	require.Regexp(t, `^[A-Z2-7]{26}\n$`, out)

	return strings.TrimSpace(out)
}

// shippedSonarr returns the Sonarr recipe bale ships.
func shippedSonarr(t *testing.T) *recipe.Recipe {
	t.Helper()

	shipped, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := shipped.FindByName("sonarr")
	require.NoError(t, err)

	return r
}

// sonarrPackages returns the apt packages the shipped recipe names for the
// instance's release.
func sonarrPackages(t *testing.T, instance *incus.Instance) []string {
	t.Helper()

	names, err := shippedSonarr(t).Apt.For(sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`))
	require.NoError(t, err)

	return names
}

// aptMarks says of each package whether apt holds it as installed by hand,
// installed for another's sake, or not installed at all.
func aptMarks(t *testing.T, instance *incus.Instance, names []string) map[string]string {
	t.Helper()

	out := sh(t, instance, `
for name in `+strings.Join(names, " ")+`; do
	if [ "$(dpkg-query --show --showformat='${db:Status-Status}' "$name" 2>/dev/null)" != installed ]; then
		echo "$name missing"
	elif apt-mark showauto "$name" | grep -qx "$name"; then
		echo "$name auto"
	else
		echo "$name manual"
	fi
done
`)

	marks := make(map[string]string, len(names))

	for line := range strings.Lines(out) {
		name, mark, ok := strings.Cut(strings.TrimSpace(line), " ")
		require.True(t, ok, line)

		marks[name] = mark
	}

	return marks
}

// TestSonarr installs Sonarr with the apt packages it needs, checks what it
// takes from bale, restarts it and shuts it down from its own web UI, and
// removes it.
func TestSonarr(t *testing.T) {
	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	before := files(t, instance)
	packages := sonarrPackages(t, instance)
	marksBefore := aptMarks(t, instance, packages)

	step(t, "install", func(t *testing.T) {
		out := bale(t, instance, "install", "sonarr", "--owner", owner)
		assertUp(t, instance, "sonarr")

		// The output names where the secrets are, and not the secrets.
		key := apiKey(t, instance, "sonarr")
		password := strings.TrimSpace(bale(t, instance, "secret", "sonarr", "webui_password"))
		assert.Contains(t, out, "bale secret sonarr prints its api_key and webui_password\n")
		assert.NotContains(t, out, key)
		assert.NotContains(t, out, password)

		// The web UI's first user is the owner, with the password bale made.
		// Sonarr makes the user from config.xml once it has started, which
		// can be seconds after it answers, and then takes both out of the
		// file.
		sh(t, instance, `
for _ in $(seq 240); do
	grep --quiet --extended-regexp '<(Username|Password)>' `+sonarrConfig+`/config.xml || exit 0
	sleep 0.5
done

echo "Sonarr left the user in config.xml" >&2
journalctl --unit=`+sonarrUnit+` --output=cat | grep --extended-regexp 'Application started|initial user|no user existed' >&2
exit 1
`)

		assert.Equal(t, "/", sonarrLogin(t, instance, sonarrPort, owner, password))
		assert.Contains(t, sonarrLogin(t, instance, sonarrPort, owner, password[1:]), "loginFailed=true")

		// Every package the release needs is there, and installed by name.
		for name, mark := range aptMarks(t, instance, packages) {
			assert.Equal(t, "manual", mark, "package %s", name)
		}

		// The web UI listens on loopback alone.
		assert.Equal(t, sonarrPort, status(t, instance, "sonarr").Inputs["port"])
		assert.Equal(t, []string{"127.0.0.1:" + sonarrPort}, slices.DeleteFunc(listening(t, instance), func(addr string) bool {
			_, port, err := net.SplitHostPort(addr)

			return err != nil || port != sonarrPort
		}))

		assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+sonarrConfig))
		assert.Equal(t, owner+" 600", sh(t, instance, "stat --format='%U %a' "+sonarrConfig+"/config.xml"))
		assert.Equal(t, "root 600", sh(t, instance, "stat --format='%U %a' "+sonarrSecrets))

		// The API takes the key bale made, and only that one.
		code, body := sonarrAPI(t, instance, "GET", sonarrPort, "/api/v3/system/status", key)
		require.Equal(t, 200, code, body)

		var system struct {
			Version string `json:"version"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &system))

		// With no --version, an install gets the first version of the lock
		// that has a build for the machine, which is the first on both arches.
		assert.Equal(t, shippedSonarr(t).Lock.Versions[0].Version, system.Version)

		code, _ = sonarrAPI(t, instance, "GET", sonarrPort, "/api/v3/system/status", key[1:])
		assert.Equal(t, 401, code)

		assert.Contains(t, bale(t, instance, "install", "sonarr", "--owner", owner), "is up to date")
		bale(t, instance, "doctor")
	})

	step(t, "settings_from_the_unit", func(t *testing.T) {
		// What the unit's environment says wins over config.xml, which bale
		// writes once and leaves to the app. Sonarr writes none of these
		// three into it.
		sh(t, instance, `
systemctl stop `+sonarrUnit+`
runuser --user `+owner+` -- sed --in-place 's|</Config>|  <Port>9000</Port>\n  <BindAddress>*</BindAddress>\n  <UpdateAutomatically>True</UpdateAutomatically>\n</Config>|' `+sonarrConfig+`/config.xml
systemctl start `+sonarrUnit+`

for _ in $(seq 120); do
	(exec 3<>/dev/tcp/127.0.0.1/`+sonarrPort+`) 2>/dev/null && exit 0
	sleep 0.5
done

echo "Sonarr did not come up on port `+sonarrPort+`" >&2
exit 1
`)

		assertUp(t, instance, "sonarr")
		assert.Equal(t, []string{"127.0.0.1:" + sonarrPort}, slices.DeleteFunc(listening(t, instance), func(addr string) bool {
			_, port, err := net.SplitHostPort(addr)

			return err != nil || (port != sonarrPort && port != "9000")
		}))

		// Sonarr leaves versions to bale.
		code, body := sonarrAPI(t, instance, "GET", sonarrPort, "/api/v3/config/host", apiKey(t, instance, "sonarr"))
		require.Equal(t, 200, code, body)

		var host struct {
			UpdateMechanism     string `json:"updateMechanism"`
			UpdateAutomatically bool   `json:"updateAutomatically"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &host))
		assert.Equal(t, "external", host.UpdateMechanism)
		assert.False(t, host.UpdateAutomatically)

		bale(t, instance, "doctor")
	})

	step(t, "restart_from_the_web_ui", func(t *testing.T) {
		// Sonarr 5 restarts inside its own process. It listens again, and
		// says so, and the unit keeps its run, so a crash that systemd
		// started again would not pass.
		unit := "systemctl show " + sonarrUnit + " --property=InvocationID,NRestarts"
		run := sh(t, instance, unit)

		started := `journalctl --unit=` + sonarrUnit + ` --output=cat | grep --count 'Now listening on'`
		before := sh(t, instance, started)

		code, body := sonarrAPI(t, instance, "POST", sonarrPort, "/api/v3/system/restart", apiKey(t, instance, "sonarr"))
		require.Equal(t, 200, code, body)

		sh(t, instance, `
for _ in $(seq 120); do
	if [ "$(`+started+`)" -gt `+before+` ] && (exec 3<>/dev/tcp/127.0.0.1/`+sonarrPort+`) 2>/dev/null; then
		exit 0
	fi
	sleep 0.5
done

echo "Sonarr did not come back after its restart" >&2
systemctl status `+sonarrUnit+` --no-pager >&2
exit 1
`)

		assert.Equal(t, run, sh(t, instance, unit))
		assertUp(t, instance, "sonarr")
		assert.Equal(t, "1", sh(t, instance, "pgrep --count --exact Sonarr"))
		bale(t, instance, "doctor")
	})

	step(t, "shutdown_from_the_web_ui", func(t *testing.T) {
		// Sonarr exits 0, and the unit starts it again. Only systemctl stop
		// or bale stops an app.
		run := sh(t, instance, "systemctl show "+sonarrUnit+" --property=InvocationID --value")

		code, body := sonarrAPI(t, instance, "POST", sonarrPort, "/api/v3/system/shutdown", apiKey(t, instance, "sonarr"))
		require.Equal(t, 200, code, body)

		sh(t, instance, `
for _ in $(seq 120); do
	now=$(systemctl show `+sonarrUnit+` --property=InvocationID --value)
	if [ -n "$now" ] && [ "$now" != `+run+` ] && (exec 3<>/dev/tcp/127.0.0.1/`+sonarrPort+`) 2>/dev/null; then
		exit 0
	fi
	sleep 0.5
done

echo "Sonarr did not come back after its shutdown" >&2
systemctl status `+sonarrUnit+` --no-pager >&2
exit 1
`)

		assertUp(t, instance, "sonarr")
		assert.Equal(t, "1", sh(t, instance, "pgrep --count --exact Sonarr"))
		bale(t, instance, "doctor")
	})

	step(t, "remove", func(t *testing.T) {
		bale(t, instance, "remove", "sonarr", "--purge")

		sh(t, instance, "! test -e "+sonarrConfig)
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/bale/secrets"))
		assert.Equal(t, "[]", strings.TrimSpace(bale(t, instance, "list", "--output=json")))

		// bale removes no package. One it installed, or took over from apt,
		// goes back to apt as installed for another's sake, and one that was
		// installed by hand stays so.
		want := make(map[string]string, len(packages))

		for _, name := range packages {
			want[name] = "auto"
			if marksBefore[name] == "manual" {
				want[name] = "manual"
			}
		}

		assert.Equal(t, want, aptMarks(t, instance, packages))

		assertNoStrays(t, before, files(t, instance))
	})
}
