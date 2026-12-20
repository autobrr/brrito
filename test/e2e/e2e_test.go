//go:build e2e

// Package e2e runs brrito on real machines. Each test launches a throwaway Incus
// instance, pushes the binary under test into it and drives it there.
//
// `make e2e` fills in the environment the suite reads:
//
//	BRRITO_E2E_BINARY  path to the brrito binary under test, required
//	BRRITO_E2E_IMAGE   Incus image to launch, images:debian/13 when unset
//	BRRITO_E2E_VM      1 launches a virtual machine in place of a system container
//	BRRITO_E2E_RUNTIME native, container or build runs the tests of that runtime alone
//	BRRITO_E2E_BUILDER host or container is the builder a test that compiles uses
//	BRRITO_E2E_KEEP    1 keeps the instance of a failed test for inspection
//	BRRITO_E2E_RECIPES recipes, by commas or spaces, that hold the run to the tests that list one
//	BRRITO_E2E_EXPECT  tests, by commas or spaces, that each have to pass, or the run fails;
//	                   native:<test> expects one only in a run of that runtime
//	BRRITO_E2E_RESULTS directory TestRecipe writes a result file into per subtest, for the nightly's table
//
// Each test lists the recipes it installs with uses, first thing. A run held
// to recipes leaves out the tests that list none of them, and the engine
// tests, which list none at all. The list has to be true: a test that
// installs a recipe it did not list fails.
package e2e

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	envBinary  = "BRRITO_E2E_BINARY"
	envImage   = "BRRITO_E2E_IMAGE"
	envVM      = "BRRITO_E2E_VM"
	envRuntime = "BRRITO_E2E_RUNTIME"
	envKeep    = "BRRITO_E2E_KEEP"
	envRecipes = "BRRITO_E2E_RECIPES"
	envExpect  = "BRRITO_E2E_EXPECT"
	envResults = "BRRITO_E2E_RESULTS"

	// The runtimes a run can be held to. A test is of the container runtime
	// when its machine runs containers, and of the build runtime when it
	// compiles an app, which takes longer than every other test together.
	runtimeNative    = "native"
	runtimeContainer = "container"
	runtimeBuild     = "build"

	defaultImage = "images:debian/13"

	// `make e2e-clean` finds leftover instances by this prefix.
	instancePrefix = "brrito-e2e-"

	// Covers an image download and a VM boot on a CI runner without KVM to spare.
	launchTimeout = 10 * time.Minute
	deleteTimeout = time.Minute
	// An instance has booted before its network is up.
	onlineTimeout = 2 * time.Minute
	// Covers a package index and one small package from a slow mirror.
	packageTimeout = 5 * time.Minute

	brritoPath = "/usr/local/bin/brrito"

	// caBundle holds every CA certificate the machine trusts, once the
	// ca-certificates package is installed.
	caBundle = "/etc/ssl/certs/ca-certificates.crt"
)

// launch returns a booted instance with the binary under test installed as
// brrito. The instance is deleted when the test ends.
func launch(t *testing.T) *incus.Instance {
	t.Helper()

	only(t, runtimeNative)

	return launchWith(t, incus.LaunchOptions{})
}

// launchNesting is launch for a test that runs containers in the instance.
func launchNesting(t *testing.T) *incus.Instance {
	t.Helper()

	only(t, runtimeContainer)

	return launchWith(t, incus.LaunchOptions{Nesting: true})
}

// launchPeer returns a second instance for a test to reach its first one
// from, as another machine on the same network. It is part of whichever
// runtime's test asks for it.
func launchPeer(t *testing.T) *incus.Instance {
	t.Helper()

	return launchWith(t, incus.LaunchOptions{})
}

// only skips the test when the run is held to another runtime. The tests of
// all three do not fit in the time one CI job has, so CI runs each in a job
// of its own.
func only(t *testing.T, runtime string) {
	t.Helper()

	held := os.Getenv(envRuntime)
	require.Contains(t, []string{"", runtimeNative, runtimeContainer, runtimeBuild}, held, "%s names no runtime", envRuntime)

	if held != "" && held != runtime {
		t.Skipf("%s=%s leaves out a test of the %s runtime", envRuntime, held, runtime)
	}
}

