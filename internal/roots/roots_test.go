package roots

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/internal/store"
	"github.com/autobrr/bale/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	noPackage = "the machine has no CA certificates to check the server against, which the ca-certificates package installs"
	noEnv     = "the machine has no CA certificates to check the server against where SSL_CERT_FILE and SSL_CERT_DIR point"
)

// newServer returns a server that answers over TLS, and the certificate
// that vouches for it, as PEM. No machine trusts it.
func newServer(t *testing.T) (*httptest.Server, []byte) {
	t.Helper()

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello")
	}))
	// It logs each handshake a client gave up on, which the tests ask for.
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)

	return server, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
}

// otherCA returns a certificate that vouches for nothing the tests ask.
func otherCA(t *testing.T) []byte {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "another authority"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// newTransport returns a transport in a process that found no certificates
// at its first look, on a machine with the environment env.
func newTransport(t *testing.T, f *host.Fake, env map[string]string) *Transport {
	t.Helper()

	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)

	transport := NewTransport(base, f, func(key string) string { return env[key] })
	transport.system = func() (*x509.CertPool, error) { return x509.NewCertPool(), nil }

	return transport
}

// get asks the URL through the transport and returns the body.
func get(t *testing.T, transport http.RoundTripper, url string) (string, error) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)

	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return "", err
	}

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return string(body), nil
}

// The bug this package is for: the certificates arrive while the process
// runs, and the same client has to see them.
func TestTransport_CertificatesArrive(t *testing.T) {
	server, ca := newServer(t)
	f := host.NewFake()
	transport := newTransport(t, f, nil)

	// A machine without the package has neither the bundle nor its
	// directory, and the error says what is missing.
	_, err := get(t, transport, server.URL)
	require.ErrorContains(t, err, noPackage)

	_, unknown := errors.AsType[x509.UnknownAuthorityError](err)
	assert.True(t, unknown, "the cause stays in the chain: %v", err)

	// The package arrives, as an apply installs it.
	require.NoError(t, f.MkdirAll(dir, 0o755))
	require.NoError(t, f.WriteFile(bundle, ca, 0o644))

	body, err := get(t, transport, server.URL)
	require.NoError(t, err)
	assert.Equal(t, "hello", body)

	// What was found is kept for the rest of the run, as Go keeps its own.
	require.NoError(t, f.Remove(bundle))

	_, err = get(t, transport, server.URL)
	assert.NoError(t, err)
}

// The store downloads through it: the first download of a run fails for
// want of certificates and says so, and the next one, after the package
// came, is stored.
func TestTransport_Download(t *testing.T) {
	const program = "#!/bin/sh\necho hello\n"

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, program)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)

	f := host.NewFake()
	s := store.NewStore(f, &http.Client{Transport: newTransport(t, f, nil)}, "/opt/bale/store", "/var/lib/bale/cache")

	sum := sha256.Sum256([]byte(program))
	artifact := store.Artifact{
		App:     "hello",
		Version: "1.0.0",
		URL:     server.URL + "/hello",
		SHA256:  hex.EncodeToString(sum[:]),
		Format:  store.FormatBinary,
		Bins:    []string{"hello"},
	}

	_, err := s.Add(t.Context(), artifact)
	require.EqualError(t, err, "could not download: "+artifact.URL+": "+noPackage+": tls: failed to verify certificate: x509: certificate signed by unknown authority")

	require.NoError(t, f.MkdirAll(dir, 0o755))
	require.NoError(t, f.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o644))

	stored, err := s.Add(t.Context(), artifact)
	require.NoError(t, err)

	data, err := f.ReadFile(stored + "/bin/hello")
	require.NoError(t, err)
	assert.Equal(t, program, string(data))
}

