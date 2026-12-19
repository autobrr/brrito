package recipetest

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// onlineTimeout covers a machine that has booted before its network is
	// up.
	onlineTimeout = 2 * time.Minute
	// loginTimeout covers a reload of the proxy, which returns before the
	// proxy has read its config.
	loginTimeout = 15 * time.Second
	// routeTimeout covers an app that the proxy's install restarted on its
	// base URL, which Sonarr takes a while to listen on again.
	routeTimeout = 2 * time.Minute
	// settleTimeout covers an app an undo started again, which the undo
	// does not wait for.
	settleTimeout = 2 * time.Minute

	desiredPath = "/etc/brrito/brrito.toml"

	// sqliteHeader is how every SQLite database starts.
	sqliteHeader = "SQLite format 3"

	// proxyUser is the user of the login a proxy puts in front of the apps.
	proxyUser = "brrito"
)

// prepare readies the machine: online, trusting what it downloads from, the
// owner made, and for an image what runs containers. It learns the
// release, the architecture and the pins, and skips a release the recipe,
// or what runs its containers, does not install on.
func (t *Test) prepare(ctx context.Context) (string, error) {
	if _, err := t.sh(ctx, `
for try in $(seq `+strconv.Itoa(int(onlineTimeout/time.Second))+`); do
	timeout 5 bash -c 'exec 3<>/dev/tcp/github.com/443' 2>/dev/null && exit 0
	sleep 1
done
echo 'the machine never reached github.com' >&2
exit 1
`); err != nil {
		return "", err
	}

	// A minimal image may come without the certificates a download is
	// checked against.
	if _, err := t.sh(ctx, "test -s /etc/ssl/certs/ca-certificates.crt || { apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install --yes ca-certificates; }"); err != nil {
		return "", err
	}

	facts, err := t.sh(ctx, `. /etc/os-release && echo "$ID-$VERSION_ID" && dpkg --print-architecture`)
	if err != nil {
		return "", err
	}

	t.release, t.arch, _ = strings.Cut(facts, "\n")

	if reason, ok := t.recipe.Unsupported[t.release]; ok {
		return "", skip("recipe %s does not install on %s: %s", t.recipe.Name, t.release, reason)
	}

	detail := t.release + " " + t.arch

	if !t.recipe.Machine() {
		home, err := t.sh(ctx, `id -u "$1" >/dev/null 2>&1 || useradd --create-home --shell /bin/bash "$1"; getent passwd "$1" | cut -d: -f6`, t.owner)
		if err != nil {
			return "", err
		}

		t.ownerHome = home
		detail += ", owner " + t.owner
	}

	switch t.source {
	case recipe.SourceImage:
		runtime, err := t.containerRuntime(ctx)
		if err != nil {
			return "", err
		}

		detail += ", " + runtime
	case recipe.SourceBuild:
		builder, err := t.builder(ctx)
		if err != nil {
			return "", err
		}

		detail += ", " + builder
	}

	if !t.recipe.Packaged() {
		pins := t.pins()
		if len(pins) == 0 {
			return "", errors.New("the lock of %s has no version of its %s source for %s", t.recipe.Name, t.source, t.arch)
		}

		t.newest = pins[0]
		if len(pins) > 1 {
			t.previous = pins[1]
		}
	}

	return detail, nil
}

// containerRuntime installs what runs containers, which the image source
// requires, and returns its name. A release it does not install on skips
// the test.
func (t *Test) containerRuntime(ctx context.Context) (string, error) {
	runtime := provider(t.catalog, recipe.CapabilityContainerRuntime)
	if runtime == nil {
		return "", errors.New("no recipe provides %s, which an image needs", recipe.CapabilityContainerRuntime)
	}

	if reason, ok := runtime.Unsupported[t.release]; ok {
		return "", skip("%s does not install on %s, so nothing runs the image: %s", runtime.Name, t.release, reason)
	}

	if _, err := t.run(ctx, t.installArgs(runtime, "")...); err != nil {
		return "", err
	}

	// Podman makes a lock under root's home at its first command, which is
	// none of an install's to leave or to take.
	if runtime.Name == "podman" {
		if _, err := t.sh(ctx, "podman info >/dev/null"); err != nil {
			return "", err
		}
	}

	return runtime.Name, nil
}

