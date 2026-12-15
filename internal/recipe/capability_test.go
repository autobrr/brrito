package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withCapabilities returns the test recipe with lines put in ahead of its
// first table, where top-level keys go.
func withCapabilities(t *testing.T, lines string) map[string]string {
	t.Helper()

	files := newTestFS()

	head, rest, ok := strings.Cut(files["recipe.toml"], "\n[inputs.host]")
	require.True(t, ok, "the test recipe changed and has no [inputs.host]")

	files["recipe.toml"] = head + "\n" + lines + "\n[inputs.host]" + rest

	return files
}

func TestParse_Capabilities(t *testing.T) {
	got, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)
	assert.Empty(t, got.Provides)
	assert.Empty(t, got.Requires)
	assert.Empty(t, got.Needs(""))

	got, err = Parse(toFS(withCapabilities(t, "provides = [\"torrent-client\", \"indexer2\"]\nrequires = [\"proxy\"]\n")))
	require.NoError(t, err)
	assert.Equal(t, []string{"torrent-client", "indexer2"}, got.Provides)
	assert.Equal(t, []string{"proxy"}, got.Requires)
	assert.Equal(t, []string{"proxy"}, got.Needs(""))
}

func TestParse_Capabilities_Errors(t *testing.T) {
	tests := []struct {
		name    string
		lines   string
		wantErr string
	}{
		{name: "provides_a_recipe_path", lines: `provides = ["proxy/nginx"]`, wantErr: "invalid provides 'proxy/nginx': must be a lowercase letter, then lowercase letters, digits and hyphens, at most 32 characters"},
		// The first mistake in the file is the one reported, every time.
		{name: "two_mistakes", lines: "provides = [\"Bad\"]\nrequires = [\"Worse\"]", wantErr: "invalid provides 'Bad'"},
		{name: "provides_in_upper_case", lines: `provides = ["Proxy"]`, wantErr: "invalid provides 'Proxy'"},
		{name: "provides_nothing", lines: `provides = [""]`, wantErr: "invalid provides ''"},
		{name: "provides_with_a_tail", lines: "provides = [\"proxy\\n\"]", wantErr: "invalid provides 'proxy\n'"},
		{name: "provides_too_long", lines: `provides = ["` + strings.Repeat("p", 33) + `"]`, wantErr: "invalid provides 'ppp"},
		{name: "provides_from_a_digit", lines: `provides = ["2proxy"]`, wantErr: "invalid provides '2proxy'"},
		{name: "requires_a_version", lines: `requires = ["proxy>=1"]`, wantErr: "invalid requires 'proxy>=1'"},
		{name: "provides_twice", lines: `provides = ["proxy", "dns", "proxy"]`, wantErr: "provides names 'proxy' twice"},
		{name: "requires_twice", lines: `requires = ["proxy", "proxy"]`, wantErr: "requires names 'proxy' twice"},
		{name: "requires_its_own", lines: "provides = [\"proxy\"]\nrequires = [\"dns\", \"proxy\"]", wantErr: "requires 'proxy', which the recipe provides itself"},
		{name: "provides_a_string", lines: `provides = "proxy"`, wantErr: "could not parse recipe.toml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(toFS(withCapabilities(t, tt.lines)))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// The longest name is as long as the rule says.
func TestParse_Capabilities_Longest(t *testing.T) {
	got, err := Parse(toFS(withCapabilities(t, `provides = ["`+strings.Repeat("p", 32)+`"]`)))
	require.NoError(t, err)
	assert.Len(t, got.Provides[0], 32)
}
