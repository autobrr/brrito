package engine

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const uiUnit = "/etc/systemd/system/brrito-ui.service"

var (
	uiKey     = state.Key{Owner: "ze0s", Name: "ui"}
	uiRequest = Request{Recipe: "ui", Owner: "ze0s"}
)

// newNamedEngine returns the engine of the requires tests with one more
// app: ui requires a torrent client and names the instance it drives, by
// default the one called client, whose config directory it is told.
func newNamedEngine(t *testing.T) (*Engine, *state.Repo, func() string) {
	t.Helper()

	e, f, repo := newRequiresEngine(t)

	ui := capabilityRecipe(t, "ui", `requires = ["torrent-client"]`)

	for _, edit := range [][2]string{
		{"[source]\n", "[inputs.client]\ntype     = \"instance\"\nprovides = \"torrent-client\"\ndefault  = \"client\"\n\n[source]\n"},
		{`DEMO_HOST   = "{{inputs.host}}"`, `DEMO_HOST   = "{{inputs.host}}"` + "\n" + `DEMO_CLIENT = "{{config_dir_of.client}}/rpc.socket"`},
	} {
		require.Contains(t, ui, edit[0])
		ui = strings.Replace(ui, edit[0], edit[1], 1)
	}

	files := fstest.MapFS{
		"ui/recipe.toml":            {Data: []byte(ui)},
		"ui/versions.lock":          {Data: []byte(demoLock)},
		"ui/templates/config.toml":  {Data: []byte("port = {{inputs.port}}\n")},
		"ui/templates/managed.conf": {Data: []byte("peer_port={{inputs.peer_port}}\n")},
	}

	for _, name := range []string{"client", "client2", "needy"} {
		r, err := e.recipes.FindByName(name)
		require.NoError(t, err)

		lines := `provides = ["torrent-client"]`
		if len(r.Provides) == 0 {
			lines = `requires = ["torrent-client"]`
		}

		files[name+"/recipe.toml"] = &fstest.MapFile{Data: []byte(capabilityRecipe(t, name, lines))}
		files[name+"/versions.lock"] = &fstest.MapFile{Data: []byte(demoLock)}
		files[name+"/templates/config.toml"] = files["ui/templates/config.toml"]
		files[name+"/templates/managed.conf"] = files["ui/templates/managed.conf"]
	}

	c, err := catalog.NewCatalog(files)
	require.NoError(t, err)

	e.recipes = c

	return e, repo, func() string { return read(t, f, uiUnit) }
}