// builder readies the first of the recipe's builders that runs on the
// release, the one brrito picks, and returns which it is. The container
// builder needs what runs containers, which brrito does not install for a
// build. A release no builder runs on skips the test.
func (t *Test) builder(ctx context.Context) (string, error) {
	build := t.recipe.Source.Build
	reasons := make([]string, 0, len(build.Builders))

	for _, builder := range build.Builders {
		switch builder {
		case recipe.BuilderContainer:
			runtime := provider(t.catalog, recipe.CapabilityContainerRuntime)
			if runtime == nil {
				reasons = append(reasons, "the container builder needs "+recipe.CapabilityContainerRuntime+", which no recipe provides")

				continue
			}

			if reason, ok := runtime.Unsupported[t.release]; ok {
				reasons = append(reasons, "the container builder needs "+runtime.Name+", which does not install on "+t.release+": "+reason)

				continue
			}

			if _, err := t.containerRuntime(ctx); err != nil {
				return "", err
			}

			return "the container builder on " + runtime.Name, nil
		case recipe.BuilderHost:
			if reason, ok := build.Host.UnsupportedFor(t.release, t.variants()); ok {
				reasons = append(reasons, "the host builder does not run on "+t.release+": "+reason)

				continue
			}

			return "the host builder", nil
		}
	}

	return "", skip("no builder of %s runs on %s: %s", t.recipe.Name, t.release, strings.Join(reasons, "; "))
}

// install installs what the recipe requires, from the first recipe of the
// catalog that provides it, then the recipe from its previous pin, or its
// newest when the lock has one version.
func (t *Test) install(ctx context.Context) (string, error) {
	var required []string

	for _, capability := range t.recipe.RequiresFor(t.source) {
		// The machine step installed it.
		if capability == recipe.CapabilityContainerRuntime && t.source == recipe.SourceImage {
			continue
		}

		p := provider(t.catalog, capability)
		if p == nil {
			return "", errors.New("recipe %s requires %s, which no recipe provides", t.recipe.Name, capability)
		}

		if _, err := t.run(ctx, t.installArgs(p, "")...); err != nil {
			return "", err
		}

		if p.Proxy != nil {
			t.proxy = p.Name
		}

		required = append(required, p.Name)
	}

	before, err := t.files(ctx)
	if err != nil {
		return "", err
	}

	t.before = before

	// The pin of the install holds the app on the version before, for the
	// upgrade step to move it.
	version := cmp.Or(t.previous, t.newest)

	var more []string
	if t.previous != "" {
		more = []string{"--version", t.previous}
	}

	if _, err := t.run(ctx, t.installArgs(t.recipe, t.source, more...)...); err != nil {
		return "", err
	}

	if _, err := t.up(ctx, version); err != nil {
		return "", err
	}

	detail := t.recipe.Name
	if version != "" {
		detail += " " + version
	}

	detail += " from " + t.source

	if len(required) > 0 {
		detail += ", after " + strings.Join(required, ", ")
	}

	return detail, nil
}

// upgrade moves the app from its previous pin to the newest. The pin of
// the install holds it first, as brrito upgrade has to say, and an install
// of the newest pin lets it move. From its image, a registry that cannot be
// reached leaves it as it runs. From its download, an app with data is put
// back, data and all, when the next build fails.
func (t *Test) upgrade(ctx context.Context) (string, error) {
	switch {
	case t.recipe.Packaged():
		return "", skip("apt picks the version of a package")
	case t.previous == "":
		return "", skip("the lock has one version of the %s source for %s, so there is nothing to move from", t.source, t.arch)
	}

	if err := t.held(ctx); err != nil {
		return "", err
	}

	var also []string

	if t.source == recipe.SourceImage {
		if err := t.unreachable(ctx); err != nil {
			return "", err
		}

		also = append(also, "an unreachable registry left it as it ran")
	}

	if err := t.moved(ctx); err != nil {
		return "", err
	}

	// An image is the lock's to name, so there is no build of one's own to
	// fail the next upgrade with.
	if t.recipe.Data != nil && t.source == recipe.SourcePrebuilt && !t.recipe.Machine() {
		if err := t.undoKeepsData(ctx); err != nil {
			return "", err
		}

		also = append(also, "a failed build was undone with its data")
	}

	detail := t.previous + " to " + t.newest
	if len(also) > 0 {
		detail += ", and " + strings.Join(also, ", ")
	}

	return detail, nil
}

