package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The answers of the questions, as a person types them. The catalog of
// newInitApp lists its apps as 1 demo, 2 keeper, 3 routed and 4 torrent.
const (
	enter = ""
	// done ends the list of apps.
	done = "0"
	// The proxies, as the question numbers them.
	pickShield = "1"
	pickCaddy  = "2"
	pickNone   = "3"
)

// newInitApp returns the app on a terminal, with the plain questions, which
// read a line an answer. Its catalog is laid out as the shipped one is: apps
// with and without a route, one with a variant, one with secrets, and two
// proxies that can serve https: the shield, from a package, and Caddy, which
// brrito downloads. They are listed as 1 shield, 2 caddy and 3 none. ze0s ran
// sudo.
func newInitApp(t *testing.T) (*app, *host.Fake) {
	t.Helper()

	a, f := newTestApp(t, "demo", "keeper", "routed", "torrent", "shield", "caddy")
	a.sudoUser = "ze0s"
	a.environ = []string{accessibleEnv + "=1"}
	a.terminal = func(io.Reader, io.Writer) bool { return true }

	return a, f
}

// answers is what a person types, a line an answer. The reader hands out
// all of it at once, as a pipe would and a terminal would not.
func answers(lines ...string) io.Reader {
	return strings.NewReader(strings.Join(lines, "\n") + "\n")
}

// runInit runs brrito init with what a person types and returns what it
// printed.
func runInit(t *testing.T, a *app, in io.Reader, args ...string) (string, error) {
	t.Helper()

	return runInitContext(t.Context(), a, in, args...)
}

func runInitContext(ctx context.Context, a *app, in io.Reader, args ...string) (string, error) {
	var out bytes.Buffer

	command := newRootCommand(a)
	command.SetIn(in)
	command.SetOut(&out)
	command.SetErr(io.Discard)
	command.SetArgs(append([]string{"init"}, args...))

	err := execute(ctx, command)

	return out.String(), err
}

// firstRun sets a bare machine up with the routed app and the torrent
// client, on libtorrent 1.2, behind the proxy with no domain.
func firstRun(t *testing.T, a *app) string {
	t.Helper()

	out, err := runInit(t, a, answers(enter, "3", "4", done, enter, enter, enter, "1", enter))
	require.NoError(t, err)

	return out
}