// launchWith is launch with options beyond the ones every test gets from the
// environment: the image, the name and whether it is a virtual machine.
func launchWith(t *testing.T, opts incus.LaunchOptions) *incus.Instance {
	t.Helper()

	track(t)

	if _, listed := usedBy(t); !listed && len(heldTo()) > 0 {
		t.Skipf("%s holds the run to recipes, which leaves out an engine test", envRecipes)
	}

	binary := os.Getenv(envBinary)
	require.NotEmpty(t, binary, "%s must point at the brrito binary under test", envBinary)

	ctx, cancel := context.WithTimeout(t.Context(), launchTimeout)
	defer cancel()

	opts.Image = cmp.Or(os.Getenv(envImage), defaultImage)
	opts.Name = instancePrefix + strings.ToLower(rand.Text()[:8])
	opts.VM = os.Getenv(envVM) == "1"

	instance, err := incus.NewClient().Launch(ctx, opts)
	require.NoError(t, err)

	t.Cleanup(func() {
		if t.Failed() && os.Getenv(envKeep) == "1" {
			t.Logf("keeping instance %s", instance.Name)

			return
		}

		// t.Context() is canceled before cleanups run.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), deleteTimeout)
		defer cancel()

		assert.NoError(t, instance.Delete(ctx))
	})

	require.NoError(t, instance.WaitReady(ctx))
	require.NoError(t, instance.PushFile(ctx, binary, brritoPath, 0o755))

	// Cleanups run last first, so this one reads the machine before it is
	// deleted.
	t.Cleanup(func() {
		usesLeft(t, instance)
	})

	return instance
}

// connected waits until the instance reaches the internet. An instance has
// booted before its network is up.
func connected(t *testing.T, instance *incus.Instance) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), onlineTimeout)
	defer cancel()

	// bash opens the connection itself, so the image needs no curl.
	const connect = "exec 3<>/dev/tcp/github.com/443"

	for {
		_, err := instance.Exec(ctx, "timeout", "5", "bash", "-c", connect)
		if err == nil {
			return
		}

		select {
		case <-ctx.Done():
			require.NoError(t, err, "instance %s never got online", instance.Name)
		case <-time.After(time.Second):
		}
	}
}

// online waits until the instance reaches the internet and trusts what it
// finds there, which a test that downloads a release needs. A minimal image
// may come without the certificates a TLS download is checked against.
// TestNoCACertificates is the test that starts without them.
func online(t *testing.T, instance *incus.Instance) {
	t.Helper()

	connected(t, instance)

	if _, err := instance.Exec(t.Context(), "test", "-s", caBundle); err == nil {
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), packageTimeout)
	defer cancel()

	_, err := instance.Exec(ctx, "sh", "-c", "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install --yes ca-certificates")
	require.NoError(t, err)
}

// recipesOf holds the recipes each test listed with uses, by the test's name.
var recipesOf = struct {
	sync.Mutex

	lists map[string][]string
}{lists: map[string][]string{}}

// outcomes holds how each test a helper saw ended, by the test's name, for
// BRRITO_E2E_EXPECT.
var outcomes = struct {
	sync.Mutex

	of map[string]*outcome
}{of: map[string]*outcome{}}

// outcome is how a test ended. A test with subtests passed only when one of
// them passed: one whose subtests all skipped ran nothing.
type outcome struct {
	result                  string
	subtests, subtestPassed bool
}

const resultPassed = "passed"

