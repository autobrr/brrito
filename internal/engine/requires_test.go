package engine

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// capabilityRecipe is the demo recipe under another name, with top-level
// lines such as provides or requires.
func capabilityRecipe(t *testing.T, name, lines string) string {
	t.Helper()

	const nameLine = `name        = "demo"`
	require.Contains(t, demoRecipe, nameLine)

	return strings.Replace(demoRecipe, nameLine, `name        = "`+name+`"`+"\n"+lines, 1)
}

// newRequiresEngine returns an engine with two users and a catalog of apps
// that need each other: client and client2 both provide a torrent client,
// needy requires one, web is the machine's and provides a gateway, and site
// requires that.
func newRequiresEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newWebEngine(t, true)

	f.AddUser(host.User{Name: "bob", UID: 1001, GID: 1001, Home: "/home/bob"})
	require.NoError(t, f.MkdirAll("/home/bob", 0o755))
	require.NoError(t, f.Chown("/home/bob", 1001, 1001))

	files := fstest.MapFS{
		"web/recipe.toml": {Data: []byte(strings.Replace(webRecipe, "description =", "provides    = [\"gateway\"]\ndescription =", 1))},
		// An app of the machine's that requires something.
		"hall/recipe.toml": {Data: []byte(strings.NewReplacer(`name        = "web"`, `name        = "hall"`, "description =", "requires    = [\"torrent-client\"]\ndescription =").Replace(webRecipe))},
	}

	for name, lines := range map[string]string{
		"client":  `provides = ["torrent-client"]`,
		"client2": `provides = ["torrent-client"]`,
		"needy":   `requires = ["torrent-client"]`,
		"site":    `requires = ["gateway"]`,
		"orphan":  `requires = ["nothing-has-this"]`,
		// three provides what two requires, and requires what two provides.
		"one":   `provides = ["a"]`,
		"two":   "requires = [\"a\"]\nprovides = [\"b\"]",
		"three": "requires = [\"b\"]\nprovides = [\"a\"]",
	} {
		files[name+"/recipe.toml"] = &fstest.MapFile{Data: []byte(capabilityRecipe(t, name, lines))}
		files[name+"/versions.lock"] = &fstest.MapFile{Data: []byte(demoLock)}
		files[name+"/templates/config.toml"] = &fstest.MapFile{Data: []byte("port = {{inputs.port}}\n")}
		files[name+"/templates/managed.conf"] = &fstest.MapFile{Data: []byte("peer_port={{inputs.peer_port}}\n")}
	}

	c, err := catalog.NewCatalog(files)
	require.NoError(t, err)

	e.recipes = c

	// Every app answers, on whatever port it got.
	f.OnHTTP(func(string) (int, error) { return 200, nil })

	return e, f, repo
}

func mustInstall(t *testing.T, e *Engine, req Request) {
	t.Helper()

	_, err := e.Install(t.Context(), req)
	require.NoError(t, err)
}