func TestInit_FirstRun(t *testing.T) {
	a, f := newInitApp(t)

	out, err := runInit(t, a, answers(
		enter,          // the owner, who ran sudo
		"3", "4", done, // routed and torrent
		enter,            // behind the shield, which is the default with a route
		enter,            // the login's user
		testDomain,       // the domain
		"me@example.com", // the email, asked since there is a domain
		"1",              // libtorrent 1.2
		enter,            // apply
	))
	require.NoError(t, err)

	want := []desired.Instance{
		{Recipe: "routed", Owner: "ze0s"},
		{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.2"}},
		{Recipe: "shield", Set: map[string]string{"domain": testDomain, "email": "me@example.com"}},
	}
	assert.Equal(t, want, readDesired(t, f))
	assert.Equal(t, []string{"shield", "routed", "torrent"}, listed(t, a))

	// The questions come from the recipes: the owner brrito found, each app
	// with what it is, the inputs the proxy marks with their descriptions,
	// and the variant with its values.
	assert.IsIncreasing(t, order(t, out,
		"The user has to be there already: brrito makes none.\nWhich user should the apps run as? [ze0s] ",
		"Which apps should ze0s have? ",
		"1.   demo     A demo app\n",
		"4.   torrent  A torrent client built against two libtorrent lines\n",
		"A proxy serves every app under one address, each at /<app>/, with one login in front of them.\nWhich proxy should the apps go behind? [shield] \n",
		"1. shield  The proxy in front of the apps\n2. caddy   The proxy that gets its own certificates\n3. none    No proxy: each app answers on its own port\n",
		"User of the login in front of the apps\nshield: user [brrito] ",
		"Name the machine is reached by. With one, the apps are served over https\nshield: domain [none] ",
		"Address the certificate authority may write to\nshield: email [none] ",
		"torrent: libtorrent [2.1] \n1. 1.2\n2. 2.1\n",
	))

	// Then the file as brrito writes it, the plan as a dry run prints it, the
	// question, and the apply.
	file := readFile(t, f, desiredPath)
	assert.IsIncreasing(t, order(t, out,
		desiredPath+":\n\n"+file+"\n",
		"An apply of it:\n\nze0s/torrent 5.3.0 libtorrent=1.2\n  create artifact ",
		"shield\n  create file ",
		"  create certificate "+testDomain+"\n",
		"ze0s/routed 2.0.0\n  create artifact ",
		"  create proxy_file "+testRoute+"\n\nApply? [Y/n] ",
		"ze0s/torrent 5.3.0 libtorrent=1.2 is installed\n",
		"shield is installed\n",
		"ze0s/routed 2.0.0 is installed\n",
	))
	assert.NotContains(t, out, "Kept as they are")
	assert.NotContains(t, out, "\x1b", "the plain questions carry no styling where the output is no terminal")

	// It ends with where each app is, and the commands that print the
	// secrets. The apply itself says neither.
	assert.True(t, strings.HasSuffix(out, `ze0s/routed 2.0.0 is installed

routed is at https://box.example.com/routed/
shield asks for a login ahead of each app, as the user brrito
brrito secret shield prints its password
`), out)
	assert.Equal(t, 1, strings.Count(out, "brrito secret shield"))
	assert.NotContains(t, out, "is served at")

	// It is the file brrito apply reaches, so an apply after it has nothing
	// to do, and leaves the file as it is.
	assert.Equal(t, "ze0s/torrent 5.3.0 libtorrent=1.2 is up to date\nshield is up to date\nze0s/routed 2.0.0 is up to date\n", mustRun(t, a, "apply", "--dry-run"))
	mustRun(t, a, "apply")
	assert.Equal(t, file, readFile(t, f, desiredPath))
}

// Without a domain there is no email to ask for, and an answer that only
// confirms a default sets nothing in the file.
func TestInit_FirstRun_Defaults(t *testing.T) {
	a, f := newInitApp(t)

	out, err := runInit(t, a, answers(enter, "1", "3", "4", done, enter, enter, enter, enter, enter))
	require.NoError(t, err)

	assert.Equal(t, []desired.Instance{
		{Recipe: "demo", Owner: "ze0s"},
		{Recipe: "routed", Owner: "ze0s"},
		{Recipe: "torrent", Owner: "ze0s"},
		{Recipe: "shield"},
	}, readDesired(t, f))
	assert.NotContains(t, out, "shield: email")

	// An app with a route is at the machine's address, and one with none
	// on its own port.
	assert.True(t, strings.HasSuffix(out, `
demo is at http://127.0.0.1:7474/, on this machine
routed is at http://192.0.2.10/routed/
shield asks for a login ahead of each app, as the user brrito
brrito secret shield prints its password
`), out)
}

func TestInit_AddsApp(t *testing.T) {
	a, f := newInitApp(t)
	firstRun(t, a)

	before := readDesired(t, f)

	// What is there comes checked and filled in, so enter keeps it.
	out, err := runInit(t, a, answers(enter, "2", done, enter, enter, enter, enter, enter))
	require.NoError(t, err)

	assert.IsIncreasing(t, order(t, out,
		"1.   demo     A demo app\n2.   keeper   An app with a password and a token\n3. ✓ routed   A demo app\n4. ✓ torrent  ",
		"with one login in front of them. Another one takes the place of shield, which is removed.\nWhich proxy should the apps go behind? [shield] ",
		"shield: user [brrito] ",
		"shield: domain [none] ",
		"torrent: libtorrent [1.2] ",
		"ze0s/torrent 5.3.0 libtorrent=1.2 is up to date\nshield is up to date\nze0s/routed 2.0.0 is up to date\nze0s/keeper 2.0.0\n  create ",
		"Apply? [Y/n] ",
		"ze0s/keeper 2.0.0 is installed\n",
		"brrito secret keeper prints its password and token\n",
	))

	// The new entry goes after the ones that were there, which stay as
	// they were.
	assert.Equal(t, append(before, desired.Instance{Recipe: "keeper", Owner: "ze0s"}), readDesired(t, f))
	assert.Equal(t, []string{"shield", "keeper", "routed", "torrent"}, listed(t, a))
}

// An answer that differs from what the instance has goes into its entry,
// and an empty value takes a line of its own to give.
func TestInit_ChangesAnswers(t *testing.T) {
	a, f := newInitApp(t)

	// The torrent client has no route, so the proxy has to be picked.
	_, err := runInit(t, a, answers(enter, "4", done, pickShield, enter, testDomain, "me@example.com", "1", enter))
	require.NoError(t, err)

	out, err := runInit(t, a, answers(enter, done, enter, "admin", noneAnswer, "2", enter))
	require.NoError(t, err)

	assert.Contains(t, out, "shield: domain ["+testDomain+", - for none] ")
	assert.NotContains(t, out, "shield: email", "there is no domain any more")

	// The domain is set to nothing: left out, the instance would keep the
	// one state records. The email was not asked for, and stays.
	assert.Equal(t, []desired.Instance{
		{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "2.1"}},
		{Recipe: "shield", Set: map[string]string{"user": "admin", "domain": "", "email": "me@example.com"}},
	}, readDesired(t, f))

	assert.Contains(t, out, "shield asks for a login ahead of each app, as the user admin\n")
	assert.Equal(t, "ze0s/torrent 5.3.0 libtorrent=2.1 is up to date\nshield is up to date\n", mustRun(t, a, "apply", "--dry-run"))
}

