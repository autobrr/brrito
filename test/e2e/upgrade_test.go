//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"path"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sqliteHeader is how every SQLite database starts.
const sqliteHeader = "SQLite format 3"

// pins returns the newest version of a recipe and the one before it, for the
// source, the machine the test runs on and the recipe's default variants. ok
// is false for a recipe whose lock has no version before the newest.
func pins(r *recipe.Recipe, src source) (newest, previous string, ok bool) {
	variants := make(map[string]string, len(r.Variants))
	for name, variant := range r.Variants {
		variants[name] = variant.Default
	}

	if len(variants) == 0 {
		variants = nil
	}

	var built []string

	for _, version := range r.Lock.Versions {
		if version.Has(string(src), runtime.GOARCH, variants) {
			built = append(built, version.Version)
		}
	}

	if len(built) < 2 {
		return "", "", false
	}

	return built[0], built[1], true
}

// brokenBuild writes a build of the recipe to the instance whose program
// ruins the app's first data file and exits, as a release that fails after
// it began to migrate. A database gets its write-ahead log ruined too. It
// returns the build's path and sha256.
func brokenBuild(t *testing.T, instance *incus.Instance, r *recipe.Recipe, name string) (string, string) {
	t.Helper()

	data := strings.Replace(r.Data.Files[0], "{{config_dir}}", ownerHome+"/.config/"+name, 1)
	dir := "/root/broken-" + r.Name

	ruin := "echo GARBAGE > " + data
	if strings.HasSuffix(data, ".db") {
		ruin += "\\necho GARBAGE > " + data + "-wal"
	}

	var script strings.Builder

	script.WriteString("set -e\nmkdir -p " + dir + "/build\ncd " + dir + "/build\n")

	for _, bin := range r.Source.Prebuilt.Bins {
		script.WriteString("mkdir -p " + path.Dir(bin) + "\n" +
			"printf '#!/bin/bash\\n" + ruin + "\\nexit 1\\n' > " + bin + "\n" +
			"chmod 755 " + bin + "\n")
	}

	script.WriteString("tar --create --gzip --file ../build.tar.gz *\nsha256sum ../build.tar.gz | cut --delimiter=' ' --fields=1\n")

	return dir + "/build.tar.gz", sh(t, instance, script.String())
}

// unreachable runs an upgrade of an instance while the registry of its image
// cannot be reached. The upgrade fails on the pull, which comes before
// anything of the instance is touched, so the app runs on as it did.
func unreachable(t *testing.T, instance *incus.Instance, name, version string) {
	t.Helper()

	registry, _, _ := strings.Cut(shipped(t, name).Source.Image.Image, "/")
	invocation := "systemctl show brrito-" + name + ".service --property=InvocationID --value"
	run := sh(t, instance, invocation)

	sh(t, instance, "cp --preserve /etc/hosts /root/hosts && echo '127.0.0.1 "+registry+"' >>/etc/hosts")

	res, err := runBrrito(t, instance, "upgrade", name)

	sh(t, instance, "cp --preserve /root/hosts /etc/hosts && rm /root/hosts")

	require.Error(t, err, "stdout: %s", res.Stdout)
	assert.Equal(t, 1, res.ExitCode)
	assert.Contains(t, res.Stderr, "could not pull image")

	assert.Equal(t, run, sh(t, instance, invocation), "the app was restarted")
	assertUp(t, instance, name)
	assert.Equal(t, version, status(t, instance, name).Version)
	brrito(t, instance, "doctor", name)
}

// settled waits until an instance answers its health check. An undo starts
// the app again and does not wait for it, and Sonarr takes a while to listen.
func settled(t *testing.T, instance *incus.Instance, name string) {
	t.Helper()

	sh(t, instance, `
for try in $(seq 120); do
	if brrito status `+name+` --output=json | grep --quiet '"ok":true'; then exit 0; fi
	sleep 1
done
brrito status `+name+`
exit 1
`)
}

// TestUpgrade takes every app whose lock has a version before its newest
// from that version to the newest: held by the version it was installed
// with, moved by brrito upgrade once the entry allows it, and put back, data
// and all, when the next build fails. From its image an app has no build of
// one's own to fail, and stays as it runs when the newer image cannot be
// pulled.
func TestUpgrade(t *testing.T) {
	// Each recipe's subtest lists it with uses.
	t.Parallel()

	eachSource(t, testUpgrades)
}