func TestInstall_Requires(t *testing.T) {
	needy := Request{Recipe: "needy", Owner: "ze0s"}

	t.Run("nothing_provides_it", func(t *testing.T) {
		e, _, repo := newRequiresEngine(t)

		for _, call := range []func() (*Plan, error){
			func() (*Plan, error) { return e.Plan(t.Context(), needy) },
			func() (*Plan, error) { return e.Install(t.Context(), needy) },
		} {
			_, err := call()
			require.EqualError(t, err, "recipe needy requires torrent-client, which nothing installed provides to ze0s/needy: install client or client2 first")
			assert.True(t, errors.IsInvalid(err))
		}

		keys, err := repo.List()
		require.NoError(t, err)
		assert.Empty(t, keys)
	})

	t.Run("no_recipe_provides_it", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		_, err := e.Install(t.Context(), Request{Recipe: "orphan", Owner: "ze0s"})
		require.EqualError(t, err, "recipe orphan requires nothing-has-this, which nothing installed provides to ze0s/orphan: no recipe provides it")
	})

	t.Run("its_owners_app_provides_it", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, needy)

		// And it goes on installing, as a change to it does.
		mustInstall(t, e, needy)
	})

	t.Run("another_users_app_does_not", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "bob"})

		_, err := e.Install(t.Context(), needy)
		require.ErrorContains(t, err, "recipe needy requires torrent-client, which nothing installed provides to ze0s/needy")
	})

	t.Run("the_machines_app_provides_it_to_everyone", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		_, err := e.Install(t.Context(), Request{Recipe: "site", Owner: "ze0s"})
		require.ErrorContains(t, err, "recipe site requires gateway, which nothing installed provides to ze0s/site: install web first")

		mustInstall(t, e, webRequest)
		mustInstall(t, e, Request{Recipe: "site", Owner: "ze0s"})
		mustInstall(t, e, Request{Recipe: "site", Owner: "bob", Name: "site2"})
	})

	t.Run("an_app_of_the_machine", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		// A user's app provides to its owner, and the machine has none.
		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})

		_, err := e.Install(t.Context(), Request{Recipe: "hall"})
		require.EqualError(t, err, "recipe hall requires torrent-client, which nothing installed provides to hall: install client or client2 first")
		assert.True(t, errors.IsInvalid(err))
	})

	// What an installed instance requires was there at its install. When
	// it is gone behind brrito's back, brrito still reports on the instance and
	// repairs it.
	t.Run("an_installed_one_is_not_asked_again", func(t *testing.T) {
		e, _, repo := newRequiresEngine(t)

		client := state.Key{Owner: "ze0s", Name: "client"}
		key := state.Key{Owner: "ze0s", Name: "needy"}

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, needy)
		require.NoError(t, repo.Delete(client))

		plan, err := e.Doctor(t.Context(), key)
		require.NoError(t, err)
		assert.False(t, plan.Changes())

		_, err = e.Repair(t.Context(), key)
		require.NoError(t, err)

		_, err = e.Status(t.Context(), key)
		require.NoError(t, err)

		mustInstall(t, e, needy)

		// A new one still needs it.
		_, err = e.Install(t.Context(), Request{Recipe: "needy", Owner: "ze0s", Name: "needy2"})
		require.ErrorContains(t, err, "recipe needy requires torrent-client")
	})

	t.Run("it_does_not_provide_to_itself", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		// An instance that is half there, from an install that was killed,
		// is in state and provides nothing to itself.
		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, needy)
		require.NoError(t, e.Remove(t.Context(), state.Key{Owner: "ze0s", Name: "needy"}, false))
		mustInstall(t, e, needy)
	})
}

