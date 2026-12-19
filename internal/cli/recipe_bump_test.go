package cli

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testCatalogToolUpstream = `schema = 1

[[track]]
from  = "github-release"
repo  = "example/tool"
match = '^v(\d+\.\d+\.\d+)$'

[prebuilt]
amd64    = "https://example.com/{{version}}/amd64-lib{{variants.lib}}"
arm64    = "https://example.com/{{version}}/arm64-lib{{variants.lib}}"
checksum = ["download"]
verify   = "none"
`

// newBumpApp is the recipe app with an upstream.toml for tool, and GitHub
// at a server that lists the release the lock has.
func newBumpApp(t *testing.T) *app {
	t.Helper()

	var asked string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Header.Get("Authorization")

		if r.URL.Path != "/repos/example/tool/releases" {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		_, _ = w.Write([]byte(`[{"tag_name": "v1.1.0", "published_at": "2026-01-01T00:00:00Z"}, {"tag_name": "v1.0.0", "published_at": "2025-01-01T00:00:00Z"}]`))
	}))
	t.Cleanup(srv.Close)

	before := githubAPI
	githubAPI = srv.URL
	t.Cleanup(func() {
		githubAPI = before

		assert.Equal(t, "Bearer token-from-gh", asked, "the token is sent to GitHub's API")
	})

	a := newRecipeApp(t)
	a.client = srv.Client()
	a.environ = []string{"GITHUB_TOKEN=token-from-actions", "GH_TOKEN=token-from-gh"}
	a.recipes.(fstest.MapFS)["tool/upstream.toml"] = &fstest.MapFile{Data: []byte(testCatalogToolUpstream)}

	return a
}

func TestRecipeBump_Current(t *testing.T) {
	out := mustRun(t, newBumpApp(t), "recipe", "bump", "tool", "--dry-run")

	assert.Equal(t, `tool: github-release example/tool ^v(\d+\.\d+\.\d+)$: current at 1.1.0
tool: nothing to bump
`, out)
}

func TestRecipeBump_JSON(t *testing.T) {
	out := mustRun(t, newBumpApp(t), "recipe", "bump", "tool", "--dry-run", "--output=json")

	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &doc))

	assert.Equal(t, map[string]any{
		"recipe": "tool",
		"tracks": []any{map[string]any{
			"track":  `github-release example/tool ^v(\d+\.\d+\.\d+)$`,
			"status": "current",
			"locked": "1.1.0",
			"newest": "1.1.0",
		}},
		"added":   []any{},
		"dropped": []any{},
		"changed": false,
		"written": false,
	}, doc)
}

// A recipe of the binary is only looked at: its lock is in no directory.
func TestRecipeBump_NameWrites(t *testing.T) {
	_, err := run(t, newRecipeApp(t), "recipe", "bump", "tool")
	require.Error(t, err)
	assert.True(t, errors.IsInvalid(err))
	assert.Contains(t, err.Error(), "name its directory, such as ./recipes/tool, or look with --dry-run")
}

// The builds repo makes rTorrent's downloads, and a package has no
// version: each is refused before upstream is asked.
func TestRecipeBump_Refused(t *testing.T) {
	a := newRecipeApp(t)
	a.recipes = recipes.FS
	a.client = &http.Client{Transport: refuseTransport{t: t}}

	_, err := run(t, a, "recipe", "bump", "rtorrent", "--dry-run")
	require.Error(t, err)
	assert.True(t, errors.IsInvalid(err))
	assert.Contains(t, err.Error(), "autobrr/brrito-builds makes its downloads from its builds")

	_, err = run(t, a, "recipe", "bump", "nginx", "--dry-run")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "comes as a package of the release")
}

// A directory is written, through the machine brrito runs on.
func TestRecipeBump_Dir(t *testing.T) {
	a := newBumpApp(t)
	a.files = host.NewLocal()

	dir := filepath.Join(t.TempDir(), "tool")
	require.NoError(t, os.Mkdir(dir, 0o755))

	for name, file := range a.recipes.(fstest.MapFS) {
		if rest, ok := strings.CutPrefix(name, "tool/"); ok {
			require.NoError(t, os.WriteFile(filepath.Join(dir, rest), file.Data, 0o600))
		}
	}

	out := mustRun(t, a, "recipe", "bump", dir)
	assert.Contains(t, out, "tool: nothing to bump\n")
}

// refuseTransport fails a test that sends a request.
type refuseTransport struct {
	t *testing.T
}

func (r refuseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.t.Errorf("asked %s, and nothing should be", req.URL)

	return nil, errors.New("no requests")
}
