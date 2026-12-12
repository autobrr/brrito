// Package roots lets bale's HTTP clients check a server against the CA
// certificates the machine has now.
//
// Go reads the machine's certificates once per process, at the first
// connection it checks, and keeps what it found. A minimal image has none
// until the ca-certificates package is installed. An apply that installs the
// package would still fail every download after it, for as long as it runs.
package roots

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"io/fs"
	"net/http"
	"path/filepath"
	"sync"

	"github.com/autobrr/bale/pkg/errors"
)

const (
	// Package is the apt package that holds the certificates.
	Package = "ca-certificates"

	// Where Go looks on Debian and Ubuntu, the only places bale runs: one
	// file with every certificate, and the directory it is made from.
	bundle = "/etc/ssl/certs/ca-certificates.crt"
	dir    = "/etc/ssl/certs"

	// What Go and OpenSSL read in place of the two, when set.
	envFile = "SSL_CERT_FILE"
	envDir  = "SSL_CERT_DIR"
)

type files interface {
	ReadFile(name string) ([]byte, error)
	ReadDir(name string) ([]string, error)
}

// Transport sends requests through an http.Transport, and checks a server
// against the machine's certificates even when the process started without
// any.
//
// On a machine that has certificates when the process first looks, it is the
// transport it was given, and Go checks as it always does. That keeps a CA
// an admin added to the system's store, and whatever else Go reads. Only
// when Go found none does it read them itself, before each request until
// there are some.
type Transport struct {
	base   *http.Transport
	files  files
	getenv func(key string) string
	// system is what Go found at the process's first look.
	system func() (*x509.CertPool, error)

	m sync.Mutex
	// trusted is the transport once there are certificates to check
	// against, and nil until then.
	trusted *http.Transport
	// unread is why the last look found no certificates, when that was a
	// file or a directory that is there and could not be read.
	unread error
}

// NewTransport returns a transport that sends requests as base does. A base
// that names its own certificates is used as it is. getenv reads the
// environment, for SSL_CERT_FILE and SSL_CERT_DIR.
func NewTransport(base *http.Transport, f files, getenv func(key string) string) *Transport {
	return &Transport{base: base, files: f, getenv: getenv, system: x509.SystemCertPool}
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	transport, trusted := t.transport()

	resp, err := transport.RoundTrip(req)
	if err != nil && !trusted && unverified(err) {
		return nil, errors.Wrap(err, "%s", t.missing())
	}

	return resp, err //nolint:wrapcheck // It stands in for the transport, whose error the client wraps.
}

// transport returns the transport to send a request through, and whether it
// has certificates to check a server against.
func (t *Transport) transport() (*http.Transport, bool) {
	t.m.Lock()
	defer t.m.Unlock()

	if t.trusted != nil {
		return t.trusted, true
	}

	if t.base.TLSClientConfig != nil && t.base.TLSClientConfig.RootCAs != nil {
		t.trusted = t.base

		return t.trusted, true
	}

	if pool, err := t.system(); err == nil && !empty(pool) {
		t.trusted = t.base

		return t.trusted, true
	}

	pool, err := t.load()
	t.unread = err

	if empty(pool) {
		// Without certificates a request over https fails, and one over
		// http needs none.
		return t.base, false
	}

	trusted := t.base.Clone()
	if trusted.TLSClientConfig == nil {
		trusted.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}

	trusted.TLSClientConfig.RootCAs = pool
	t.trusted = trusted

	return t.trusted, true
}

// load reads the machine's certificates the way Go does at its first look:
// the bundle, then every file of the directory, each of which may hold
// certificates or not. As there, a bundle or a directory that is missing
// adds none, and one that is there and cannot be read is the error, which
// counts only when no certificate was found.
func (t *Transport) load() (*x509.CertPool, error) {
	var (
		pool   = x509.NewCertPool()
		unread error
	)

	data, err := t.files.ReadFile(cmp.Or(t.getenv(envFile), bundle))

	switch {
	case err == nil:
		pool.AppendCertsFromPEM(data)
	case !errors.Is(err, fs.ErrNotExist):
		unread = err
	}

	// The directory holds each certificate under two names and the bundle
	// as well. The pool keeps a certificate once.
	for _, name := range filepath.SplitList(cmp.Or(t.getenv(envDir), dir)) {
		entries, err := t.files.ReadDir(name)
		if err != nil {
			if unread == nil && !errors.Is(err, fs.ErrNotExist) {
				unread = err
			}

			continue
		}

		// An entry can be a directory, or a link that leads nowhere.
		for _, entry := range entries {
			if data, err := t.files.ReadFile(filepath.Join(name, entry)); err == nil {
				pool.AppendCertsFromPEM(data)
			}
		}
	}

	return pool, unread
}

// missing says why there are no certificates, for the error of a request
// that failed without them.
func (t *Transport) missing() string {
	t.m.Lock()
	defer t.m.Unlock()

	if t.unread != nil {
		return "the machine's CA certificates, which the server is checked against, could not be read: " + t.unread.Error()
	}

	if t.getenv(envFile) != "" || t.getenv(envDir) != "" {
		return "the machine has no CA certificates to check the server against where " + envFile + " and " + envDir + " point"
	}

	return "the machine has no CA certificates to check the server against, which the " + Package + " package installs"
}

func empty(pool *x509.CertPool) bool {
	return pool.Equal(x509.NewCertPool())
}

// unverified reports whether a request failed for want of a certificate
// that vouches for the server's.
func unverified(err error) bool {
	_, ok := errors.AsType[x509.UnknownAuthorityError](err)

	return ok
}