func TestRemove_Required(t *testing.T) {
	var (
		client  = state.Key{Owner: "ze0s", Name: "client"}
		client2 = state.Key{Owner: "ze0s", Name: "client2"}
		needy   = state.Key{Owner: "ze0s", Name: "needy"}
	)

	t.Run("refused_while_it_is_required", func(t *testing.T) {
		e, _, repo := newRequiresEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, Request{Recipe: "needy", Owner: "ze0s"})

		err := e.Remove(t.Context(), client, false)
		require.EqualError(t, err, "could not remove instance: ze0s/client: ze0s/needy requires torrent-client, which ze0s/client alone provides: remove ze0s/needy first")
		assert.True(t, errors.IsInvalid(err))

		// It was refused before its first step, and is all there.
		_, untouched := errors.AsType[*UntouchedError](err)
		assert.True(t, untouched)

		plan, err := e.Doctor(t.Context(), client)
		require.NoError(t, err)
		assert.False(t, plan.Changes())

		require.NoError(t, e.Remove(t.Context(), needy, false))
		require.NoError(t, e.Remove(t.Context(), client, false))

		keys, err := repo.List()
		require.NoError(t, err)
		assert.Empty(t, keys)
	})

	t.Run("another_provider_stands_in", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, Request{Recipe: "client2", Owner: "ze0s"})
		mustInstall(t, e, Request{Recipe: "needy", Owner: "ze0s"})

		require.NoError(t, e.Remove(t.Context(), client, false))

		err := e.Remove(t.Context(), client2, false)
		require.ErrorContains(t, err, "ze0s/needy requires torrent-client, which ze0s/client2 alone provides")
	})

	t.Run("another_users_provider_does_not_stand_in", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, Request{Recipe: "client2", Owner: "bob"})
		mustInstall(t, e, Request{Recipe: "needy", Owner: "ze0s"})

		require.ErrorContains(t, e.Remove(t.Context(), client, false), "which ze0s/client alone provides")

		// And bob's is nobody's but bob's to need.
		require.NoError(t, e.Remove(t.Context(), state.Key{Owner: "bob", Name: "client2"}, false))
	})

	// Two that each require what only the other provides: neither could go
	// first, so either may.
	t.Run("two_that_require_each_other", func(t *testing.T) {
		var (
			one   = state.Key{Owner: "ze0s", Name: "one"}
			two   = state.Key{Owner: "ze0s", Name: "two"}
			three = state.Key{Owner: "ze0s", Name: "three"}
		)

		for _, first := range []state.Key{two, three} {
			e, _, repo := newRequiresEngine(t)

			mustInstall(t, e, Request{Recipe: "one", Owner: "ze0s"})
			mustInstall(t, e, Request{Recipe: "two", Owner: "ze0s"})

			// While one is there, two has another provider than three, and
			// three has to go ahead of it.
			mustInstall(t, e, Request{Recipe: "three", Owner: "ze0s"})
			require.ErrorContains(t, e.Remove(t.Context(), two, false), "ze0s/three requires b, which ze0s/two alone provides: remove ze0s/three first")

			require.NoError(t, e.Remove(t.Context(), one, false))
			require.NoError(t, e.Remove(t.Context(), first, false), first)

			second := two
			if first == two {
				second = three
			}

			require.NoError(t, e.Remove(t.Context(), second, false), second)

			keys, err := repo.List()
			require.NoError(t, err)
			assert.Empty(t, keys)
		}
	})

	// A dry run asks about a remove without doing it, as if the ones it
	// removes ahead were gone.
	t.Run("check_remove", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, Request{Recipe: "needy", Owner: "ze0s"})

		err := e.CheckRemove(client, nil)
		require.EqualError(t, err, "could not remove instance: ze0s/client: ze0s/needy requires torrent-client, which ze0s/client alone provides: remove ze0s/needy first")
		assert.True(t, errors.IsInvalid(err))

		require.NoError(t, e.CheckRemove(client, []state.Key{needy}))
		require.NoError(t, e.CheckRemove(needy, nil))

		err = e.CheckRemove(client2, nil)
		require.ErrorIs(t, err, state.ErrNotFound)

		// It changed nothing.
		plan, err := e.Doctor(t.Context(), client)
		require.NoError(t, err)
		assert.False(t, plan.Changes())
	})

	t.Run("the_machines_app", func(t *testing.T) {
		e, _, _ := newRequiresEngine(t)

		mustInstall(t, e, webRequest)
		mustInstall(t, e, Request{Recipe: "site", Owner: "bob"})

		require.ErrorContains(t, e.Remove(t.Context(), webKey, false), "bob/site requires gateway, which web alone provides: remove bob/site first")

		require.NoError(t, e.Remove(t.Context(), state.Key{Owner: "bob", Name: "site"}, false))
		require.NoError(t, e.Remove(t.Context(), webKey, false))
	})

	t.Run("a_requirer_whose_recipe_is_gone", func(t *testing.T) {
		e, f, _ := newRequiresEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, Request{Recipe: "needy", Owner: "ze0s"})

		// A brrito that no longer ships needy knows nothing it requires.
		e, _, _ = withEngine(t, f)

		c, err := catalog.NewCatalog(fstest.MapFS{
			"client/recipe.toml":            {Data: []byte(capabilityRecipe(t, "client", `provides = ["torrent-client"]`))},
			"client/versions.lock":          {Data: []byte(demoLock)},
			"client/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
			"client/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
		})
		require.NoError(t, err)

		e.recipes = c

		require.NoError(t, e.Remove(t.Context(), client, false))
	})
}
