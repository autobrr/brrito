//go:build e2e

package e2e

import (
	"encoding/base64"
	"encoding/json/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// arr is one of the apps that share Sonarr's code base. They read config.xml
// and the same settings from the environment, answer the same API, and have
// the same login form.
type arr struct {
	// name is the recipe's, and the name of its first instance.
	name string

	// program is the name of the app's process.
	program string

	// port is where the recipe has the web UI listen by default.
	port string

	// api is the version in the path of the app's API: v3 for Sonarr and
	// Radarr, v1 for Prowlarr.
	api string
}

// path is the path of an API endpoint of the app.
func (a arr) path(endpoint string) string {
	return "/api/" + a.api + endpoint
}

func (a arr) config() string {
	return ownerHome + "/.config/" + a.name
}

func (a arr) secrets() string {
	return "/var/lib/brrito/secrets/" + owner + "/" + a.name + ".json"
}

func (a arr) unit() string {
	return "brrito-" + a.name + ".service"
}

// arrAPI asks an arr app's API on port and returns the status code and the
// body. bash speaks the HTTP, so the image needs no curl. The key goes into
// the request as it is, which the letters and digits of a key from brrito or
// the app need no escape for. With no key, the request carries none.
func arrAPI(t *testing.T, instance *incus.Instance, method, port, path, key string) (int, string) {
	t.Helper()

	return arrSend(t, instance, method, port, path, key, "")
}

// arrSend is arrAPI with a JSON body, which goes through base64 so that no
// quote in it ends the shell's string.
func arrSend(t *testing.T, instance *incus.Instance, method, port, path, key, body string) (int, string) {
	t.Helper()

	header := ""
	if key != "" {
		header = `X-Api-Key: ` + key + `\r\n`
	}

	if body != "" {
		header += `Content-Type: application/json\r\n`
	}

	out := sh(t, instance, `
body=$(printf '%s' '`+base64.StdEncoding.EncodeToString([]byte(body))+`' | base64 --decode)
exec 3<>/dev/tcp/127.0.0.1/`+port+`
printf '%s %s HTTP/1.0\r\nHost: 127.0.0.1:%s\r\n%bContent-Length: %s\r\n\r\n%s' '`+method+`' '`+path+`' '`+port+`' '`+header+`' '`+strconv.Itoa(len(body))+`' "$body" >&3
tr -d '\r' <&3
`)

	head, body, _ := strings.Cut(out, "\n\n")
	statusLine, _, _ := strings.Cut(head, "\n")

	fields := strings.Fields(statusLine)
	require.GreaterOrEqual(t, len(fields), 2, "no status line from the app: %s", out)

	code, err := strconv.Atoi(fields[1])
	require.NoError(t, err, statusLine)

	return code, body
}

// arrLogin signs in to an arr app's web UI on port and returns where the app
// sends the browser after. The form goes as it is, which the owner's name and
// the letters and digits of a password from brrito need no escape for.
func arrLogin(t *testing.T, instance *incus.Instance, port, user, password string) string {
	t.Helper()

	form := "username=" + user + "&password=" + password

	return sh(t, instance, `
exec 3<>/dev/tcp/127.0.0.1/`+port+`
printf 'POST /login HTTP/1.0\r\nHost: 127.0.0.1:%s\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %s\r\n\r\n%s' '`+port+`' '`+strconv.Itoa(len(form))+`' '`+form+`' >&3
tr -d '\r' <&3 | sed --quiet 's/^Location: //Ip'
`)
}

// apiKey returns the API key brrito keeps for an instance.
func apiKey(t *testing.T, instance *incus.Instance, name string) string {
	t.Helper()

	out := brrito(t, instance, "secret", name, "api_key")
	require.Regexp(t, `^[A-Z2-7]{26}\n$`, out)

	return strings.TrimSpace(out)
}

// shipped returns the recipe brrito ships under name.
func shipped(t *testing.T, name string) *recipe.Recipe {
	t.Helper()

	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	r, err := c.FindByName(name)
	require.NoError(t, err)

	return r
}

// aptPackages returns the apt packages the shipped recipe name needs on the
// instance's release: the program's, then the ones its hooks call.
func aptPackages(t *testing.T, instance *incus.Instance, name string) []string {
	t.Helper()

	r := shipped(t, name)

	names, err := r.Apt.For(sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`))
	require.NoError(t, err)

	return slices.Concat(names, r.Hooks.Packages())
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

// testArr installs an arr app with the apt packages it needs, checks what it
// takes from brrito, restarts it and shuts it down from its own web UI, changes
// its login and key there and installs it again over its config, and removes
// it.
func testArr(t *testing.T, app arr, src source) {
	instance := src.machine(t)

	before := files(t, instance)
	packages := src.packages(t, instance, app.name)
	marksBefore := aptMarks(t, instance, packages)

	step(t, "install", func(t *testing.T) {
		out := src.install(t, instance, app.name, "--owner", owner)
		assertUp(t, instance, app.name)
		runsAs(t, instance, app.program, owner)

		// The output names where the secrets are, and not the secrets.
		key := apiKey(t, instance, app.name)
		password := strings.TrimSpace(brrito(t, instance, "secret", app.name, "webui_password"))
		assert.Contains(t, out, "brrito secret "+app.name+" prints its api_key and webui_password\n")

		if shipped(t, app.name).Hooks != nil {
			assert.Contains(t, out, "\nrun hook post_install\n")
		}
		assert.NotContains(t, out, key)
		assert.NotContains(t, out, password)

		// The web UI's first user is the owner, with the password brrito made.
		// Sonarr and Radarr make the user from config.xml once they have
		// started, which can be seconds after they answer, and then take both
		// out of the file. Prowlarr's comes from brrito's hook, before the
		// install returns.
		sh(t, instance, `
for _ in $(seq 240); do
	grep --quiet --extended-regexp '<(Username|Password)>' `+app.config()+`/config.xml || exit 0
	sleep 0.5
done

echo "`+app.program+` left the user in config.xml" >&2
journalctl --unit=`+app.unit()+` --output=cat | grep --extended-regexp 'Application started|initial user|no user existed' >&2
exit 1
`)

		assert.Equal(t, "/", arrLogin(t, instance, app.port, owner, password))
		assert.Contains(t, arrLogin(t, instance, app.port, owner, password[1:]), "loginFailed=true")

		// Every package the release needs is there, and installed by name.
		for name, mark := range aptMarks(t, instance, packages) {
			assert.Equal(t, "manual", mark, "package %s", name)
		}

		// The web UI listens on loopback alone.
		assert.Equal(t, app.port, status(t, instance, app.name).Inputs["port"])
		assert.Equal(t, []string{"127.0.0.1:" + app.port}, slices.DeleteFunc(listening(t, instance), func(addr string) bool {
			_, port, err := net.SplitHostPort(addr)

			return err != nil || port != app.port
		}))

		assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+app.config()))
		assert.Equal(t, owner+" 600", sh(t, instance, "stat --format='%U %a' "+app.config()+"/config.xml"))
		assert.Equal(t, "root 600", sh(t, instance, "stat --format='%U %a' "+app.secrets()))

		// The API takes the key brrito made, and only that one.
		code, body := arrAPI(t, instance, "GET", app.port, app.path("/system/status"), key)
		require.Equal(t, 200, code, body)

		var system struct {
			Version string `json:"version"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &system))

		// With no --version, an install gets the first version of the lock
		// that has a build for the machine, which is the first on both arches.
		assert.Equal(t, shipped(t, app.name).Lock.Versions[0].Version, system.Version)

		code, _ = arrAPI(t, instance, "GET", app.port, app.path("/system/status"), key[1:])
		assert.Equal(t, 401, code)

		// The web UI asks for the owner's password before it shows anything,
		// the API key among it. With its login off, it would hand the key to
		// anyone who asked.
		code, body = arrAPI(t, instance, "GET", app.port, "/initialize.json", "")
		assert.Equal(t, 302, code, body)
		assert.NotContains(t, body, key)

		assert.Contains(t, brrito(t, instance, "install", app.name, "--owner", owner), "is up to date")
		brrito(t, instance, "doctor")
	})

	step(t, "settings_from_the_unit", func(t *testing.T) {
		// What the environment of the unit or the container says wins over
		// config.xml, which brrito writes once and leaves to the app. The
		// app writes none of these three into it.
		sh(t, instance, `
systemctl stop `+app.unit()+`
runuser --user `+owner+` -- sed --in-place 's|</Config>|  <Port>9000</Port>\n  <BindAddress>*</BindAddress>\n  <UpdateAutomatically>True</UpdateAutomatically>\n</Config>|' `+app.config()+`/config.xml
systemctl start `+app.unit()+`

for _ in $(seq 120); do
	(exec 3<>/dev/tcp/127.0.0.1/`+app.port+`) 2>/dev/null && exit 0
	sleep 0.5
done

echo "`+app.program+` did not come up on port `+app.port+`" >&2
exit 1
`)

		assertUp(t, instance, app.name)
		assert.Equal(t, []string{"127.0.0.1:" + app.port}, slices.DeleteFunc(listening(t, instance), func(addr string) bool {
			_, port, err := net.SplitHostPort(addr)

			return err != nil || (port != app.port && port != "9000")
		}))

		// The app leaves versions to brrito.
		code, body := arrAPI(t, instance, "GET", app.port, app.path("/config/host"), apiKey(t, instance, app.name))
		require.Equal(t, 200, code, body)

		var host struct {
			UpdateMechanism     string `json:"updateMechanism"`
			UpdateAutomatically bool   `json:"updateAutomatically"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &host))

		// An image names its own mechanism, under which the app installs no
		// update whatever its config says of automatic ones.
		if src == image {
			assert.Equal(t, "docker", host.UpdateMechanism)
		} else {
			assert.Equal(t, "external", host.UpdateMechanism)
			assert.False(t, host.UpdateAutomatically)
		}

		brrito(t, instance, "doctor")
	})

	step(t, "restart_from_the_web_ui", func(t *testing.T) {
		// Sonarr 5, Radarr 7 and Prowlarr 3 restart inside their own process. The app
		// listens again, and says so, and the unit keeps its run, so a crash
		// that systemd started again would not pass.
		unit := "systemctl show " + app.unit() + " --property=InvocationID,NRestarts"
		run := sh(t, instance, unit)

		started := `journalctl --unit=` + app.unit() + ` --output=cat | grep --count 'Now listening on'`
		before := sh(t, instance, started)

		code, body := arrAPI(t, instance, "POST", app.port, app.path("/system/restart"), apiKey(t, instance, app.name))
		require.Equal(t, 200, code, body)

		sh(t, instance, `
for _ in $(seq 120); do
	if [ "$(`+started+`)" -gt `+before+` ] && (exec 3<>/dev/tcp/127.0.0.1/`+app.port+`) 2>/dev/null; then
		exit 0
	fi
	sleep 0.5
done

echo "`+app.program+` did not come back after its restart" >&2
systemctl status `+app.unit()+` --no-pager >&2
exit 1
`)

		assert.Equal(t, run, sh(t, instance, unit))
		assertUp(t, instance, app.name)
		assert.Equal(t, "1", sh(t, instance, "pgrep --count --exact "+app.program))
		brrito(t, instance, "doctor")
	})

	step(t, "shutdown_from_the_web_ui", func(t *testing.T) {
		// The app exits 0 and is started again. Only systemctl stop or
		// brrito stops an app.
		invocation := "systemctl show " + app.unit() + " --property=InvocationID --value"
		run := sh(t, instance, invocation)
		process := sh(t, instance, "pgrep --exact "+app.program)

		code, body := arrAPI(t, instance, "POST", app.port, app.path("/system/shutdown"), apiKey(t, instance, app.name))
		require.Equal(t, 200, code, body)

		sh(t, instance, `
for _ in $(seq 120); do
	now=$(pgrep --exact `+app.program+`)
	if [ -n "$now" ] && [ "$now" != `+process+` ] && (exec 3<>/dev/tcp/127.0.0.1/`+app.port+`) 2>/dev/null; then
		exit 0
	fi
	sleep 0.5
done

echo "`+app.program+` did not come back after its shutdown" >&2
systemctl status `+app.unit()+` --no-pager >&2
exit 1
`)

		// The unit starts the program again. In the image its init does,
		// and the container and the unit's run stay.
		if src == image {
			assert.Equal(t, run, sh(t, instance, invocation))
		} else {
			assert.NotEqual(t, run, sh(t, instance, invocation))
		}

		assertUp(t, instance, app.name)
		assert.Equal(t, "1", sh(t, instance, "pgrep --count --exact "+app.program))
		brrito(t, instance, "doctor")
	})

	step(t, "changed_in_the_web_ui", func(t *testing.T) {
		// brrito makes the login and the key once. What the owner changes in
		// the web UI stays with the app, through a remove that keeps its
		// config and an install over it.
		key := apiKey(t, instance, app.name)
		password := strings.TrimSpace(brrito(t, instance, "secret", app.name, "webui_password"))

		code, body := arrAPI(t, instance, "GET", app.port, app.path("/config/host"), key)
		require.Equal(t, 200, code, body)

		var host map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &host))

		host["password"] = "changed-in-the-web-ui"
		host["passwordConfirmation"] = "changed-in-the-web-ui"

		change, err := json.Marshal(host)
		require.NoError(t, err)

		code, body = arrSend(t, instance, "PUT", app.port, app.path("/config/host/1"), key, string(change))
		require.Equal(t, 202, code, body)

		code, body = arrSend(t, instance, "POST", app.port, app.path("/command"), key, `{"name":"ResetApiKey"}`)
		require.Equal(t, 201, code, body)

		// The app runs the command in the background and saves the new key
		// in config.xml.
		reset := sh(t, instance, `
for _ in $(seq 120); do
	key=$(sed --quiet 's:.*<ApiKey>\(.*\)</ApiKey>.*:\1:p' `+app.config()+`/config.xml)
	if [ -n "$key" ] && [ "$key" != '`+key+`' ]; then
		echo "$key"
		exit 0
	fi
	sleep 0.5
done

echo "`+app.program+` kept its key" >&2
exit 1
`)

		brrito(t, instance, "remove", app.name)
		out := src.install(t, instance, app.name, "--owner", owner)
		assertUp(t, instance, app.name)

		// The remove forgot the hook, which ran again over the kept config.
		if shipped(t, app.name).Hooks != nil {
			assert.Contains(t, out, "\nrun hook post_install\n")
		}

		assert.Equal(t, "/", arrLogin(t, instance, app.port, owner, "changed-in-the-web-ui"))
		assert.Contains(t, arrLogin(t, instance, app.port, owner, password), "loginFailed=true")

		code, body = arrAPI(t, instance, "GET", app.port, app.path("/system/status"), reset)
		assert.Equal(t, 200, code, body)

		code, _ = arrAPI(t, instance, "GET", app.port, app.path("/system/status"), key)
		assert.Equal(t, 401, code)

		// brrito goes on printing the ones it made.
		assert.Equal(t, key, apiKey(t, instance, app.name))
		brrito(t, instance, "doctor")
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", app.name, "--purge")

		sh(t, instance, "! test -e "+app.config())
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/secrets"))

		src.leave(t, instance)
		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))

		// brrito removes no package. One it installed, or took over from apt,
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

func TestSonarr(t *testing.T) {
	eachSource(t, func(t *testing.T, src source) {
		testArr(t, arr{name: "sonarr", program: "Sonarr", port: "8989", api: "v3"}, src)
	})
}

func TestRadarr(t *testing.T) {
	eachSource(t, func(t *testing.T, src source) {
		testArr(t, arr{name: "radarr", program: "Radarr", port: "7878", api: "v3"}, src)
	})
}

func TestProwlarr(t *testing.T) {
	eachSource(t, func(t *testing.T, src source) {
		testArr(t, arr{name: "prowlarr", program: "Prowlarr", port: "9696", api: "v1"}, src)
	})
}