func testUpgrades(t *testing.T, src source) {
	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	type upgrade struct {
		r                *recipe.Recipe
		newest, previous string
	}

	var (
		upgrades []upgrade
		names    []string
	)

	for _, r := range c.List() {
		if r.Machine() {
			continue
		}

		// An app that drives another needs that one installed first, which
		// the machine of this test does not have. Its upgrade is in the
		// test of its own, beside the app it requires.
		if len(r.Requires) > 0 {
			t.Logf("%s requires %s, which this machine does not have, and gets its upgrade test in its own e2e test", r.Name, strings.Join(r.Requires, ", "))

			continue
		}

		newest, previous, ok := pins(r, src)
		if !ok {
			t.Logf("%s has no two versions in its lock to install from its %s source, and gets its upgrade test with the next", r.Name, src)

			continue
		}

		upgrades = append(upgrades, upgrade{r: r, newest: newest, previous: previous})
		names = append(names, r.Name)
	}

	// A lock that lost its older versions would pass by testing nothing.
	assert.GreaterOrEqual(t, len(upgrades), 5)

	// The image source's machine has Podman.
	var machine []string
	if src == image {
		machine = append(machine, machinePodman)
	}

	// One machine takes every app through its upgrade, so it is launched
	// when the run is held to any of them. Each app's subtest skips unless
	// the run is held to it.
	uses(t, slices.Concat(names, machine)...)

	instance := src.machine(t)

	for _, u := range upgrades {
		step(t, u.r.Name, func(t *testing.T) {
			uses(t, append([]string{u.r.Name}, machine...)...)

			testUpgrade(t, instance, src, u.r, u.newest, u.previous)
		})
	}
}

func testUpgrade(t *testing.T, instance *incus.Instance, src source, r *recipe.Recipe, newest, previous string) {
	t.Helper()

	name := r.Name
	key := owner + "/" + name
	dir := "/var/lib/brrito/instances/" + key

	src.install(t, instance, name, "--owner", owner, "--version", previous)
	assertUp(t, instance, name)
	require.Equal(t, previous, status(t, instance, name).Version)

	// The version of the install holds the app, and the upgrade says so.
	out := brrito(t, instance, "upgrade", name)
	assert.Contains(t, out, key+" is up to date on "+previous+"\n")
	assert.Contains(t, out, key+" is held from "+newest+" by its version in /etc/brrito/brrito.toml\n")

	// No install moves an app to a newer version its entry allows.
	brrito(t, instance, "install", name, "--owner", owner, "--version", "latest")
	require.Equal(t, previous, status(t, instance, name).Version)

	if src == image {
		unreachable(t, instance, name, previous)
	}

	out = brrito(t, instance, "upgrade", name)
	assert.Contains(t, out, key+" is moved from "+previous+" to "+newest+"\n")
	assert.Equal(t, r.Data != nil, strings.Contains(out, "keep data "+dir+"/data\n"), out)

	assertUp(t, instance, name)
	assert.Equal(t, newest, status(t, instance, name).Version)

	// State names the recipe that rendered the new version, and the lock
	// it came from, which is the one in the binary.
	var recorded state.Instance
	require.NoError(t, json.Unmarshal([]byte(sh(t, instance, "cat "+dir+"/state.json")), &recorded))
	assert.Equal(t, r.Digest, recorded.RecipeDigest)
	assert.Equal(t, recipe.LockEmbedded, recorded.LockOrigin)

	// Neither the copy of the data nor the journal outlives the upgrade,
	// and nothing is left to repair.
	sh(t, instance, "[ ! -e "+dir+"/data ] && [ ! -e "+dir+"/journal.json ]")
	brrito(t, instance, "doctor", name)
	assert.Contains(t, brrito(t, instance, "upgrade", name), key+" is up to date on "+newest+"\n")

	// An image is the lock's to name, so there is no build of one's own to
	// fail the next upgrade with.
	if r.Data == nil || src == image {
		return
	}

	// The app made its first data file by now, and the next build ruins it.
	// A database is SQLite's, and Transmission's is its settings in JSON.
	data := strings.Replace(r.Data.Files[0], "{{config_dir}}", ownerHome+"/.config/"+name, 1)
	head := "head --bytes 15 " + data
	kept := sh(t, instance, head)

	if strings.HasSuffix(data, ".db") {
		require.Equal(t, sqliteHeader, kept)
	} else {
		require.True(t, strings.HasPrefix(kept, "{"), "%s is not JSON: %s", data, kept)
	}

	build, sum := brokenBuild(t, instance, r, name)

	res, err := runBrrito(t, instance, "install", name, "--owner", owner, "--url", build, "--sha256", sum)
	require.Error(t, err, "stdout: %s", res.Stdout)
	assert.Contains(t, res.Stdout, "keep data "+dir+"/data\n")
	assert.Contains(t, res.Stdout, "failed, undoing the changes\n")

	// The app is back on the version before, on the data as it was. Data
	// that was still the ruined file would keep the app down.
	assert.Equal(t, kept, sh(t, instance, head))
	sh(t, instance, "[ ! -e "+dir+"/data ] && [ ! -e "+dir+"/journal.json ]")

	settled(t, instance, name)
	assertUp(t, instance, name)
	assert.Equal(t, newest, status(t, instance, name).Version)
	brrito(t, instance, "doctor", name)
}