func TestInit_Unchecks(t *testing.T) {
	a, f := newInitApp(t)
	firstRun(t, a)

	before := readFile(t, f, desiredPath)

	// The question names the remove, and enter alone says no to it.
	out, err := runInit(t, a, answers(enter, "3", done, enter, enter, enter, enter, enter))
	require.NoError(t, err)

	assert.IsIncreasing(t, order(t, out,
		"An app you uncheck is removed. Its config and data stay.\nWhich apps should ze0s have? ",
		"remove ze0s/routed\n\nA remove keeps the config and data of the app.\nApply, and remove ze0s/routed? [y/N] ",
		"Nothing was changed.\n",
	))
	assert.Equal(t, before, readFile(t, f, desiredPath))
	assert.Equal(t, []string{"shield", "routed", "torrent"}, listed(t, a))

	out, err = runInit(t, a, answers(enter, "3", done, enter, enter, enter, enter, "y"))
	require.NoError(t, err)

	assert.Contains(t, out, "ze0s/routed is removed\n")
	assert.NotContains(t, out, "routed is at")
	assert.Equal(t, []string{"shield", "torrent"}, listed(t, a))
	assert.Equal(t, []desired.Instance{
		{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.2"}},
		{Recipe: "shield"},
	}, readDesired(t, f))

	// It is a remove without --purge.
	_, err = f.Stat(testHome + "/.config/routed/config.toml")
	require.NoError(t, err)
}

// No proxy on a machine that has one removes it, as any uncheck.
func TestInit_Unchecks_Proxy(t *testing.T) {
	a, f := newInitApp(t)
	firstRun(t, a)

	out, err := runInit(t, a, answers(enter, done, pickNone, enter, "y"))
	require.NoError(t, err)

	assert.IsIncreasing(t, order(t, out,
		"Apply, and remove shield? [y/N] ",
		"shield is removed\n",
		"routed is at http://127.0.0.1:7491/, on this machine\n",
	))
	assert.NotContains(t, out, "asks for a login")
	assert.Len(t, readDesired(t, f), 2)

	// A machine that has apps and no proxy said no before, so enter keeps
	// it that way.
	out, err = runInit(t, a, answers(enter, done, enter, enter))
	require.NoError(t, err)

	assert.Contains(t, out, "with one login in front of them.\nWhich proxy should the apps go behind? [none] ")
	assert.Contains(t, out, "Nothing to change.\n")
	assert.Equal(t, []string{"routed", "torrent"}, listed(t, a))
}

// Another proxy takes the place of the one the machine has. Its questions
// come filled in with what the first was told, the confirm names the
// remove, and the apps get their routes from the new one.
func TestInit_SwitchesProxy(t *testing.T) {
	a, f := newInitApp(t)

	_, err := runInit(t, a, answers(enter, "3", done, pickShield, "admin", testDomain, "me@example.com", enter))
	require.NoError(t, err)

	out, err := runInit(t, a, answers(
		enter, done,
		pickCaddy,
		enter, enter, enter, // the user, the domain and the email the shield had
		"y", // apply, and remove the shield
	))
	require.NoError(t, err)

	assert.IsIncreasing(t, order(t, out,
		"Which proxy should the apps go behind? [shield] ",
		"caddy: user [admin] ",
		"caddy: domain ["+testDomain+", - for none] ",
		"caddy: email [me@example.com, - for none] ",
		"\ncaddy 2.0.0\n  create file ",
		"  create user caddy\n",
		"  create proxy_file /etc/caddy/Caddyfile\n",
		"ze0s/routed 2.0.0\n",
		"  create proxy_file /etc/caddy/brrito/routes/routed.caddy\n",
		"remove shield\n\nA remove keeps the config and data of the app.\nApply, and remove shield? [y/N] ",
		// The shield goes first: the two take the same ports.
		"shield is removed\n",
		"caddy 2.0.0 is installed\n",
		"ze0s/routed 2.0.0 is installed\n",
		"routed is at https://"+testDomain+"/routed/\n",
		"caddy asks for a login ahead of each app, as the user admin\n",
		"brrito secret caddy prints its password\n",
	))
	assert.NotContains(t, out, "create certificate", "Caddy gets its own")

	assert.Equal(t, []desired.Instance{
		{Recipe: "routed", Owner: "ze0s"},
		{Recipe: "caddy", Set: map[string]string{"user": "admin", "domain": testDomain, "email": "me@example.com"}},
	}, readDesired(t, f))
	assert.Equal(t, []string{"caddy", "routed"}, listed(t, a))

	_, err = f.Stat(testRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)

	route := readFile(t, f, "/etc/caddy/brrito/routes/routed.caddy")
	assert.Contains(t, route, "reverse_proxy 127.0.0.1:7491 {")
	assert.Contains(t, readFile(t, f, "/etc/caddy/Caddyfile"), "\n"+testDomain+" {\n")

	// The machine is as the file says, and the next run asks about Caddy.
	assert.Equal(t, "caddy 2.0.0 is up to date\nze0s/routed 2.0.0 is up to date\n", mustRun(t, a, "apply", "--dry-run"))

	out, err = runInit(t, a, answers(enter, done, enter, enter, enter, enter))
	require.NoError(t, err)
	assert.Contains(t, out, "Another one takes the place of caddy, which is removed.\nWhich proxy should the apps go behind? [caddy] ")
	assert.Contains(t, out, "Nothing to change.\n")

	// And back, with a no at the confirm that leaves all of it.
	out, err = runInit(t, a, answers(enter, done, pickShield, enter, enter, enter, enter))
	require.NoError(t, err)
	assert.Contains(t, out, "Apply, and remove caddy? [y/N] ")
	assert.Contains(t, out, "Nothing was changed.\n")
	assert.Equal(t, []string{"caddy", "routed"}, listed(t, a))
}

// A file that names another proxy than the machine has is applied as init
// applies its own: the proxy that leaves goes ahead of the one that comes.
func TestApply_SwitchesProxy(t *testing.T) {
	a, f := newInitApp(t)
	firstRun(t, a)

	file := strings.Replace(readFile(t, f, desiredPath), "recipe = 'shield'", "recipe = 'caddy'", 1)
	require.Contains(t, file, "recipe = 'caddy'")
	writeDesired(t, f, desiredPath, file)

	out := mustRun(t, a, "apply", "--dry-run")
	assert.IsIncreasing(t, order(t, out,
		"caddy 2.0.0\n  create file ",
		"ze0s/routed 2.0.0\n",
		"  create proxy_file /etc/caddy/brrito/routes/routed.caddy\n",
		"  delete proxy_file "+testRoute+"\n",
		"remove shield\n",
	))
	assert.Equal(t, []string{"shield", "routed", "torrent"}, listed(t, a), "a dry run changes nothing")

	out = mustRun(t, a, "apply")
	assert.IsIncreasing(t, order(t, out,
		"shield is removed\n",
		"caddy 2.0.0 is installed\n",
		"ze0s/routed 2.0.0 is installed\n",
		"routed is served at /routed/\n",
	))
	assert.Equal(t, []string{"caddy", "routed", "torrent"}, listed(t, a))

	// A second proxy next to the first is refused, and the apply removes
	// nothing for it.
	writeDesired(t, f, desiredPath, file+"\n[[instance]]\nrecipe = \"shield\"\n")

	_, err := run(t, a, "apply")
	require.ErrorContains(t, err, "caddy is the proxy of this machine, and a machine has one: remove caddy before shield is installed")
	assert.Equal(t, []string{"caddy", "routed", "torrent"}, listed(t, a))
}

// A file that lists two proxies is refused by a dry run as it is by the
// apply, which installs the first and no second.
func TestApply_TwoProxies(t *testing.T) {
	a, f := newInitApp(t)
	writeDesired(t, f, "/root/both.toml", "schema = 1\n\n[[instance]]\nrecipe = \"shield\"\n\n[[instance]]\nrecipe = \"caddy\"\n")

	const refused = "shield is the proxy of this machine, and a machine has one: remove shield before caddy is installed, and brrito apply then routes the apps through caddy"

	out, err := run(t, a, "apply", "--dry-run", "--config", "/root/both.toml")
	require.EqualError(t, err, refused)
	assert.Equal(t, exitInvalid, exitCode(err))
	assert.Contains(t, out, "shield\n  create ", "the first is planned")
	assert.NotContains(t, out, "caddy 2.0.0")

	_, err = run(t, a, "apply", "--config", "/root/both.toml")
	require.EqualError(t, err, refused)
	assert.Equal(t, []string{"shield"}, listed(t, a))

	// With the first installed the dry run says the same.
	_, err = run(t, a, "apply", "--dry-run")
	require.EqualError(t, err, refused)
}

// A proxy the engine refuses takes the place of none. The apply plans it
// before it removes the one the machine has, and changes nothing.
func TestApply_SwitchesProxy_Refused(t *testing.T) {
	a, f := newInitApp(t)
	firstRun(t, a)

	before := readFile(t, f, desiredPath)
	route := readFile(t, f, testRoute)

	file := strings.Replace(before, "recipe = 'shield'", "recipe = 'caddy'\n\n[instance.set]\ndomain = 'Box.Example.com'", 1)
	require.Contains(t, file, "recipe = 'caddy'")
	writeDesired(t, f, "/root/next.toml", file)

	_, dry := run(t, a, "apply", "--dry-run", "--config", "/root/next.toml")
	require.ErrorContains(t, dry, "invalid domain 'Box.Example.com'")

	// The apply fails as the dry run did, on the same input.
	out, err := run(t, a, "apply", "--config", "/root/next.toml")
	require.ErrorContains(t, err, "invalid domain 'Box.Example.com'")
	require.ErrorContains(t, err, "kept shield, since caddy cannot take its place")
	assert.Equal(t, exitInvalid, exitCode(err))

	assert.NotContains(t, out, "is removed")
	assert.Equal(t, []string{"shield", "routed", "torrent"}, listed(t, a))
	assert.Equal(t, route, readFile(t, f, testRoute), "the apps keep their routes")
	assert.Equal(t, before, readFile(t, f, desiredPath), "the file that was refused is not written")
	assert.Equal(t, "ze0s/torrent 5.3.0 libtorrent=1.2 is up to date\nshield is up to date\nze0s/routed 2.0.0 is up to date\n", mustRun(t, a, "apply", "--dry-run"))
}

// init changes the owner's own apps under their recipe's name, and the
// proxy. Every other entry passes through as it is.
func TestInit_KeepsOthers(t *testing.T) {
	a, f := newInitApp(t)
	f.AddUser(host.User{Name: "bob", UID: 1001, GID: 1001, Home: "/home/bob"})
	require.NoError(t, f.MkdirAll("/home/bob", 0o755))

	archive := testArchive(t)
	hash := sha256.Sum256(archive)

	require.NoError(t, f.MkdirAll("/root", 0o700))
	require.NoError(t, f.WriteFile("/root/torrent", archive, 0o600))

	mustRun(t, a, "install", "demo", "--owner=ze0s", "--version=2.0.0", "--set=port=7474")
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second")
	mustRun(t, a, "install", "keeper", "--owner=bob")
	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--version=5.3.1-own", "--url=/root/torrent", "--sha256="+hex.EncodeToString(hash[:]))

	before := readDesired(t, f)
	require.Len(t, before, 4)

	// Another owner's app and a build from a url hold their names, so
	// neither recipe is offered.
	out, err := runInit(t, a, answers(enter, "2", done, pickNone, enter))
	require.NoError(t, err)

	assert.Contains(t, out, "1. ✓ demo    A demo app\n2.   routed  A demo app\n0.   Confirm selection\n")
	assert.NotContains(t, out, "keeper   An app")
	assert.NotContains(t, out, "torrent: libtorrent")
	assert.Contains(t, out, "\nKept as they are: ze0s/second, bob/keeper, ze0s/torrent\n")

	// The owner's own entry keeps what init does not ask for: its version
	// and its port.
	assert.Equal(t, append(before, desired.Instance{Recipe: "routed", Owner: "ze0s"}), readDesired(t, f))
	assert.Equal(t, []string{"keeper", "demo", "routed", "second", "torrent"}, listed(t, a))

	// A file the answers leave as it was is not written, and keeps its
	// comments.
	commented := "# kept by hand\n" + readFile(t, f, desiredPath)
	writeDesired(t, f, desiredPath, commented)

	out, err = runInit(t, a, answers(enter, done, enter))
	require.NoError(t, err)

	assert.Contains(t, out, "Nothing to change.\n")
	assert.NotContains(t, out, "Apply?")
	assert.Equal(t, commented, readFile(t, f, desiredPath))
}

// A machine an earlier brrito set up has no file. The questions start from
// what is installed, and the apply writes the file.
func TestInit_FromState(t *testing.T) {
	a, f := newInitApp(t)

	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--set=libtorrent=1.2")
	require.NoError(t, f.Remove(desiredPath))

	out, err := runInit(t, a, answers(enter, done, enter, enter, enter))
	require.NoError(t, err)

	// Nothing changes but the file, which is reason enough to ask.
	assert.IsIncreasing(t, order(t, out,
		"4. ✓ torrent  ",
		"torrent: libtorrent [1.2] ",
	))

	// The torrent client has no web UI and no secret, so the end has
	// nothing to add.
	assert.True(t, strings.HasSuffix(out, "ze0s/torrent 5.3.0 libtorrent=1.2 is up to date\n\nApply? [Y/n] \n\nze0s/torrent 5.3.0 libtorrent=1.2 is up to date\n"), out)
	assert.Equal(t, []desired.Instance{{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.2"}}}, readDesired(t, f))
}

func TestInit_OwnerChange(t *testing.T) {
	a, f := newInitApp(t)
	f.AddUser(host.User{Name: "bob", UID: 1001, GID: 1001, Home: "/home/bob"})
	f.AddUser(host.User{Name: "root", UID: 0, GID: 0, Home: "/root"})

	// On a bare machine the owner is whoever the answer names, and the
	// form asks again for one the machine cannot run an app as.
	out, err := runInit(t, a, answers("nobody", "root", "bob", "1", done, enter), "--dry-run")
	require.NoError(t, err)

	assert.IsIncreasing(t, order(t, out,
		"this machine has no user nobody, and brrito makes none: add it first, as with adduser\n",
		"apps do not run as root\n",
		"Which apps should bob have? ",
		"bob/demo 2.0.0\n",
	))

	firstRun(t, a)

	before := readFile(t, f, desiredPath)

	// With apps on it, the owner is theirs, and another one is refused.
	out, err = runInit(t, a, answers("bob", "1", done, enter, enter, enter, enter, enter))
	require.EqualError(t, err, "this machine has apps of ze0s, and brrito init moves no app to another owner: remove them first with brrito remove, or edit /etc/brrito/brrito.toml")
	assert.Equal(t, exitInvalid, exitCode(err))
	assert.NotContains(t, out, "Which apps")

	assert.Equal(t, before, readFile(t, f, desiredPath))
	assert.Equal(t, []string{"shield", "routed", "torrent"}, listed(t, a))

	// The owner the file has comes ahead of whoever ran sudo.
	a.sudoUser = "bob"

	out, err = runInit(t, a, answers(enter, done, enter, enter, enter, enter))
	require.NoError(t, err)
	assert.Contains(t, out, "Which user should the apps run as? [ze0s] ")
	assert.Contains(t, out, "Nothing to change.\n")
}

// during runs fn when the reader is read, and holds no line itself: it
// stands for something that happens while a question waits for its answer.
type during struct {
	fn func()
}

func (d *during) Read([]byte) (int, error) {
	if d.fn != nil {
		d.fn()
		d.fn = nil
	}

	return 0, io.EOF
}

// The lock is not held while a person answers, so another brrito gets on.
// The apply then finds the file changed, and applies nothing.
func TestInit_FileChanged(t *testing.T) {
	for _, made := range []bool{false, true} {
		a, f := newInitApp(t)

		// With made the machine has an app and no file, and the questions
		// start from state.
		mustRun(t, a, "install", "torrent", "--owner=ze0s")

		if made {
			require.NoError(t, f.Remove(desiredPath))
		}

		// Another brrito installs an app while the last question waits.
		in := io.MultiReader(
			answers(enter, "1", done, enter, enter),
			&during{fn: func() { mustRun(t, a, "install", "keeper", "--owner=ze0s") }},
			answers("y"),
		)

		out, err := runInit(t, a, in)
		require.EqualError(t, err, "/etc/brrito/brrito.toml changed while brrito init asked its questions, so nothing was applied: run brrito init again")
		assert.Equal(t, exitFailed, exitCode(err))
		assert.Contains(t, out, "Apply? [Y/n] ")

		// What the other brrito did stands, and init's answers are gone.
		assert.Equal(t, []string{"keeper", "torrent"}, listed(t, a))
		assert.Equal(t, []desired.Instance{{Recipe: "torrent", Owner: "ze0s"}, {Recipe: "keeper", Owner: "ze0s"}}, readDesired(t, f))
	}
}

// The file lists an app the machine lacks, and the person unchecks it, so
// the plan removes nothing. Another brrito installs it from the same file
// while the last question waits. The file is unchanged, and the apply still
// refuses, since it would remove an instance the confirm never named.
func TestInit_StateChanged(t *testing.T) {
	a, f := newInitApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"keeper\"\nowner = \"ze0s\"\n")

	in := io.MultiReader(
		answers(enter, "2", done, enter),
		&during{fn: func() { mustRun(t, a, "apply") }},
		answers(enter),
	)

	out, err := runInit(t, a, in)
	require.EqualError(t, err, "the instances on this machine changed while brrito init asked its questions, so nothing was applied: run brrito init again")
	assert.Equal(t, exitFailed, exitCode(err))
	assert.Contains(t, out, "Apply? [Y/n] ")
	assert.NotContains(t, out, "ze0s/keeper is removed")

	assert.Equal(t, []string{"demo", "keeper"}, listed(t, a))
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}, {Recipe: "keeper", Owner: "ze0s"}}, readDesired(t, f))
}