// held checks that the pin of the install holds the app, as brrito upgrade
// has to say, and lets go of it with an install of the newest, which moves
// nothing itself.
func (t *Test) held(ctx context.Context) error {
	key := t.key()

	out, err := t.run(ctx, "upgrade", t.recipe.Name)
	if err != nil {
		return err
	}

	if held := key + " is held from " + t.newest + " by its version in " + desiredPath + "\n"; !strings.Contains(out, held) {
		return errors.New("brrito upgrade did not say the pin of the install holds %s:\n%s", key, out)
	}

	if !strings.Contains(out, key+" is up to date on "+t.previous+"\n") {
		return errors.New("brrito upgrade did not keep %s on %s:\n%s", key, t.previous, out)
	}

	if _, err := t.run(ctx, t.installArgs(t.recipe, "", "--version", recipe.Latest)...); err != nil {
		return err
	}

	_, err = t.up(ctx, t.previous)

	return err
}

// moved runs the upgrade that moves the app to the newest pin, which keeps
// its data when the recipe has some, and leaves nothing to repair and
// nothing to upgrade after it.
func (t *Test) moved(ctx context.Context) error {
	key := t.key()
	dir := t.instanceDir()

	out, err := t.run(ctx, "upgrade", t.recipe.Name)
	if err != nil {
		return err
	}

	if moved := key + " is moved from " + t.previous + " to " + t.newest + "\n"; !strings.Contains(out, moved) {
		return errors.New("brrito upgrade did not move %s from %s to %s:\n%s", key, t.previous, t.newest, out)
	}

	if kept := strings.Contains(out, "keep data "+dir+"/data\n"); kept != (t.recipe.Data != nil) {
		return errors.New("brrito upgrade kept data: %t, where the recipe has [data]: %t:\n%s", kept, t.recipe.Data != nil, out)
	}

	if _, err := t.up(ctx, t.newest); err != nil {
		return err
	}

	// Neither the copy of the data nor the journal outlives the upgrade.
	if err := t.noCopy(ctx, "upgrade"); err != nil {
		return err
	}

	if err := t.rendered(ctx); err != nil {
		return err
	}

	if _, err := t.run(ctx, "doctor", t.recipe.Name); err != nil {
		return err
	}

	out, err = t.run(ctx, "upgrade", t.recipe.Name)
	if err != nil {
		return err
	}

	if !strings.Contains(out, key+" is up to date on "+t.newest+"\n") {
		return errors.New("a second brrito upgrade did not find %s up to date:\n%s", key, out)
	}

	return nil
}

// rendered checks that the state of the instance names the recipe that
// rendered the new version, and where its lock came from.
func (t *Test) rendered(ctx context.Context) error {
	out, err := t.sh(ctx, `cat "$1/state.json"`, t.instanceDir())
	if err != nil {
		return err
	}

	var recorded state.Instance
	if err := json.Unmarshal([]byte(out), &recorded); err != nil {
		return errors.Wrap(err, "could not read the state of %s", t.recipe.Name)
	}

	switch {
	case recorded.RecipeDigest != t.recipe.Digest:
		return errors.New("the state of %s names recipe %s, where the test has %s", t.recipe.Name, recorded.RecipeDigest, t.recipe.Digest)
	case recorded.LockOrigin != t.recipe.Lock.Origin:
		return errors.New("the state of %s names lock origin '%s', where the test has '%s'", t.recipe.Name, recorded.LockOrigin, t.recipe.Lock.Origin)
	}

	return nil
}

// noCopy checks that what did the change left neither its copy of the data
// nor its journal in the instance's directory.
func (t *Test) noCopy(ctx context.Context, what string) error {
	_, err := t.sh(ctx, `[ ! -e "$1/data" ] && [ ! -e "$1/journal.json" ] || { echo "the $2 left its data copy or its journal in $1" >&2; exit 1; }`, t.instanceDir(), what)

	return err
}