// TestMain refuses a run held to a recipe brrito does not ship, and fails a
// run in which a test BRRITO_E2E_EXPECT names did not pass. A run held to
// recipes that ran nothing would pass otherwise.
func TestMain(m *testing.M) {
	if err := checkHeld(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	code := m.Run()

	if missed := notPassed(expected()); len(missed) > 0 {
		fmt.Fprintf(os.Stderr, "%s names tests that did not pass: %s\n", envExpect, strings.Join(missed, ", "))

		code = 1
	}

	os.Exit(code)
}

// fields splits a list a variable holds, by commas or spaces.
func fields(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
}

// heldTo returns the recipes BRRITO_E2E_RECIPES holds the run to, none when
// the run is not held.
func heldTo() []string {
	return fields(os.Getenv(envRecipes))
}

// checkHeld refuses a recipe brrito does not ship, which no test lists, so
// that a misspelt name does not hold the run to nothing.
func checkHeld() error {
	c, err := catalog.NewCatalog(recipes.FS)
	if err != nil {
		return errors.Wrap(err, "could not read the catalog")
	}

	for _, name := range heldTo() {
		if _, err := c.FindByName(name); err != nil {
			return errors.Wrap(err, "%s names a recipe brrito does not ship: %s", envRecipes, name)
		}
	}

	return nil
}

// expected returns the tests BRRITO_E2E_EXPECT names for this run. A CI job
// of two runtimes runs them one after the other with the same list, so a
// name may carry the runtime it is expected in, as
// native:TestRecipe/prebuilt/sonarr. A run of every runtime expects them all.
func expected() []string {
	held := os.Getenv(envRuntime)

	var names []string

	for _, name := range fields(os.Getenv(envExpect)) {
		if runtime, test, ok := strings.Cut(name, ":"); ok {
			if held != "" && held != runtime {
				continue
			}

			name = test
		}

		names = append(names, name)
	}

	return names
}

// notPassed returns the tests of names that did not pass, each with how it
// ended.
func notPassed(names []string) []string {
	outcomes.Lock()
	defer outcomes.Unlock()

	var missed []string

	for _, name := range names {
		switch o := outcomes.of[name]; {
		case o == nil || o.result == "":
			missed = append(missed, name+" did not run")
		case o.result != resultPassed:
			missed = append(missed, name+" "+o.result)
		}
	}

	return missed
}

// track records how the test ended, once it and its subtests have. uses,
// launchWith, eachSource and step call it, which every test of the suite and
// each of its subtests goes through.
func track(t *testing.T) {
	outcomes.Lock()
	defer outcomes.Unlock()

	if _, seen := outcomes.of[t.Name()]; seen {
		return
	}

	outcomes.of[t.Name()] = &outcome{}

	if parent := outcomes.of[parentOf(t.Name())]; parent != nil {
		parent.subtests = true
	}

	t.Cleanup(func() {
		ended(t)
	})
}

// ended records how the test ended. A subtest's cleanups run before its
// parent's, so a parent knows by then whether one of its subtests passed.
func ended(t *testing.T) {
	outcomes.Lock()
	defer outcomes.Unlock()

	o := outcomes.of[t.Name()]

	switch {
	case t.Failed():
		o.result = "failed"
	case t.Skipped():
		o.result = "skipped"
	case o.subtests && !o.subtestPassed:
		o.result = "skipped every subtest"
	default:
		o.result = resultPassed

		if parent := outcomes.of[parentOf(t.Name())]; parent != nil {
			parent.subtestPassed = true
		}
	}
}

// parentOf returns the name of the test a subtest runs in, and nothing for a
// test of the package.
func parentOf(name string) string {
	parent, _, found := strings.CutLast(name, "/")
	if !found {
		return ""
	}

	return parent
}

// uses lists the recipes a test installs, in any way: an install, an apply,
// brrito init, or a helper that sets its machine up, such as the Podman of
// the image source. A test calls it first. It skips the test when the run is
// held to recipes the list has none of.
//
// A test without it is an engine test. A test that goes through the catalog
// calls it in the subtest of each recipe.
func uses(t *testing.T, names ...string) {
	t.Helper()

	usesAbout(t, names, names...)
}

// usesAbout is uses for a test that installs recipes it is not about, as
// tools of its own: the proxy that TestRecipe routes an app behind, and the
// Podman an image runs in, which tests of their own cover. It lists names,
// and skips the test when the run is held to recipes about has none of.
func usesAbout(t *testing.T, about []string, names ...string) {
	t.Helper()

	track(t)

	for _, name := range names {
		shipped(t, name)
	}

	recipesOf.Lock()
	recipesOf.lists[t.Name()] = append(recipesOf.lists[t.Name()], names...)
	recipesOf.Unlock()

	held := heldTo()
	if len(held) > 0 && !slices.ContainsFunc(about, func(name string) bool { return slices.Contains(held, name) }) {
		t.Skipf("%s=%s names none of the recipes the test is about: %s", envRecipes, strings.Join(held, ","), strings.Join(about, ", "))
	}
}

// usedBy returns the recipes of the nearest uses: the test's own, or the
// one of the nearest test above it, and whether there is one. A subtest that
// narrowed its parent's list is held to the narrower one.
func usedBy(t *testing.T) ([]string, bool) {
	recipesOf.Lock()
	defer recipesOf.Unlock()

	for name := t.Name(); name != ""; name = parentOf(name) {
		if list, ok := recipesOf.lists[name]; ok {
			return list, true
		}
	}

	return nil, false
}

// installs fails the test unless its uses lists the recipe. A list that left
// it out would keep the test from the runs held to the recipe.
func installs(t *testing.T, name string) {
	t.Helper()

	names, _ := usedBy(t)
	require.Contains(t, names, name, "%s installs recipe %s, which its uses does not list", t.Name(), name)
}

// usesIn fails the test when a brrito command would install a recipe the
// test's uses does not list: the one an install names, or one of the
// brrito.toml an apply reads.
func usesIn(t *testing.T, instance *incus.Instance, args []string) {
	t.Helper()

	if len(args) == 0 {
		return
	}

	switch args[0] {
	case "install":
		require.True(t, len(args) > 1 && !strings.HasPrefix(args[1], "-"), "brrito install names no recipe first: %v", args)

		installs(t, args[1])
	case "apply":
		config := desiredPath

		for i, arg := range args {
			if arg == "--config" && i+1 < len(args) {
				config = args[i+1]
			} else if path, ok := strings.CutPrefix(arg, "--config="); ok {
				config = path
			}
		}

		usesFile(t, instance, config)
	}
}

// usesFile fails the test when a brrito.toml on the instance has an entry of
// a recipe the test's uses does not list. A file that is missing, or that
// brrito would refuse, installs nothing.
func usesFile(t *testing.T, instance *incus.Instance, path string) {
	t.Helper()

	res, err := instance.Exec(t.Context(), "cat", path)
	if err != nil {
		return
	}

	file, err := desired.Parse(path, []byte(res.Stdout))
	if err != nil {
		return
	}

	for _, entry := range file.Instances {
		installs(t, entry.Recipe)
	}
}

// usesLeft fails the test when its machine has an instance of a recipe the
// test's uses does not list, however the test installed it. It reads the
// state brrito keeps of each instance, so it finds what the checks of
// brrito's commands cannot see, such as an install in a shell script, as
// long as the instance is still there.
func usesLeft(t *testing.T, instance *incus.Instance) {
	t.Helper()

	// t.Context() is canceled before cleanups run.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), deleteTimeout)
	defer cancel()

	res, err := instance.Exec(ctx, "bash", "-c", `
sep=
printf '['
for file in /var/lib/brrito/instances/*/*/state.json; do
	[ -e "$file" ] || continue
	printf '%s' "$sep"
	cat "$file"
	sep=,
done
printf ']'
`)
	if err != nil {
		t.Logf("could not read the instances on %s: %v", instance.Name, err)

		return
	}

	var states []struct {
		Recipe string `json:"recipe"`
	}

	if err := json.Unmarshal([]byte(res.Stdout), &states); err != nil {
		t.Logf("could not read the instances on %s: %v", instance.Name, err)

		return
	}

	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	names, _ := usedBy(t)

	for _, state := range states {
		// A test may bring a recipe in a catalog of its own, as the PHP
		// route's does, and no uses can list that one.
		if _, err := c.FindByName(state.Recipe); err != nil {
			continue
		}

		assert.Contains(t, names, state.Recipe, "%s left an instance of recipe %s, which its uses does not list", t.Name(), state.Recipe)
	}
}