// An answer that only drops an entry from the file is a change: init
// writes it, though the plan installs and removes nothing.
func TestInit_DropsUninstalled(t *testing.T) {
	a, f := newInitApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"keeper\"\nowner = \"ze0s\"\n")

	out, err := runInit(t, a, answers(enter, "2", done, enter, enter))
	require.NoError(t, err)
	assert.NotContains(t, out, "Nothing to change.")

	assert.Equal(t, []string{"demo"}, listed(t, a))
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}}, readDesired(t, f))
}

// A variant value the recipe no longer offers is offered all the same, as
// the default, so enter keeps the instance where it is.
func TestInit_VariantDropped(t *testing.T) {
	a, _ := newInitApp(t)

	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--set=libtorrent=1.2")

	e, err := a.engine()
	require.NoError(t, err)

	r, err := e.Recipe("torrent")
	require.NoError(t, err)

	variant := r.Variants["libtorrent"]
	variant.Values = []string{"2.1", "3.0"}
	r.Variants["libtorrent"] = variant

	out, err := runInit(t, a, answers(enter, done, enter, enter), "--dry-run")
	require.NoError(t, err, out)

	assert.Contains(t, out, "torrent: libtorrent [1.2] \n1. 1.2 (installed, no longer offered)\n2. 2.1\n3. 3.0\n")
	assert.Contains(t, out, "libtorrent = '1.2'")
	assert.NotContains(t, out, "libtorrent = '2.1'")
}