// unreachable runs an upgrade while the registry of the image cannot be
// reached. The upgrade fails on the pull, which comes before anything of
// the instance is touched, so the app runs on as it did.
func (t *Test) unreachable(ctx context.Context) error {
	registry, _, _ := strings.Cut(t.recipe.Source.Image.Image, "/")

	st, err := t.status(ctx)
	if err != nil {
		return err
	}

	invocation := func() (string, error) {
		return t.sh(ctx, `systemctl show "$1" --property=InvocationID --value`, st.Unit)
	}

	run, err := invocation()
	if err != nil {
		return err
	}

	if _, err := t.sh(ctx, `cp --preserve /etc/hosts /root/hosts && echo "127.0.0.1 $1" >>/etc/hosts`, registry); err != nil {
		return err
	}

	code, out, err := t.try(ctx, "upgrade", t.recipe.Name)

	if _, restore := t.sh(ctx, "cp --preserve /root/hosts /etc/hosts && rm /root/hosts"); restore != nil {
		return restore
	}

	switch {
	case err != nil:
		return err
	case code != 1:
		return errors.New("brrito upgrade exited %d with %s unreachable, where it has to fail:\n%s", code, registry, out)
	case !strings.Contains(out, "could not pull image"):
		return errors.New("brrito upgrade failed with %s unreachable, but not on the pull:\n%s", registry, out)
	}

	if again, err := invocation(); err != nil {
		return err
	} else if again != run {
		return errors.New("a failed pull from %s restarted the app", registry)
	}

	if _, err := t.up(ctx, t.previous); err != nil {
		return err
	}

	_, err = t.run(ctx, "doctor", t.recipe.Name)

	return err
}

// undoKeepsData installs a build of the app whose program ruins the app's
// first data file and exits, as a release that fails after it began to
// migrate. The install fails, and the undo puts the app back on the
// version before with the data as it was.
func (t *Test) undoKeepsData(ctx context.Context) error {
	data := strings.Replace(t.recipe.Data.Files[0], "{{"+recipe.VarConfigDir+"}}", t.configDir(), 1)

	kept, err := t.sh(ctx, `head --bytes 15 "$1"`, data)
	if err != nil {
		return err
	}

	// A database is SQLite's, and anything else is JSON, as Transmission's
	// settings are. Anything else is not what the app made.
	if strings.HasSuffix(data, ".db") && kept != sqliteHeader || !strings.HasSuffix(data, ".db") && !strings.HasPrefix(kept, "{") {
		return errors.New("%s is not what the app makes: '%s'", data, kept)
	}

	if err := t.failedInstall(ctx, data); err != nil {
		return err
	}

	// The app is back on the version before, on the data as it was. Data
	// that was still the ruined file would keep the app down.
	if again, err := t.sh(ctx, `head --bytes 15 "$1"`, data); err != nil {
		return err
	} else if again != kept {
		return errors.New("the undo left %s as '%s', where it was '%s'", data, again, kept)
	}

	if err := t.noCopy(ctx, "undo"); err != nil {
		return err
	}

	if err := t.settled(ctx); err != nil {
		return err
	}

	if _, err := t.up(ctx, t.newest); err != nil {
		return err
	}

	_, err = t.run(ctx, "doctor", t.recipe.Name)

	return err
}

// failedInstall installs a build whose program ruins data and exits, which
// fails and is undone with the data kept.
func (t *Test) failedInstall(ctx context.Context, data string) error {
	build, sum, err := t.brokenBuild(ctx, data)
	if err != nil {
		return err
	}

	code, out, err := t.try(ctx, t.installArgs(t.recipe, "", "--url", build, "--sha256", sum)...)

	// The build is the test's, which the remove step would find left.
	if _, clean := t.exec(ctx, "rm", "--recursive", "--force", path.Dir(build)); clean != nil && err == nil {
		err = clean
	}

	switch {
	case err != nil:
		return err
	case code == 0:
		return errors.New("an install of a build that fails at its start passed:\n%s", out)
	case !strings.Contains(out, "keep data "+t.instanceDir()+"/data\n") || !strings.Contains(out, "failed, undoing the changes\n"):
		return errors.New("an install of a build that fails at its start did not keep the data and undo:\n%s", out)
	}

	return nil
}

// settled waits until the app answers its health check. An undo starts
// the app again and does not wait for it, and Sonarr takes a while to
// listen.
func (t *Test) settled(ctx context.Context) error {
	_, err := t.sh(ctx, `
name=$1
shift
for try in $(seq `+strconv.Itoa(int(settleTimeout/time.Second))+`); do
	if "$@" status "$name" --output=json | grep --quiet '"ok":true'; then exit 0; fi
	sleep 1
done
"$@" status "$name"
exit 1
`, append([]string{t.recipe.Name}, t.brrito...)...)

	return err
}

