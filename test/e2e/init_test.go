//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a person types at brrito init, a line an answer. initApp gives the
// number of an app. The proxies follow as a list to pick one of: 1 nginx,
// 2 caddy, 3 none.
const (
	initEnter = ""
	// initDone ends the list of apps.
	initDone = "0"
	// initCaddy picks Caddy as the proxy.
	initCaddy = "2"
)

// initApp returns the number brrito init's list of apps gives the app name.
// The list is every recipe that runs as a user, in the catalog's order, as
// init's offered has it, so a recipe added ahead of name moves the number
// and the test with it.
func initApp(t *testing.T, name string) string {
	t.Helper()

	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	n := 0

	for _, r := range c.List() {
		if r.Machine() {
			continue
		}

		n++

		if r.Name == name {
			return strconv.Itoa(n)
		}
	}

	require.FailNow(t, "brrito init does not list "+name)

	return ""
}

// initRun runs brrito init on a terminal of its own, as a person at a shell
// has one, types the answers, and returns what the terminal showed.
//
// script gives brrito the terminal. The questions are the plain ones, which
// read a line an answer: BRRITO_ACCESSIBLE=1 asks for them. The answers wait
// in the terminal until brrito reads each, so they are typed ahead.
func initRun(t *testing.T, instance *incus.Instance, answers ...string) string {
	t.Helper()

	typed := make([]string, 0, len(answers))
	for _, answer := range answers {
		typed = append(typed, "'"+answer+"'")
	}

	out := sh(t, instance, "printf '%s\\n' "+strings.Join(typed, " ")+" | script --quiet --return --command 'BRRITO_ACCESSIBLE=1 brrito init' /dev/null")

	// The answers pick the apps and the proxy, and init writes them to
	// brrito.toml as it installs them.
	usesFile(t, instance, desiredPath)

	// A terminal ends its lines with a carriage return and a line break,
	// and sh takes the last one off.
	return strings.ReplaceAll(out, "\r", "") + "\n"
}

// initListed returns the names of the instances the machine has.
func initListed(t *testing.T, instance *incus.Instance) []string {
	t.Helper()

	var list []instanceStatus
	require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "list", "--output=json")), &list))

	names := make([]string, 0, len(list))
	for _, status := range list {
		names = append(names, status.Name)
	}

	slices.Sort(names)

	return names
}

// assertSettled checks that the file init left is the one brrito apply
// reaches: an apply of it plans nothing, changes nothing, and leaves the
// file as it is, given as another file too.
func assertSettled(t *testing.T, instance *incus.Instance, want string, names ...string) {
	t.Helper()

	assert.Equal(t, want, sh(t, instance, "cat "+desiredPath))
	assert.Equal(t, "root 600", sh(t, instance, "stat --format='%U %a' "+desiredPath))

	sh(t, instance, "cp "+desiredPath+" /root/brrito.toml")

	for _, args := range [][]string{{"apply", "--dry-run"}, {"apply"}, {"apply", "--config", "/root/brrito.toml"}} {
		out := brrito(t, instance, args...)

		for _, name := range names {
			assert.Regexp(t, `(?m)^\S*`+name+`( \S+)? is up to date$`, out, "%s after brrito %s", name, strings.Join(args, " "))
		}

		assert.NotContains(t, out, "is installed", "brrito %s", strings.Join(args, " "))
		assert.NotContains(t, out, "remove", "brrito %s", strings.Join(args, " "))
	}

	assert.Equal(t, want, sh(t, instance, "cat "+desiredPath))
	assert.Equal(t, names, initListed(t, instance))
}

