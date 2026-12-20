package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testToken   = "anonymous-token"
	testService = "registry.test"
	testIndex   = `{"schemaVersion": 2}`
)

// newRegistry serves one manifest under the tag 1.0.0, behind an anonymous
// token.
func newRegistry(t *testing.T) (*httptest.Server, string) {
	t.Helper()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("service") != testService || r.URL.Query().Get("scope") != "repository:example/app:pull" {
				http.Error(w, "bad scope", http.StatusBadRequest)

				return
			}

			_, _ = w.Write([]byte(`{"token": "` + testToken + `"}`))
		case r.Header.Get("Authorization") != "Bearer "+testToken:
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+r.Host+`/token",service="`+testService+`",scope="repository:example/app:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/v2/example/app/manifests/1.0.0" && strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json"):
			w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			_, _ = w.Write([]byte(testIndex))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	parsed, err := url.Parse(srv.URL)
	require.NoError(t, err)

	return srv, parsed.Host
}

func TestClient_Manifest(t *testing.T) {
	srv, host := newRegistry(t)
	c := NewClient(srv.Client(), "brrito/test")

	got, err := c.Manifest(context.Background(), http.MethodGet, host+"/example/app", "1.0.0")
	require.NoError(t, err)
	assert.True(t, got.OK())
	assert.Equal(t, testIndex, string(got.Body))

	// A HEAD reads no body, and a tag the registry lacks is an answer and
	// no error.
	got, err = c.Manifest(context.Background(), http.MethodHead, host+"/example/app:1.0.0", "1.0.0")
	require.NoError(t, err)
	assert.True(t, got.OK())
	assert.Empty(t, got.Body)

	got, err = c.Manifest(context.Background(), http.MethodGet, host+"/example/app", "2.0.0")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, got.Status)
}

func TestClient_Manifest_Unreachable(t *testing.T) {
	srv, host := newRegistry(t)
	srv.Close()

	_, err := NewClient(srv.Client(), "brrito/test").Manifest(context.Background(), http.MethodGet, host+"/example/app", "1.0.0")
	assert.ErrorContains(t, err, "no answer")
}

func TestChallengeParams(t *testing.T) {
	assert.Equal(t, map[string]string{
		"realm":   "https://ghcr.io/token",
		"service": "ghcr.io",
		"scope":   "repository:hotio/sonarr:pull",
	}, challengeParams(`realm="https://ghcr.io/token",service="ghcr.io",scope="repository:hotio/sonarr:pull"`))

	assert.Equal(t, map[string]string{"realm": "https://auth.docker.io/token", "service": "registry.docker.io"},
		challengeParams(`realm="https://auth.docker.io/token", service=registry.docker.io`))
}

func TestClient_Token_Realm(t *testing.T) {
	c := NewClient(http.DefaultClient, "brrito/test")

	_, err := c.token(context.Background(), `Bearer realm="http://registry.test/token"`)
	assert.ErrorContains(t, err, "not an https url")

	_, err = c.token(context.Background(), `Basic realm="registry"`)
	assert.ErrorContains(t, err, "wants a login brrito does not have")
}

func TestSplit(t *testing.T) {
	tests := []struct {
		image, registry, repository string
	}{
		{"ghcr.io/hotio/sonarr:release-4.0.20.3014", "ghcr.io", "hotio/sonarr"},
		{"ghcr.io/hotio/sonarr", "ghcr.io", "hotio/sonarr"},
		{"127.0.0.1:5000/example/app:1.0.0", "127.0.0.1:5000", "example/app"},
		{"127.0.0.1:5000/example/app", "127.0.0.1:5000", "example/app"},
		{"localhost/app:1", "localhost", "app"},
		{"linuxserver/sonarr:4", "registry-1.docker.io", "linuxserver/sonarr"},
		{"nginx:1.27", "registry-1.docker.io", "library/nginx"},
		{"docker.io/library/nginx:1.27", "registry-1.docker.io", "library/nginx"},
		{"docker.io/nginx:1.27", "registry-1.docker.io", "library/nginx"},
	}
	for _, tt := range tests {
		registry, repository := Split(tt.image)
		assert.Equal(t, tt.registry, registry, tt.image)
		assert.Equal(t, tt.repository, repository, tt.image)
	}
}
