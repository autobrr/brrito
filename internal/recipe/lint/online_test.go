package lint

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testDigest  = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testToken   = "anonymous-token"
	testService = "registry.test"
)

// upstream is a download server and a registry in one: /ok answers HEAD,
// /nohead answers a ranged GET alone, /gone answers 404, and the registry
// holds one manifest, behind an anonymous token.
type upstream struct {
	*httptest.Server

	mu       sync.Mutex
	requests []string
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()

	u := &upstream{}
	u.Server = httptest.NewTLSServer(http.HandlerFunc(u.serve))
	t.Cleanup(u.Close)

	return u
}

func (u *upstream) host() string {
	parsed, _ := url.Parse(u.URL)

	return parsed.Host
}

func (u *upstream) serve(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.requests = append(u.requests, r.Method+" "+r.URL.Path+" "+r.Header.Get("Range"))
	u.mu.Unlock()

	switch {
	case r.URL.Path == "/token":
		if r.URL.Query().Get("service") != testService || r.URL.Query().Get("scope") != "repository:example/app:pull" {
			http.Error(w, "bad scope", http.StatusBadRequest)

			return
		}

		_, _ = w.Write([]byte(`{"token": "` + testToken + `", "expires_in": 300}`))
	case strings.HasPrefix(r.URL.Path, "/v2/"):
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+r.Host+`/token",service="`+testService+`",scope="repository:example/app:pull"`)
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		if r.URL.Path != "/v2/example/app/manifests/"+testDigest || !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		w.Header().Set("Docker-Content-Digest", testDigest)
	case strings.HasPrefix(r.URL.Path, "/ok/"):
	case strings.HasPrefix(r.URL.Path, "/nohead/"):
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)

			return
		}

		w.WriteHeader(http.StatusPartialContent)
	case strings.HasPrefix(r.URL.Path, "/signed/"):
		// A URL signed for a GET, as an object store hands out.
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusForbidden)

			return
		}

		w.WriteHeader(http.StatusPartialContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func onlineLinter(u *upstream) *Linter {
	l := NewLinter(host.NewFake())
	l.SetOnline(u.Client(), "brrito/test")

	return l
}

func TestLint_Online(t *testing.T) {
	u := newUpstream(t)

	report, err := onlineLinter(u).Lint(context.Background(), Target{Name: "app", FS: toFS(newFiles(u.host()))})
	require.NoError(t, err)
	assert.Empty(t, report.Findings)

	// The newest version alone is asked for, and nothing is downloaded: a
	// GET is of the first byte, to a server that takes no HEAD.
	u.mu.Lock()
	defer u.mu.Unlock()

	for _, req := range u.requests {
		assert.NotContains(t, req, "/gone/", "an older version is not asked for")

		if strings.HasPrefix(req, http.MethodGet) && !strings.HasPrefix(req, "GET /token") {
			assert.True(t, strings.HasSuffix(req, " bytes=0-0"), req)
		}
	}

	assert.Contains(t, u.requests, "HEAD /ok/app-1.1.0-amd64.tar.gz ")
	assert.Contains(t, u.requests, "GET /nohead/app-1.1.0-arm64.tar.gz bytes=0-0")
	assert.Contains(t, u.requests, "HEAD /v2/example/app/manifests/"+testDigest+" ")
}

func TestLint_Online_Gone(t *testing.T) {
	u := newUpstream(t)

	files := newFiles(u.host())
	files["versions.lock"] = strings.Replace(files["versions.lock"], "/ok/app-1.1.0-amd64", "/gone/app-1.1.0-amd64", 1)
	files["versions.lock"] = strings.Replace(files["versions.lock"], testDigest, "sha256:"+strings.Repeat("c", 64), 1)

	report, err := onlineLinter(u).Lint(context.Background(), Target{Name: "app", FS: toFS(files)})
	require.NoError(t, err)
	require.Equal(t, []string{"error online", "error online"}, codes(report))

	assert.Equal(t, "versions.lock", report.Findings[0].File)
	assert.Equal(t, "version 1.1.0: https://"+u.host()+"/gone/app-1.1.0-amd64.tar.gz: answered 404 Not Found", report.Findings[0].Message)
	assert.Equal(t, "version 1.1.0: "+u.host()+"/example/app:1.1.0@sha256:"+strings.Repeat("c", 64)+": the registry has no image of the digest", report.Findings[1].Message)
	assert.True(t, report.Findings[0].Fails(false), "a pin upstream no longer serves fails an install")
}

// A HEAD a server refuses as forbidden is asked again as a GET of a byte.
func TestLint_Online_Signed(t *testing.T) {
	u := newUpstream(t)

	files := newFiles(u.host())
	files["versions.lock"] = strings.Replace(files["versions.lock"], "/ok/app-1.1.0-amd64", "/signed/app-1.1.0-amd64", 1)

	report, err := onlineLinter(u).Lint(context.Background(), Target{Name: "app", FS: toFS(files)})
	require.NoError(t, err)
	assert.Empty(t, report.Findings)

	u.mu.Lock()
	defer u.mu.Unlock()
	assert.Contains(t, u.requests, "GET /signed/app-1.1.0-amd64.tar.gz bytes=0-0")
}

// A run that is stopped is lint's failure, and blames no URL.
func TestLint_Online_Canceled(t *testing.T) {
	u := newUpstream(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	report, err := onlineLinter(u).Lint(ctx, Target{Name: "app", FS: toFS(newFiles(u.host()))})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, report.Findings)
}

// A server that does not answer is a finding, and so is one that sends a
// token realm brrito would not send a request to.
func TestLint_Online_Unreachable(t *testing.T) {
	u := newUpstream(t)
	files := newFiles(u.host())
	u.Close()

	report, err := onlineLinter(u).Lint(context.Background(), Target{Name: "app", FS: toFS(files)})
	require.NoError(t, err)
	require.Len(t, report.Findings, 3)

	for _, f := range report.Findings {
		assert.Contains(t, f.Message, "no answer")
	}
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

func TestOnline_Token_Realm(t *testing.T) {
	o := &online{client: http.DefaultClient}

	_, err := o.token(context.Background(), `Bearer realm="http://registry.test/token"`)
	assert.ErrorContains(t, err, "not an https url")

	_, err = o.token(context.Background(), `Basic realm="registry"`)
	assert.ErrorContains(t, err, "wants a login brrito does not have")
}

func TestSplitImage(t *testing.T) {
	tests := []struct {
		image, registry, repository string
	}{
		{"ghcr.io/hotio/sonarr:release-4.0.20.3014", "ghcr.io", "hotio/sonarr"},
		{"127.0.0.1:5000/example/app:1.0.0", "127.0.0.1:5000", "example/app"},
		{"localhost/app:1", "localhost", "app"},
		{"linuxserver/sonarr:4", "registry-1.docker.io", "linuxserver/sonarr"},
		{"nginx:1.27", "registry-1.docker.io", "library/nginx"},
		{"docker.io/library/nginx:1.27", "registry-1.docker.io", "library/nginx"},
		{"docker.io/nginx:1.27", "registry-1.docker.io", "library/nginx"},
	}
	for _, tt := range tests {
		registry, repository := splitImage(tt.image)
		assert.Equal(t, tt.registry, registry, tt.image)
		assert.Equal(t, tt.repository, repository, tt.image)
	}
}