// TestInit sets a machine up through the questions of brrito init, as a
// person at a terminal does: qui behind nginx with no domain. A second run
// finds both checked and filled in, adds autobrr and takes qui away. A
// third picks Caddy, which takes the place of nginx.
func TestInit(t *testing.T) {
	uses(t, "qui", "nginx", "autobrr", "caddy")
	t.Parallel()

	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	step(t, "no_terminal", func(t *testing.T) {
		// A provisioning run has no terminal, and brrito apply --config is
		// its way in.
		res, err := instance.Exec(t.Context(), "bash", "-c", "setsid --wait brrito init </dev/null")
		require.Error(t, err)
		assert.Equal(t, 2, res.ExitCode)
		assert.Contains(t, res.Stderr, "brrito init asks its questions on a terminal")
		assert.Contains(t, res.Stderr, "brrito apply --config")

		sh(t, instance, "! test -e "+desiredPath)
	})

	var password string

	step(t, "first_run", func(t *testing.T) {
		out := initRun(t, instance,
			owner,                       // the owner: nobody ran sudo, so there is none to offer
			initApp(t, "qui"), initDone, // qui
			initEnter, // behind nginx, the first proxy, and the default for an app with a route
			initEnter, // the login's user, brrito
			initEnter, // no domain, so no email is asked for
			initEnter, // apply
		)

		assert.Contains(t, out, "Which user should the apps run as? ")
		assert.Contains(t, out, "Which proxy should the apps go behind? [nginx] ")
		assert.Contains(t, out, "1. nginx  Web server and reverse proxy\n2. caddy  Web server and reverse proxy that gets its own certificates\n3. none   No proxy: each app answers on its own port\n")
		assert.Contains(t, out, "nginx: user [brrito] ")
		assert.Contains(t, out, "nginx: domain [none] ")
		assert.NotContains(t, out, "nginx: email")
		assert.NotContains(t, out, "libtorrent", "qBittorrent is not checked")

		// The file and the plan come ahead of the question, and the apply
		// after it.
		assert.Less(t, strings.Index(out, "An apply of it:"), strings.Index(out, "Apply? [Y/n] "))
		assert.Less(t, strings.Index(out, "Apply? [Y/n] "), strings.Index(out, "nginx is installed\n"))
		assert.Regexp(t, `(?m)^`+owner+`/qui \S+ is installed$`, out)

		// It ends with where qui is, at the machine's address, and what
		// prints the secrets.
		match := regexp.MustCompile(`(?m)^qui is at http://(\S+)/qui/$`).FindStringSubmatch(out)
		if assert.NotNil(t, match, out) {
			address, err := netip.ParseAddr(strings.Trim(match[1], "[]"))
			require.NoError(t, err)
			assert.False(t, address.IsLoopback() || address.IsUnspecified(), match[1])
		}

		assert.Contains(t, out, "nginx asks for a login ahead of each app, as the user brrito\n")
		assert.Contains(t, out, "brrito secret nginx prints its password\n")
		assert.Contains(t, out, "brrito secret qui prints its session_secret\n")

		password = proxyPassword(t, instance)
		assertBehindLogin(t, instance, routeGet, password, "qui")
	})

	step(t, "first_file", func(t *testing.T) {
		// An answer that confirms a default sets nothing.
		assertSettled(t, instance, `# The instances brrito keeps on this machine, which brrito apply makes it match.
# brrito init, brrito install and brrito remove write it again when they change it, and drop comments.

schema = 1

[[instance]]
recipe = 'qui'
owner = '`+owner+`'

[[instance]]
recipe = 'nginx'`, "nginx", "qui")
	})

	step(t, "second_run", func(t *testing.T) {
		out := initRun(t, instance,
			initEnter,                                          // the owner the file has
			initApp(t, "autobrr"), initApp(t, "qui"), initDone, // autobrr on, qui off
			initEnter, // nginx stays
			initEnter, // as does its user
			initEnter, // and no domain
			"y",       // apply, which with a remove in it takes a yes
		)

		// What is there comes filled in and checked.
		assert.Contains(t, out, "Which user should the apps run as? ["+owner+"] ")
		assert.Regexp(t, `(?m)^`+initApp(t, "qui")+`\. ✓ +qui `, out)
		assert.Contains(t, out, "An app you uncheck is removed. Its config and data stay.\n")

		assert.Contains(t, out, "remove "+owner+"/qui\n")
		assert.Contains(t, out, "Apply, and remove "+owner+"/qui? [y/N] ")
		assert.Regexp(t, `(?m)^`+owner+`/autobrr \S+ is installed$`, out)
		assert.Contains(t, out, owner+"/qui is removed\n")
		assert.Regexp(t, `(?m)^autobrr is at http://\S+/autobrr/$`, out)
		assert.NotContains(t, out, "qui is at")

		// The login of nginx is the one it had.
		assert.Equal(t, password, proxyPassword(t, instance))
		assertBehindLogin(t, instance, routeGet, password, "autobrr")
		routeSettled(t, instance, routeGet, "/qui/", 404)

		// The remove keeps what qui had.
		sh(t, instance, "test -e "+quiConfig+"/config.toml")
	})

	step(t, "second_file", func(t *testing.T) {
		assertSettled(t, instance, `# The instances brrito keeps on this machine, which brrito apply makes it match.
# brrito init, brrito install and brrito remove write it again when they change it, and drop comments.

schema = 1

[[instance]]
recipe = 'nginx'

[[instance]]
recipe = 'autobrr'
owner = '`+owner+`'`, "autobrr", "nginx")
	})

	step(t, "another_proxy", func(t *testing.T) {
		out := initRun(t, instance,
			initEnter, // the owner
			initDone,  // autobrr stays
			initCaddy, // in place of nginx
			initEnter, // the login's user, which nginx had too
			initEnter, // no domain
			"y",       // apply, and remove nginx
		)

		// The question says what picking another proxy does.
		assert.Contains(t, out, "Another one takes the place of nginx, which is removed.\n")
		assert.Contains(t, out, "Which proxy should the apps go behind? [nginx] ")
		assert.Contains(t, out, "caddy: user [brrito] ")
		assert.Contains(t, out, "Apply, and remove nginx? [y/N] ")

		// nginx goes before Caddy comes: the two take the same port.
		removed := strings.Index(out, "nginx is removed\n")
		installed := regexp.MustCompile(`(?m)^caddy \S+ is installed$`).FindStringIndex(out)

		require.GreaterOrEqual(t, removed, 0, out)
		require.NotNil(t, installed, out)
		assert.Less(t, removed, installed[0])

		assert.Regexp(t, `(?m)^autobrr is at http://\S+/autobrr/$`, out)
		assert.Contains(t, out, "caddy asks for a login ahead of each app, as the user brrito\n")
		assert.Contains(t, out, "brrito secret caddy prints its password\n")

		// The login is Caddy's own.
		assert.NotEqual(t, password, behindCaddy.password(t, instance))
		assertBehindLogin(t, instance, routeGet, behindCaddy.password(t, instance), "autobrr")
		behindCaddy.assertRuns(t, instance)
	})

	step(t, "third_file", func(t *testing.T) {
		assertSettled(t, instance, `# The instances brrito keeps on this machine, which brrito apply makes it match.
# brrito init, brrito install and brrito remove write it again when they change it, and drop comments.

schema = 1

[[instance]]
recipe = 'autobrr'
owner = '`+owner+`'

[[instance]]
recipe = 'caddy'`, "autobrr", "caddy")
	})

	step(t, "no_to_a_remove", func(t *testing.T) {
		// Enter alone at a question that names a remove says no.
		out := initRun(t, instance, initEnter, initApp(t, "autobrr"), initDone, initEnter, initEnter, initEnter, initEnter)

		assert.Contains(t, out, "Which proxy should the apps go behind? [caddy] ")
		assert.Contains(t, out, "Apply, and remove "+owner+"/autobrr? [y/N] ")
		assert.Contains(t, out, "Nothing was changed.\n")
		assert.Equal(t, []string{"autobrr", "caddy"}, initListed(t, instance))
	})
}