// brokenBuild writes a build of the recipe to the machine whose program
// ruins data and exits. A database gets its write-ahead log ruined too. It
// returns the build's path and its sha256.
func (t *Test) brokenBuild(ctx context.Context, data string) (string, string, error) {
	dir := "/root/broken-" + t.recipe.Name

	ruin := "echo GARBAGE > " + data
	if strings.HasSuffix(data, ".db") {
		ruin += "\\necho GARBAGE > " + data + "-wal"
	}

	var script strings.Builder

	script.WriteString("set -e\nmkdir -p " + dir + "/build\ncd " + dir + "/build\n")

	for _, bin := range t.recipe.Source.Prebuilt.Bins {
		script.WriteString("mkdir -p " + path.Dir(bin) + "\n" +
			"printf '#!/bin/bash\\n" + ruin + "\\nexit 1\\n' > " + bin + "\n" +
			"chmod 755 " + bin + "\n")
	}

	script.WriteString("tar --create --gzip --file ../build.tar.gz *\nsha256sum ../build.tar.gz | cut --delimiter=' ' --fields=1\n")

	sum, err := t.sh(ctx, script.String())
	if err != nil {
		return "", "", err
	}

	return dir + "/build.tar.gz", sum, nil
}

// route installs nginx after the app, unless what the recipe requires
// brought a proxy, applies to give the app its route, and asks for it: the
// proxy's login comes first, a wrong password gets it again, and behind it
// the app answers below 500 with anything but the proxy's 401. An app with
// a login of its own answers for itself.
func (t *Test) route(ctx context.Context) (string, error) {
	switch {
	case t.recipe.Proxy != nil:
		return "", skip("the recipe is the proxy that serves routes")
	case t.recipe.Route == nil:
		return "", skip("the recipe has no [route]")
	}

	if t.proxy == "" {
		if err := t.installProxy(ctx); err != nil {
			return "", err
		}
	}

	route, err := t.routePath(ctx)
	if err != nil {
		return "", err
	}

	var detail string

	if t.recipe.Route.OwnLogin {
		detail, err = t.ownLogin(ctx, route)
	} else {
		detail, err = t.proxyLogin(ctx, route)
	}

	if err != nil {
		return "", err
	}

	if _, err := t.up(ctx, ""); err != nil {
		return "", err
	}

	return detail, nil
}

// ownLogin asks for the route of an app with a login of its own, which the
// proxy hands on to the app with no login of its own in front: the app's
// 401 has to come back through it.
func (t *Test) ownLogin(ctx context.Context, route string) (string, error) {
	own, err := t.until(ctx, t.routeWait, route, "", "", func(a answer) bool { return a.code == 401 })
	if err != nil {
		return "", err
	} else if own.code != 401 {
		return "", errors.New("%s answered %d without a login, where the app asks for its own", route, own.code)
	}

	return fmt.Sprintf("%s behind %s, which leaves the login to the app: 401 without it", route, t.proxy), nil
}

// proxyLogin asks for the route without the proxy's login, with a wrong
// password and with the login. Only the login gets past the proxy, and the
// app behind it answers below 500.
func (t *Test) proxyLogin(ctx context.Context, route string) (string, error) {
	password, err := t.run(ctx, "secret", t.proxy, "password")
	if err != nil {
		return "", err
	}

	right, err := t.login(ctx, route, strings.TrimSpace(password))
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%s behind %s: 401 without the login, %d with it", route, t.proxy, right.code), nil
}

// login asks for the route without the proxy's login, with a wrong
// password and with the login, and returns the answer to the login.
func (t *Test) login(ctx context.Context, route, password string) (answer, error) {
	is401 := func(a answer) bool { return a.code == 401 }

	first, err := t.until(ctx, loginTimeout, route, "", "", is401)
	if err != nil {
		return answer{}, err
	} else if first.code != 401 {
		return answer{}, errors.New("%s answered %d without the login of %s, where the login comes first", route, first.code, t.proxy)
	}

	wrong, err := t.ask(ctx, route, proxyUser, "not-the-password")
	if err != nil {
		return answer{}, err
	} else if wrong != first {
		return answer{}, errors.New("%s answered %d (%s) to another password, where %s asks for its login again", route, wrong.code, wrong.challenge, t.proxy)
	}

	// The proxy's 401 again would be the login not taken. An app may still
	// answer 401 of its own, which is past the proxy.
	passed := func(a answer) bool { return a.code < 500 && a != first }

	right, err := t.until(ctx, t.routeWait, route, proxyUser, password, passed)
	if err != nil {
		return answer{}, err
	} else if !passed(right) {
		return answer{}, errors.New("%s answered %d (%s) with the login of %s", route, right.code, right.challenge, t.proxy)
	}

	return right, nil
}

