//go:build e2e

package e2e

import (
	"path"
	"runtime"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sqliteHeader is how every SQLite database starts.
const sqliteHeader = "SQLite format 3"

// pins returns the newest version of a recipe and the one before it, for the
// machine the test runs on and the recipe's default variants. ok is false for
// a recipe whose lock has no version before the newest.
func pins(r *recipe.Recipe) (newest, previous string, ok bool) {
	variants := make(map[string]string, len(r.Variants))
	for name, variant := range r.Variants {
		variants[name] = variant.Default
	}

	if len(variants) == 0 {
		variants = nil
	}

	var built []string

	for _, version := range r.Lock.Versions {
		if _, ok := version.Artifact(runtime.GOARCH, variants); ok {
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
// it began to migrate. It returns the build's path and sha256.
func brokenBuild(t *testing.T, instance *incus.Instance, r *recipe.Recipe, name string) (string, string) {
	t.Helper()

	data := strings.Replace(r.Data.Files[0], "{{config_dir}}", ownerHome+"/.config/"+name, 1)
	dir := "/root/broken-" + r.Name

	var script strings.Builder

	script.WriteString("set -e\nmkdir -p " + dir + "/build\ncd " + dir + "/build\n")

	for _, bin := range r.Source.Prebuilt.Bins {
		script.WriteString("mkdir -p " + path.Dir(bin) + "\n" +
			"printf '#!/bin/bash\\necho GARBAGE > " + data + "\\necho GARBAGE > " + data + "-wal\\nexit 1\\n' > " + bin + "\n" +
			"chmod 755 " + bin + "\n")
	}

	script.WriteString("tar --create --gzip --file ../build.tar.gz *\nsha256sum ../build.tar.gz | cut --delimiter=' ' --fields=1\n")

	return dir + "/build.tar.gz", sh(t, instance, script.String())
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
// and all, when the next build fails.
func TestUpgrade(t *testing.T) {
	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)

	tested := 0

	for _, r := range c.List() {
		if r.Machine() {
			continue
		}

		newest, previous, ok := pins(r)
		if !ok {
			t.Logf("%s has one version in its lock, and gets its upgrade test with the next", r.Name)

			continue
		}

		tested++

		step(t, r.Name, func(t *testing.T) {
			testUpgrade(t, instance, r, newest, previous)
		})
	}

	// A lock that lost its older versions would pass by testing nothing.
	assert.GreaterOrEqual(t, tested, 5)
}

func testUpgrade(t *testing.T, instance *incus.Instance, r *recipe.Recipe, newest, previous string) {
	t.Helper()

	name := r.Name
	key := owner + "/" + name
	dir := "/var/lib/brrito/instances/" + key

	brrito(t, instance, "install", name, "--owner", owner, "--version", previous)
	assertUp(t, instance, name)
	require.Equal(t, previous, status(t, instance, name).Version)

	// The version of the install holds the app, and the upgrade says so.
	out := brrito(t, instance, "upgrade", name)
	assert.Contains(t, out, key+" is up to date on "+previous+"\n")
	assert.Contains(t, out, key+" is held from "+newest+" by its version in /etc/brrito/brrito.toml\n")

	// No install moves an app to a newer version its entry allows.
	brrito(t, instance, "install", name, "--owner", owner, "--version", "latest")
	require.Equal(t, previous, status(t, instance, name).Version)

	out = brrito(t, instance, "upgrade", name)
	assert.Contains(t, out, key+" is moved from "+previous+" to "+newest+"\n")
	assert.Equal(t, r.Data != nil, strings.Contains(out, "keep data "+dir+"/data\n"), out)

	assertUp(t, instance, name)
	assert.Equal(t, newest, status(t, instance, name).Version)

	// Neither the copy of the data nor the journal outlives the upgrade,
	// and nothing is left to repair.
	sh(t, instance, "[ ! -e "+dir+"/data ] && [ ! -e "+dir+"/journal.json ]")
	brrito(t, instance, "doctor", name)
	assert.Contains(t, brrito(t, instance, "upgrade", name), key+" is up to date on "+newest+"\n")

	if r.Data == nil {
		return
	}

	// The app made its database by now, and the next build ruins it.
	database := strings.Replace(r.Data.Files[0], "{{config_dir}}", ownerHome+"/.config/"+name, 1)
	require.Equal(t, sqliteHeader, sh(t, instance, "head --bytes 15 "+database))

	build, sum := brokenBuild(t, instance, r, name)

	res, err := instance.Exec(t.Context(), "brrito", "install", name, "--owner", owner, "--url", build, "--sha256", sum)
	require.Error(t, err, "stdout: %s", res.Stdout)
	assert.Contains(t, res.Stdout, "keep data "+dir+"/data\n")
	assert.Contains(t, res.Stdout, "failed, undoing the changes\n")

	// The app is back on the version before, on the database as it was.
	// A database that was still the ruined one would keep the app down.
	assert.Equal(t, sqliteHeader, sh(t, instance, "head --bytes 15 "+database))
	sh(t, instance, "[ ! -e "+dir+"/data ] && [ ! -e "+dir+"/journal.json ]")

	settled(t, instance, name)
	assertUp(t, instance, name)
	assert.Equal(t, newest, status(t, instance, name).Version)
	brrito(t, instance, "doctor", name)
}
