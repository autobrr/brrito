//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	owner     = "seedbox"
	ownerHome = "/home/" + owner
)

// instanceStatus is the part of `brrito status` and `brrito list` the tests read.
type instanceStatus struct {
	Name    string            `json:"name"`
	Owner   string            `json:"owner"`
	Source  string            `json:"source"`
	Version string            `json:"version"`
	Inputs  map[string]string `json:"inputs"`
	Unit    string            `json:"unit"`
	Enabled bool              `json:"enabled"`
	Active  string            `json:"active"`
	Health  *struct {
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	} `json:"health"`
}

// sh runs a shell script in the instance that has to succeed, and returns
// what it printed.
func sh(t *testing.T, instance *incus.Instance, script string) string {
	t.Helper()

	res, err := instance.Exec(t.Context(), "bash", "-c", script)
	require.NoError(t, err, "stdout: %s", res.Stdout)

	return strings.TrimSpace(res.Stdout)
}

// brrito runs a brrito command in the instance that has to succeed, and returns
// what it printed.
func brrito(t *testing.T, instance *incus.Instance, args ...string) string {
	t.Helper()

	res, err := runBrrito(t, instance, args...)
	require.NoError(t, err, "stdout: %s", res.Stdout)

	return res.Stdout
}

// runBrrito runs a brrito command in the instance that may fail, for a test
// that checks how it fails. An install or apply has to name recipes the
// test's uses lists, as with brrito.
func runBrrito(t *testing.T, instance *incus.Instance, args ...string) (incus.Result, error) {
	t.Helper()

	usesIn(t, instance, args)

	return instance.Exec(t.Context(), append([]string{"brrito"}, args...)...)
}

// brritoAs runs a brrito command that has to succeed under sudo by user, as
// SUDO_USER tells brrito, and returns what it printed.
func brritoAs(t *testing.T, instance *incus.Instance, user string, args ...string) string {
	t.Helper()

	usesIn(t, instance, args)

	res, err := instance.Exec(t.Context(), append([]string{"env", "SUDO_USER=" + user, "brrito"}, args...)...)
	require.NoError(t, err, "stdout: %s", res.Stdout)

	return res.Stdout
}

func status(t *testing.T, instance *incus.Instance, name string) instanceStatus {
	t.Helper()

	var got instanceStatus
	require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "status", name, "--output=json")), &got))

	return got
}

// assertUp checks that an instance runs under systemd and answers.
func assertUp(t *testing.T, instance *incus.Instance, name string) {
	t.Helper()

	got := status(t, instance, name)

	assert.Equal(t, "active", got.Active, "unit of %s", name)
	assert.True(t, got.Enabled, "unit of %s starts at boot", name)

	if assert.NotNil(t, got.Health, "health of %s", name) {
		assert.True(t, got.Health.OK, "health of %s: %s", name, got.Health.Detail)
	}
}

// files lists every path where an install may leave something behind.
func files(t *testing.T, instance *incus.Instance) []string {
	t.Helper()

	// A directory that is missing makes find fail, and what it found is
	// still the answer.
	out := sh(t, instance, "find /etc /home /opt /root /srv /usr/local /var/lib/brrito -xdev 2>/dev/null | sort; true")

	return strings.Split(out, "\n")
}

// step runs one part of a test that the parts after it build on, and ends
// the test when it fails.
func step(t *testing.T, name string, fn func(t *testing.T)) {
	t.Helper()

	ran := t.Run(name, func(t *testing.T) {
		track(t)
		fn(t)
	})
	if !ran {
		t.FailNow()
	}
}

// assertNoStrays compares the machine after the removes with the machine
// before the first install. kept are the paths the test left on purpose,
// such as the config of a remove without a purge.
func assertNoStrays(t *testing.T, before, after []string, kept ...string) {
	t.Helper()

	under := func(name, dir string) bool {
		return name == dir || strings.HasPrefix(name, dir+"/")
	}

	// brrito's own directories are checked on their own.
	own := func(name string) bool {
		return under(name, "/opt/brrito") || under(name, "/var/lib/brrito") || under(name, "/etc/brrito")
	}

	left := func(name string) bool {
		return own(name) ||
			// The directory above an app's config is the owner's, and brrito
			// leaves it once it made it.
			name == ownerHome+"/.config" ||
			slices.ContainsFunc(kept, func(dir string) bool { return under(name, dir) })
	}

	var strays []string

	for _, name := range after {
		if !slices.Contains(before, name) && !left(name) {
			strays = append(strays, name)
		}
	}

	assert.Empty(t, strays, "paths an install left behind")

	var gone []string

	for _, name := range before {
		// The Podman a test from an image starts with is removed at its end.
		if !slices.Contains(after, name) && !under(name, "/var/lib/brrito/instances/@machine") {
			gone = append(gone, name)
		}
	}

	assert.Empty(t, gone, "paths that were there before the install")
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