// installProxy installs nginx, which serves the route of an app that was
// there before it once an apply gives the app its route. It keeps what the
// install of the proxy put on the machine apart from the app's, for the
// remove step.
func (t *Test) installProxy(ctx context.Context) error {
	before, err := t.files(ctx)
	if err != nil {
		return err
	}

	out, err := t.run(ctx, "install", routeProxy)
	if err != nil {
		return err
	}

	if hint := "brrito apply routes " + t.recipe.Name + " through " + routeProxy + "\n"; !strings.Contains(out, hint) {
		return errors.New("brrito install %s did not say that an apply routes %s:\n%s", routeProxy, t.recipe.Name, out)
	}

	// What the proxy put there is taken before the apply, which restarts
	// the app as well, so that what the app made is still its own.
	after, err := t.files(ctx)
	if err != nil {
		return err
	}

	out, err = t.run(ctx, "apply")
	if err != nil {
		return err
	}

	if !strings.Contains(out, t.recipe.Name+" is served at /") {
		return errors.New("brrito apply did not route %s through %s:\n%s", t.recipe.Name, routeProxy, out)
	}

	t.proxy = routeProxy
	t.proxyPaths = slices.DeleteFunc(after, func(name string) bool { return slices.Contains(before, name) })

	return nil
}

// routePath returns the path the proxy serves the app under, as brrito
// doctor reports it.
func (t *Test) routePath(ctx context.Context) (string, error) {
	out, err := t.run(ctx, "doctor", t.recipe.Name, "--output=json")
	if err != nil {
		return "", err
	}

	var reports []struct {
		Name  string `json:"name"`
		Route string `json:"route"`
	}

	if err := json.Unmarshal([]byte(out), &reports); err != nil {
		return "", errors.Wrap(err, "could not read brrito doctor of %s", t.recipe.Name)
	}

	for _, report := range reports {
		if report.Name == t.recipe.Name && report.Route != "" {
			return report.Route, nil
		}
	}

	return "", errors.New("brrito doctor gives %s no route behind %s", t.recipe.Name, t.proxy)
}

// restart restarts the app with brrito restart, which has to bring it up in
// a new run of its unit.
func (t *Test) restart(ctx context.Context) (string, error) {
	st, err := t.status(ctx)
	if err != nil {
		return "", err
	}

	if st.Unit == "" {
		return "", skip("the app has no unit")
	}

	invocation := func() (string, error) {
		return t.sh(ctx, `systemctl show "$1" --property=InvocationID --value`, st.Unit)
	}

	run, err := invocation()
	if err != nil {
		return "", err
	}

	out, err := t.run(ctx, "restart", t.recipe.Name)
	if err != nil {
		return "", err
	}

	if !strings.Contains(out, t.key()+" is restarted\n") {
		return "", errors.New("brrito restart did not say it restarted %s:\n%s", t.key(), out)
	}

	if _, err := t.up(ctx, ""); err != nil {
		return "", err
	}

	if again, err := invocation(); err != nil {
		return "", err
	} else if again == run {
		return "", errors.New("unit %s runs the run it ran before the restart", st.Unit)
	}

	return "a new run of " + st.Unit, nil
}

// repair deletes the unit file, which brrito doctor has to find and brrito
// repair to put back.
func (t *Test) repair(ctx context.Context) (string, error) {
	if t.recipe.Packaged() {
		return "", skip("the unit is the package's, which brrito does not write")
	}

	st, err := t.status(ctx)
	if err != nil {
		return "", err
	}

	if st.Unit == "" {
		return "", skip("the app has no unit")
	}

	file := t.unitFile(st.Unit)

	if _, err := t.exec(ctx, "rm", file); err != nil {
		return "", err
	}

	code, out, err := t.try(ctx, "doctor", t.recipe.Name)

	switch {
	case err != nil:
		return "", err
	case code != 1:
		return "", errors.New("brrito doctor exited %d with %s gone, where it has to find it:\n%s", code, file, out)
	}

	if _, err := t.run(ctx, "repair", t.recipe.Name); err != nil {
		return "", err
	}

	if _, err := t.exec(ctx, "test", "-e", file); err != nil {
		return "", errors.Wrap(err, "brrito repair did not put %s back", file)
	}

	if _, err := t.up(ctx, ""); err != nil {
		return "", err
	}

	if _, err := t.run(ctx, "doctor", t.recipe.Name); err != nil {
		return "", err
	}

	return "doctor found " + file + " gone, and repair put it back", nil
}