func TestInstall_InstanceInput(t *testing.T) {
	t.Run("the_default_names_its_owners_instance", func(t *testing.T) {
		e, repo, unit := newNamedEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, uiRequest)

		assert.Contains(t, unit(), `Environment="DEMO_CLIENT=/home/ze0s/.config/client/rpc.socket"`+"\n")

		recorded, err := repo.FindByKey(uiKey)
		require.NoError(t, err)
		assert.Equal(t, "client", recorded.Inputs["client"])

		plan, err := e.Doctor(t.Context(), uiKey)
		require.NoError(t, err)
		assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))
	})

	t.Run("another_name", func(t *testing.T) {
		e, _, unit := newNamedEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s", Name: "seedbox"})

		// The capability is there, and the instance the default names is
		// not.
		_, err := e.Install(t.Context(), uiRequest)
		require.EqualError(t, err, "input 'client' names 'client', and ze0s has no instance of that name that provides torrent-client: install one first, or name another with --set client=<name>")
		assert.True(t, errors.IsInvalid(err))

		named := uiRequest
		named.Set = map[string]string{"client": "seedbox"}

		mustInstall(t, e, named)
		assert.Contains(t, unit(), `Environment="DEMO_CLIENT=/home/ze0s/.config/seedbox/rpc.socket"`+"\n")

		// It keeps the name on an install that sets nothing.
		mustInstall(t, e, uiRequest)
		assert.Contains(t, unit(), "/home/ze0s/.config/seedbox/rpc.socket")
	})

	t.Run("it_moves_to_another", func(t *testing.T) {
		e, _, unit := newNamedEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, Request{Recipe: "client2", Owner: "ze0s"})
		mustInstall(t, e, uiRequest)

		moved := uiRequest
		moved.Set = map[string]string{"client": "client2"}

		mustInstall(t, e, moved)
		assert.Contains(t, unit(), `Environment="DEMO_CLIENT=/home/ze0s/.config/client2/rpc.socket"`+"\n")

		// The one it left is free to go.
		require.NoError(t, e.Remove(t.Context(), state.Key{Owner: "ze0s", Name: "client"}, false))
	})

	t.Run("refused", func(t *testing.T) {
		tests := []struct {
			name    string
			value   string
			wantErr string
		}{
			{name: "another_users_instance", value: "bobs", wantErr: "input 'client' names bob/bobs, which is not ze0s's: an app uses an instance of its own owner"},
			{name: "an_app_that_does_not_provide_it", value: "needy", wantErr: "input 'client' names ze0s/needy, an install of needy, which does not provide torrent-client"},
			{name: "no_such_instance", value: "nope", wantErr: "input 'client' names 'nope', and ze0s has no instance of that name that provides torrent-client"},
			{name: "itself", value: "ui", wantErr: "input 'client' names 'ui', and ze0s has no instance of that name"},
			{name: "a_path", value: "../../bob/.config/bobs", wantErr: "input 'client' is '../../bob/.config/bobs', which is no name of an instance"},
			{name: "nothing", value: "", wantErr: ""},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				e, repo, _ := newNamedEngine(t)

				mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
				mustInstall(t, e, Request{Recipe: "needy", Owner: "ze0s"})
				mustInstall(t, e, Request{Recipe: "client", Owner: "bob", Name: "bobs"})

				named := uiRequest
				named.Set = map[string]string{"client": tt.value}

				_, err := e.Install(t.Context(), named)

				// No name is the default's.
				if tt.wantErr == "" {
					require.NoError(t, err)

					return
				}

				require.ErrorContains(t, err, tt.wantErr)
				assert.True(t, errors.IsInvalid(err))

				_, err = repo.FindByKey(uiKey)
				require.Error(t, err, "nothing was installed")
			})
		}
	})

	// A dry run of a file plans it as if the entries ahead of it were
	// installed: it is told their names, and what they provide.
	t.Run("planned_behind_its_provider", func(t *testing.T) {
		e, _, _ := newNamedEngine(t)

		_, err := e.Plan(t.Context(), uiRequest)
		require.ErrorContains(t, err, "recipe ui requires torrent-client")

		planned := uiRequest
		planned.Provided = []string{"torrent-client"}

		// What is ahead provides it under another name than the one asked,
		// and the one of that name is no client.
		planned.Ahead = map[string][]string{"seedbox": {"torrent-client"}, "client": nil}

		_, err = e.Plan(t.Context(), planned)
		require.ErrorContains(t, err, "input 'client' names 'client', and ze0s has no instance of that name")

		planned.Ahead = map[string][]string{"client": {"torrent-client"}}

		plan, err := e.Plan(t.Context(), planned)
		require.NoError(t, err)
		assert.True(t, plan.Changes())

		// An instance of that name which is no client is still refused.
		mustInstall(t, e, Request{Recipe: "needy", Owner: "ze0s", Name: "client", Provided: []string{"torrent-client"}})

		_, err = e.Plan(t.Context(), planned)
		require.ErrorContains(t, err, "input 'client' names ze0s/client, an install of needy, which does not provide torrent-client")
	})

	// The instance it names was there at its install. When it is gone
	// behind brrito's back, brrito still reports on the app and repairs it.
	t.Run("an_installed_one_is_not_asked_again", func(t *testing.T) {
		e, repo, _ := newNamedEngine(t)

		mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
		mustInstall(t, e, uiRequest)
		require.NoError(t, repo.Delete(state.Key{Owner: "ze0s", Name: "client"}))

		_, err := e.Repair(t.Context(), uiKey)
		require.NoError(t, err)

		mustInstall(t, e, uiRequest)
	})
}

// An instance that another names stays while that one does, whatever else
// provides the same.
func TestRemove_InstanceInput(t *testing.T) {
	e, _, _ := newNamedEngine(t)

	client := state.Key{Owner: "ze0s", Name: "client"}

	mustInstall(t, e, Request{Recipe: "client", Owner: "ze0s"})
	mustInstall(t, e, Request{Recipe: "client2", Owner: "ze0s"})
	mustInstall(t, e, Request{Recipe: "client", Owner: "bob", Name: "bobs"})
	mustInstall(t, e, uiRequest)

	err := e.Remove(t.Context(), client, false)
	require.EqualError(t, err, "could not remove instance: ze0s/client: ze0s/ui uses ze0s/client: remove ze0s/ui first, or have it use another")
	assert.True(t, errors.IsInvalid(err))

	_, untouched := errors.AsType[*UntouchedError](err)
	assert.True(t, untouched)

	// The ones it does not name go.
	require.NoError(t, e.Remove(t.Context(), state.Key{Owner: "ze0s", Name: "client2"}, false))
	require.NoError(t, e.Remove(t.Context(), state.Key{Owner: "bob", Name: "bobs"}, false))

	require.NoError(t, e.Remove(t.Context(), uiKey, false))
	require.NoError(t, e.Remove(t.Context(), client, false))
}