func TestTransport_Load(t *testing.T) {
	server, ca := newServer(t)
	other := otherCA(t)

	tests := []struct {
		name  string
		files map[string][]byte
		env   map[string]string
		// fails is what the error holds, empty for a request that the
		// server answers.
		fails string
	}{
		{
			name:  "the bundle",
			files: map[string][]byte{bundle: ca},
		},
		{
			name:  "a bundle of several",
			files: map[string][]byte{bundle: append(append([]byte("# a comment\n"), other...), ca...)},
		},
		{
			// An admin's own CA, dropped into the directory by hand.
			name:  "the directory alone",
			files: map[string][]byte{dir + "/mine.pem": ca},
		},
		{
			name: "a directory with other files",
			files: map[string][]byte{
				dir + "/README":         []byte("no certificate\n"),
				dir + "/java/cacerts":   []byte("binary"),
				dir + "/other.pem":      other,
				dir + "/mine.pem":       ca,
				dir + "/0a1b2c3d.0":     ca,
				bundle:                  other,
				"/etc/ssl/openssl.cnf":  []byte("[req]\n"),
				"/etc/ssl/private/none": nil,
			},
		},
		{
			name:  "certificates that vouch for another server",
			files: map[string][]byte{bundle: other},
			// The machine has certificates, so the error is Go's alone.
			fails: "certificate signed by unknown authority",
		},
		{
			name:  "a bundle that holds none",
			files: map[string][]byte{bundle: []byte("no certificate\n")},
			fails: noPackage,
		},
		{
			name:  "SSL_CERT_FILE",
			files: map[string][]byte{"/srv/ca.pem": ca},
			env:   map[string]string{envFile: "/srv/ca.pem"},
		},
		{
			// As in Go, the file takes the bundle's place.
			name:  "SSL_CERT_FILE in place of the bundle",
			files: map[string][]byte{bundle: ca, "/srv/ca.pem": other},
			env:   map[string]string{envFile: "/srv/ca.pem", envDir: "/srv/none"},
			fails: "certificate signed by unknown authority",
		},
		{
			name:  "SSL_CERT_FILE that is missing",
			files: map[string][]byte{},
			env:   map[string]string{envFile: "/srv/ca.pem"},
			fails: noEnv,
		},
		{
			// And as in Go, the directory is still read beside it.
			name:  "SSL_CERT_FILE with the directory",
			files: map[string][]byte{dir + "/mine.pem": ca, "/srv/ca.pem": other},
			env:   map[string]string{envFile: "/srv/ca.pem"},
		},
		{
			name:  "SSL_CERT_DIR with two directories",
			files: map[string][]byte{"/srv/b/mine.pem": ca, "/srv/a/other.pem": other},
			env:   map[string]string{envDir: "/srv/a:/srv/none:/srv/b"},
		},
		{
			name:  "SSL_CERT_DIR in place of the directory",
			files: map[string][]byte{dir + "/mine.pem": ca, "/srv/a/README": []byte("none")},
			env:   map[string]string{envDir: "/srv/a"},
			fails: noEnv,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()

			for name, data := range tt.files {
				require.NoError(t, f.MkdirAll(filepath.Dir(name), 0o755))
				require.NoError(t, f.WriteFile(name, data, 0o644))
			}

			body, err := get(t, newTransport(t, f, tt.env), server.URL)
			if tt.fails != "" {
				require.ErrorContains(t, err, tt.fails)

				if tt.fails != noPackage && tt.fails != noEnv {
					assert.NotContains(t, err.Error(), "the machine has no CA certificates")
				}

				return
			}

			require.NoError(t, err)
			assert.Equal(t, "hello", body)
		})
	}
}

// A process that found certificates at its first look checks as Go does,
// and reads nothing itself: what Go found holds whatever an admin added.
func TestTransport_SystemCertificates(t *testing.T) {
	server, ca := newServer(t)

	f := host.NewFake()
	require.NoError(t, f.MkdirAll(dir, 0o755))
	require.NoError(t, f.WriteFile(bundle, ca, 0o644))

	transport := newTransport(t, f, nil)
	transport.system = func() (*x509.CertPool, error) {
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(otherCA(t))

		return pool, nil
	}

	used, trusted := transport.transport()
	assert.Same(t, transport.base, used)
	assert.True(t, trusted)

	// The bundle would vouch for the server, and is not what is asked.
	_, err := get(t, transport, server.URL)
	require.ErrorContains(t, err, "certificate signed by unknown authority")
	assert.NotContains(t, err.Error(), "the machine has no CA certificates")
}