// idempotent applies brrito.toml, which lists the app by now, and has to
// change nothing. A dry run says so of each instance, and the apply itself
// takes no step.
func (t *Test) idempotent(ctx context.Context) (string, error) {
	dry, err := t.run(ctx, "apply", "--dry-run")
	if err != nil {
		return "", err
	}

	if err := upToDate(dry, t.key()); err != nil {
		return "", err
	}

	out, err := t.run(ctx, "apply", "--output=json")
	if err != nil {
		return "", err
	}

	changed, err := changes(out)
	if err != nil {
		return "", err
	}

	if len(changed) > 0 {
		return "", errors.New("brrito apply changed %s:\n%s", strings.Join(changed, ", "), out)
	}

	if _, err := t.run(ctx, "doctor"); err != nil {
		return "", err
	}

	return "brrito apply changed nothing", nil
}

// upToDate checks what a dry run of brrito apply printed: a line for each
// instance that says it is up to date, the app's among them.
func upToDate(dry, key string) error {
	listed := false

	for line := range strings.Lines(dry) {
		line = strings.TrimRight(line, "\n")

		label, ok := strings.CutSuffix(line, " is up to date")
		if !ok {
			return errors.New("brrito apply --dry-run would change something:\n%s", dry)
		}

		listed = listed || label == key || strings.HasPrefix(label, key+" ")
	}

	if !listed {
		return errors.New("brrito apply --dry-run does not list %s:\n%s", key, dry)
	}

	return nil
}

// changes returns what the events of brrito apply --output=json did: a
// step, a restart, a build, an undo. Waiting for health changes nothing.
func changes(out string) ([]string, error) {
	var changed []string

	for line := range strings.Lines(out) {
		var event struct {
			Type   string `json:"type"`
			Name   string `json:"name"`
			Action string `json:"action"`
			Kind   string `json:"kind"`
			ID     string `json:"id"`
		}

		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return nil, errors.Wrap(err, "could not read brrito apply: %s", line)
		}

		switch event.Type {
		case "health_wait", "healthy", "step_done":
			continue
		case "step":
			event.Type = ""
		}

		what := slices.DeleteFunc([]string{event.Name, event.Type, event.Action, event.Kind, event.ID}, func(s string) bool { return s == "" })
		changed = append(changed, strings.Join(what, " "))
	}

	return changed, nil
}

// remove removes the app, which keeps its config, then installs it again
// and purges it. Nothing of the app is left: no instance, no unit, no file
// it put there, and nothing that was there before it went.
func (t *Test) remove(ctx context.Context) (string, error) {
	st, err := t.status(ctx)
	if err != nil {
		return "", err
	}

	kept, err := t.removeKeeps(ctx, st.Unit)
	if err != nil {
		return "", err
	}

	if _, err := t.run(ctx, t.installArgs(t.recipe, t.source)...); err != nil {
		return "", err
	}

	if _, err := t.up(ctx, t.newest); err != nil {
		return "", err
	}

	if _, err := t.run(ctx, "remove", t.recipe.Name, "--purge"); err != nil {
		return "", err
	}

	if err := t.gone(ctx, st.Unit); err != nil {
		return "", err
	}

	if config := t.configDir(); config != "" {
		if _, err := t.exec(ctx, "test", "!", "-e", config); err != nil {
			return "", errors.Wrap(err, "brrito remove --purge left %s", config)
		}
	}

	after, err := t.files(ctx)
	if err != nil {
		return "", err
	}

	if err := t.noStrays(after); err != nil {
		return "", err
	}

	detail := "a purge of a second install left nothing"
	if kept != "" {
		detail = "remove kept " + kept + ", and " + detail
	}

	return detail, nil
}

// removeKeeps removes the app without a purge, which takes the instance and
// its unit and keeps its config. It returns the config it kept, if the app
// made one.
func (t *Test) removeKeeps(ctx context.Context, unit string) (string, error) {
	key := t.key()
	config := t.configDir()

	if config != "" {
		if _, err := t.machine.Exec(ctx, "test", "-d", config); err != nil {
			config = ""
		}
	}

	out, err := t.run(ctx, "remove", t.recipe.Name)
	if err != nil {
		return "", err
	}

	if !strings.Contains(out, key+" is removed\n") {
		return "", errors.New("brrito remove did not say it removed %s:\n%s", key, out)
	}

	if err := t.gone(ctx, unit); err != nil {
		return "", err
	}

	if config != "" {
		if _, err := t.exec(ctx, "test", "-d", config); err != nil {
			return "", errors.Wrap(err, "brrito remove without --purge took %s", config)
		}
	}

	return config, nil
}

