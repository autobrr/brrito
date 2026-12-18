package recipe

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testInstanceInput = `[inputs.client]
type     = "instance"
provides = "torrent-client"
default  = "client"

`

// withInstanceInput returns the test recipe with an input that names an
// instance, which the recipe requires, and edits made to its recipe.toml
// after that.
func withInstanceInput(t *testing.T, edits ...string) map[string]string {
	t.Helper()

	files := withCapabilities(t, `requires = ["torrent-client"]`)
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", testInstanceInput+"[source]\n", 1)
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], `AUTOBRR__HOST = "{{inputs.host}}"`, `AUTOBRR__HOST = "{{inputs.host}}"`+"\n"+`AUTOBRR__CLIENT = "{{config_dir_of.client}}/rpc.socket"`, 1)

	require.Zero(t, len(edits)%2, "edits come in pairs")

	for pair := range slices.Chunk(edits, 2) {
		require.Contains(t, files["recipe.toml"], pair[0], "the test recipe changed and this case no longer breaks it")

		files["recipe.toml"] = strings.Replace(files["recipe.toml"], pair[0], pair[1], 1)
	}

	return files
}

func TestParse_InstanceInput(t *testing.T) {
	got, err := Parse(toFS(withInstanceInput(t)))
	require.NoError(t, err)

	assert.Equal(t, Input{Type: InputTypeInstance, Provides: "torrent-client", Default: "client"}, got.Inputs["client"])
	assert.Contains(t, got.Variables(), "inputs.client")
	assert.Contains(t, got.Variables(), "config_dir_of.client")

	// An input of another type names no instance, and has no directory.
	assert.NotContains(t, got.Variables(), "config_dir_of.host")

	// Without a default, the install has to name one.
	got, err = Parse(toFS(withInstanceInput(t, "default  = \"client\"\n", "")))
	require.NoError(t, err)
	assert.Nil(t, got.Inputs["client"].Default)
}

func TestParse_InstanceInput_Errors(t *testing.T) {
	tests := []struct {
		name    string
		edits   []string
		wantErr string
	}{
		{
			name:    "no_provides",
			edits:   []string{"provides = \"torrent-client\"\n", ""},
			wantErr: "input client: an input of type instance needs provides, the capability of the instance it names",
		},
		{
			name:    "provides_what_the_recipe_does_not_require",
			edits:   []string{`provides = "torrent-client"`, `provides = "indexer"`},
			wantErr: "input client: provides 'indexer', which the recipe's requires does not name",
		},
		{
			name:    "provides_on_a_string",
			edits:   []string{"[inputs.api_key]\ntype = \"string\"\n", "[inputs.api_key]\ntype = \"string\"\nprovides = \"torrent-client\"\n"},
			wantErr: "input api_key: provides is for an input of type instance",
		},
		{
			name:    "a_number_for_a_default",
			edits:   []string{`default  = "client"`, `default  = 7`},
			wantErr: "input client: default of an instance input must be a string",
		},
		{
			name:    "a_default_that_is_no_name",
			edits:   []string{`default  = "client"`, `default  = "../client"`},
			wantErr: "input client: default '../client' is no name of an instance",
		},
		{
			name:    "the_directory_of_an_input_that_names_none",
			edits:   []string{"{{config_dir_of.client}}", "{{config_dir_of.host}}"},
			wantErr: "config_dir_of.host",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(toFS(withInstanceInput(t, tt.edits...)))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestIsInstanceName(t *testing.T) {
	for _, name := range []string{"rtorrent", "rtorrent-2", "a1"} {
		assert.True(t, IsInstanceName(name), name)
	}

	for _, name := range []string{"", "Rtorrent", "../rtorrent", "rtorrent/x", "r torrent", "-rtorrent", "rtorrent\n"} {
		assert.False(t, IsInstanceName(name), name)
	}
}