// When Go could not read the certificates at all, bale reads them itself
// as well.
func TestTransport_SystemFails(t *testing.T) {
	server, ca := newServer(t)

	f := host.NewFake()
	require.NoError(t, f.MkdirAll(dir, 0o755))
	require.NoError(t, f.WriteFile(bundle, ca, 0o644))

	transport := newTransport(t, f, nil)
	transport.system = func() (*x509.CertPool, error) { return nil, errors.New("permission denied") }

	body, err := get(t, transport, server.URL)
	require.NoError(t, err)
	assert.Equal(t, "hello", body)
}

// A bundle that is there and cannot be read is no machine without the
// package, and the error says what could not be read.
func TestTransport_Unreadable(t *testing.T) {
	server, ca := newServer(t)

	f := host.NewFake()
	require.NoError(t, f.MkdirAll(bundle, 0o755))

	transport := newTransport(t, f, nil)

	_, err := get(t, transport, server.URL)
	require.ErrorContains(t, err, "the machine's CA certificates, which the server is checked against, could not be read: could not read file: "+bundle)
	assert.NotContains(t, err.Error(), "package installs")

	// A certificate from elsewhere is enough, as it is for Go.
	require.NoError(t, f.WriteFile(dir+"/mine.pem", ca, 0o644))

	_, err = get(t, transport, server.URL)
	require.NoError(t, err)

	// And so is a directory that cannot be read, beside a bundle.
	f = host.NewFake()
	require.NoError(t, f.MkdirAll("/etc/ssl", 0o755))
	require.NoError(t, f.WriteFile(dir, []byte("no directory"), 0o644))

	transport = newTransport(t, f, map[string]string{envFile: "/srv/ca.pem"})

	_, err = get(t, transport, server.URL)
	require.ErrorContains(t, err, "could not be read: could not read directory: "+dir)

	require.NoError(t, f.MkdirAll("/srv", 0o755))
	require.NoError(t, f.WriteFile("/srv/ca.pem", ca, 0o644))

	_, err = get(t, transport, server.URL)
	require.NoError(t, err)
}

// A transport that names its own certificates keeps them.
func TestTransport_OwnCertificates(t *testing.T) {
	server, _ := newServer(t)

	base, ok := server.Client().Transport.(*http.Transport)
	require.True(t, ok)

	transport := NewTransport(base, host.NewFake(), func(string) string { return "" })
	transport.system = func() (*x509.CertPool, error) { return x509.NewCertPool(), nil }

	used, trusted := transport.transport()
	assert.Same(t, base, used)
	assert.True(t, trusted)

	body, err := get(t, transport, server.URL)
	require.NoError(t, err)
	assert.Equal(t, "hello", body)
}

// The settings of the transport it was given hold once it has certificates,
// HTTP/2 among them, which the default transport asks for.
func TestTransport_KeepsSettings(t *testing.T) {
	var proto string

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		proto = req.Proto
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	f := host.NewFake()
	require.NoError(t, f.MkdirAll(dir, 0o755))
	require.NoError(t, f.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o644))

	transport := newTransport(t, f, nil)
	transport.base.ResponseHeaderTimeout = time.Minute
	transport.base.ForceAttemptHTTP2 = true

	used, trusted := transport.transport()
	require.True(t, trusted)
	t.Cleanup(used.CloseIdleConnections)

	assert.NotSame(t, transport.base, used)
	assert.Equal(t, time.Minute, used.ResponseHeaderTimeout)

	again, _ := transport.transport()
	assert.Same(t, used, again)

	_, err := get(t, transport, server.URL)
	require.NoError(t, err)
	assert.Equal(t, "HTTP/2.0", proto)

	// The one it was given is left without certificates of its own.
	if config := transport.base.TLSClientConfig; config != nil {
		assert.Nil(t, config.RootCAs)
	}
}

// Without certificates, a request that needs none goes through, and one
// that fails for another reason says so alone.
func TestTransport_NoCertificates(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "plain")
	}))
	defer plain.Close()

	transport := newTransport(t, host.NewFake(), nil)

	body, err := get(t, transport, plain.URL)
	require.NoError(t, err)
	assert.Equal(t, "plain", body)

	gone, _ := newServer(t)
	gone.Close()

	_, err = get(t, transport, gone.URL)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "the machine has no CA certificates")
}