// gone checks that brrito has no instance of the app, and systemd no unit.
func (t *Test) gone(ctx context.Context, unit string) error {
	out, err := t.run(ctx, "list", "--output=json")
	if err != nil {
		return err
	}

	var list []instanceStatus

	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return errors.Wrap(err, "could not read brrito list")
	}

	if slices.ContainsFunc(list, func(got instanceStatus) bool { return got.Name == t.recipe.Name }) {
		return errors.New("brrito list still has %s", t.recipe.Name)
	}

	if _, err := t.exec(ctx, "test", "!", "-e", t.instanceDir()); err != nil {
		return errors.Wrap(err, "the remove left %s", t.instanceDir())
	}

	if unit == "" || t.recipe.Packaged() {
		return nil
	}

	// A unit of the package's is the package's to keep or take.
	left, err := t.sh(ctx, `test ! -e "$1" || echo "$1"; systemctl list-units --all --no-legend "$2"`, t.unitFile(unit), unit)
	if err != nil {
		return err
	}

	if left != "" {
		return errors.New("the remove left the unit of %s:\n%s", t.recipe.Name, left)
	}

	return nil
}

// noStrays compares the machine after the purge with the machine before the
// install. What the proxy of the route step put there stays, but for what
// it made for the app.
func (t *Test) noStrays(after []string) error {
	var problems []string

	if strays := t.strays(after); len(strays) > 0 {
		problems = append(problems, "the purge left "+strings.Join(strays, ", "))
	}

	// apt keeps what it put in /etc, so nothing there may go.
	missing := slices.DeleteFunc(slices.Clone(t.before), func(name string) bool {
		return slices.Contains(after, name) || t.beside(name) && (!under(name, "/etc") || under(name, "/etc/brrito"))
	})
	if len(missing) > 0 {
		problems = append(problems, "gone since the install: "+strings.Join(missing, ", "))
	}

	if len(problems) > 0 {
		return errors.New("%s", strings.Join(problems, "; "))
	}

	return nil
}

// strays returns the paths after the purge that were not there before the
// install and are none of brrito's or the proxy's to keep. What the proxy
// made for the app, such as its route, is the app's.
func (t *Test) strays(after []string) []string {
	var strays []string

	for _, name := range after {
		app := slices.Contains(t.proxyPaths, name) && names(name, t.recipe.Name)

		switch {
		case app:
			strays = append(strays, name)
		case slices.Contains(t.before, name), t.beside(name), slices.Contains(t.proxyPaths, name):
		default:
			strays = append(strays, name)
		}
	}

	return strays
}

// beside reports whether a path is none of the app's to leave or to take:
// brrito's own places, which hold what it keeps for the next install, the
// directory above an app's config, which brrito leaves once it made it, and
// what apt keeps of the packages a remove leaves to it: their configuration
// in /etc, such as the links that start PHP's session cleaner, the
// directory Python makes for the machine's own modules, and the one
// fontconfig makes for the machine's own fonts. Under /etc, what is named
// for a unit of brrito's, or for the app unless apt installed it, is not
// beside, and neither are the instance's directory and its secrets.
func (t *Test) beside(name string) bool {
	switch {
	case under(name, t.instanceDir()), under(name, "/var/lib/brrito/secrets") && names(name, t.recipe.Name):
		return false
	case under(name, "/opt/brrito"), under(name, "/var/lib/brrito"), under(name, "/etc/brrito"):
		return true
	case t.ownerHome != "" && name == t.ownerHome+"/.config":
		return true
	case strings.HasPrefix(name, "/usr/local/lib/python"), under(name, "/usr/local/share/fonts"):
		return true
	case under(name, "/etc"):
		// The package of a packaged recipe stays when brrito removes the
		// app, and what apt put in /etc is named for it.
		return !strings.HasPrefix(path.Base(name), "brrito-") && (t.recipe.Packaged() || !names(name, t.recipe.Name))
	}

	return false
}

// basicAuth is the credentials of a basic auth header.
func basicAuth(user, password string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
}