// The apply needs the lock, which it takes after the last answer.
func TestInit_Locked(t *testing.T) {
	a, f := newInitApp(t)
	require.NoError(t, f.MkdirAll(stateDir, 0o755))

	unlock, err := f.Lock(desiredLock)
	require.NoError(t, err)

	// A dry run takes no lock.
	out, err := runInit(t, a, answers(enter, "1", done, enter), "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, out, "ze0s/demo 2.0.0\n")

	out, err = runInit(t, a, answers(enter, "1", done, enter, enter))
	require.ErrorIs(t, err, host.ErrLocked)
	assert.Contains(t, out, "Apply? [Y/n] ")
	assert.Empty(t, listed(t, a))

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)

	require.NoError(t, unlock())
}

func TestInit_NoTerminal(t *testing.T) {
	a, f := newInitApp(t)
	a.terminal = func(io.Reader, io.Writer) bool { return false }

	out, err := runInit(t, a, answers(enter, "1", done, enter, enter, enter, enter))
	require.EqualError(t, err, "brrito init asks its questions on a terminal, and has none here: write the file and run brrito apply --config <file>")
	assert.Equal(t, exitInvalid, exitCode(err))
	assert.Empty(t, out)

	// With --yes too: it skips one question, and the others still need
	// their answers.
	_, err = runInit(t, a, answers(), "--yes")
	assert.Equal(t, exitInvalid, exitCode(err))

	// JSON is for a program, which has no answers to give.
	a.terminal = func(io.Reader, io.Writer) bool { return true }

	out, err = runInit(t, a, answers(), "--output=json")
	require.EqualError(t, err, "brrito init asks its questions of a person and prints no JSON: write the file and run brrito apply --config <file> --output json")
	assert.Equal(t, exitInvalid, exitCode(err))
	assert.Empty(t, out)

	assert.Empty(t, listed(t, a))

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// The real check: a file and a pipe are no terminal.
func TestIsTerminal(t *testing.T) {
	reader, writer := io.Pipe()
	assert.False(t, isTerminal(reader, writer))

	file, err := os.CreateTemp(t.TempDir(), "out")
	require.NoError(t, err)

	defer file.Close()

	assert.False(t, isTerminal(file, file))
}

func TestInit_DryRun(t *testing.T) {
	a, f := newInitApp(t)

	out, err := runInit(t, a, answers(enter, "3", done, enter, enter, enter), "--dry-run")
	require.NoError(t, err)

	// It shows the file and the plan, and asks nothing after them.
	assert.IsIncreasing(t, order(t, out,
		"recipe = 'routed'\nowner = 'ze0s'\n\n[[instance]]\nrecipe = 'shield'\n\nAn apply of it:\n\nshield\n  create ",
		"ze0s/routed 2.0.0\n",
	))
	assert.True(t, strings.HasSuffix(out, "  create proxy_file "+testRoute+"\n"), out)

	// A machine brrito never ran on stays as it was.
	_, err = f.Stat(stateDir)
	require.ErrorIs(t, err, fs.ErrNotExist)

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// --yes skips the last question, with a remove in it too, and no other.
func TestInit_Yes(t *testing.T) {
	a, _ := newInitApp(t)

	out, err := runInit(t, a, answers(enter, "3", "4", done, enter, enter, enter, "1"), "--yes")
	require.NoError(t, err)

	assert.Contains(t, out, "Which user should the apps run as? [ze0s] ")
	assert.NotContains(t, out, "Apply")
	assert.Equal(t, []string{"shield", "routed", "torrent"}, listed(t, a))

	out, err = runInit(t, a, answers(enter, "3", done, enter, enter, enter, enter), "-y")
	require.NoError(t, err)

	assert.Contains(t, out, "remove ze0s/routed\n")
	assert.Contains(t, out, "ze0s/routed is removed\n")
	assert.Equal(t, []string{"shield", "torrent"}, listed(t, a))
}

// An answer the recipe's own check refuses is asked for again, so a typo
// never gets as far as the apply.
func TestInit_ChecksAnswers(t *testing.T) {
	a, f := newInitApp(t)

	out, err := runInit(t, a, answers(
		enter, "3", done, enter,
		"a b", enter, // the login's user
		"Box.example.com", "192.0.2.1", testDomain, // the domain
		"Me <me@example.com>", "me@example.com", // the email
		enter,
	))
	require.NoError(t, err)

	assert.IsIncreasing(t, order(t, out,
		"invalid user 'a b' for the proxy's login",
		"invalid domain 'Box.example.com'",
		"invalid domain '192.0.2.1'",
		"invalid email 'Me <me@example.com>'",
		"Apply? [Y/n] ",
	))
	assert.Equal(t, desired.Instance{Recipe: "shield", Set: map[string]string{"domain": testDomain, "email": "me@example.com"}}, readDesired(t, f)[1])
}

// The plan runs the engine's checks on what the form could not check, and
// what it refuses stops init ahead of its last question.
func TestInit_PlanFails(t *testing.T) {
	a, f := newInitApp(t)
	f.AddUser(host.User{Name: "homeless", UID: 1002, GID: 1002, Home: "/"})

	out, err := runInit(t, a, answers("homeless", "1", done, enter))
	require.ErrorContains(t, err, "owner homeless has the home directory '/'")
	assert.Equal(t, exitInvalid, exitCode(err))
	assert.NotContains(t, out, "Apply")

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// The plain questions take the end of the input for an empty answer. An
// input that ends early must not say yes to what it never saw.
func TestInit_InputEnds(t *testing.T) {
	a, f := newInitApp(t)

	for n, in := range []io.Reader{
		// Ahead of the last question, whose default is yes.
		answers(enter, "1", done, enter),
		// In the list of apps, which asks again until it is ended.
		answers(enter, "1"),
		// At the first question.
		strings.NewReader(""),
	} {
		_, err := runInit(t, a, in)
		require.ErrorIs(t, err, errCanceled, n)
		require.EqualError(t, err, "the input ended before the last answer: nothing was changed", n)
		assert.Equal(t, exitFailed, exitCode(err))
	}

	// At a question that takes no empty answer, which asks again until it
	// has one.
	a.sudoUser = ""

	_, err := runInit(t, a, strings.NewReader(""))
	require.EqualError(t, err, "the input ended before the last answer: nothing was changed")

	a.sudoUser = "ze0s"

	// A last line with no line break at its end is an answer all the same.
	out, err := runInit(t, a, strings.NewReader("\n1\n0\n"+pickNone+"\nn"))
	require.NoError(t, err)
	assert.Contains(t, out, "Nothing was changed.\n")

	// An answer the choice of proxy refuses, and then the end of the input.
	_, err = runInit(t, a, strings.NewReader("\n1\n0\nn"))
	require.EqualError(t, err, "the input ended before the last answer: nothing was changed")

	assert.Empty(t, listed(t, a))

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// Ctrl-C ends the questions at once, though the read of the answer goes on.
func TestInit_Canceled(t *testing.T) {
	a, f := newInitApp(t)

	ctx, cancel := context.WithCancel(t.Context())

	// The answer never comes.
	reader, writer := io.Pipe()
	defer writer.Close()

	_, err := runInitContext(ctx, a, io.MultiReader(&during{fn: cancel}, reader))
	require.EqualError(t, err, "canceled: nothing was changed")
	require.ErrorIs(t, err, errCanceled)

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// The summary names an app at its route when brrito cannot tell the machine's
// address, and puts an IPv6 address between brackets.
func TestInit_Summary_Address(t *testing.T) {
	a, f := newInitApp(t)
	f.SetAddress("")

	assert.Contains(t, firstRun(t, a), "\nrouted is served at /routed/\nshield asks for a login")

	f.SetAddress("2001:db8::10")

	out, err := runInit(t, a, answers(enter, done, enter, enter, enter, enter))
	require.NoError(t, err)
	assert.Contains(t, out, "Nothing to change.\n\nrouted is at http://[2001:db8::10]/routed/\n")
}

func TestAccessible(t *testing.T) {
	for environ, want := range map[string]bool{
		"":                         false,
		"TERM=xterm":               false,
		"BRRITO_ACCESSIBLE=":       false,
		"BRRITO_ACCESSIBLE=0":      false,
		"BRRITO_ACCESSIBLE=false":  false,
		"BRRITO_ACCESSIBLE=1":      true,
		"BRRITO_ACCESSIBLE=true":   true,
		"XBRRITO_ACCESSIBLE=1":     false,
		"BRRITO_ACCESSIBLE_MODE=1": false,
	} {
		assert.Equal(t, want, accessible([]string{"HOME=/root", environ}), environ)
	}
}

// huh reads each plain answer through a buffer of its own, so the reader
// under it hands out a line a read, whatever it reads from.
func TestLineReader(t *testing.T) {
	r := &lineReader{r: strings.NewReader("ze0s\n\nlast")}
	buf := make([]byte, 64)

	for _, want := range []string{"ze0s\n", "\n"} {
		n, err := r.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, want, string(buf[:n]))
	}

	// The input ends in a line, so nothing was left unanswered. The line
	// gets the line break it lacks.
	n, err := r.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "last\n", string(buf[:n]))
	assert.False(t, r.starved)

	// The next read finds no line at all. It gets an empty one, which a
	// question checks as an answer, and the read after it the end.
	n, err = r.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "\n", string(buf[:n]))
	assert.True(t, r.starved)

	_, err = r.Read(buf)
	require.ErrorIs(t, err, io.EOF)
	assert.True(t, r.starved)

	// A buffer smaller than the line gets the line in parts.
	r = &lineReader{r: strings.NewReader("ze0s\n")}

	n, err = r.Read(buf[:3])
	require.NoError(t, err)
	assert.Equal(t, "ze0", string(buf[:n]))

	// A line that ends with the input and fills the buffer gets its line
	// break in the next read.
	r = &lineReader{r: strings.NewReader("ze0")}

	n, err = r.Read(buf[:3])
	require.NoError(t, err)
	assert.Equal(t, "ze0", string(buf[:n]))

	n, err = r.Read(buf[:3])
	require.NoError(t, err)
	assert.Equal(t, "\n", string(buf[:n]))
	assert.False(t, r.starved)

	// Another error than the end of the input ends the answers too.
	r = &lineReader{r: iotest.ErrReader(errors.New("gone"))}

	n, err = r.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "\n", string(buf[:n]))
	assert.True(t, r.starved)

	_, err = r.Read(buf)
	require.ErrorContains(t, err, "gone")
}
