// Package acme asks a certificate authority for certificates, over ACME. It
// proves that the machine answers for a name over HTTP: the authority asks
// port 80 for a file, which this package writes where the proxy hands it
// out.
package acme

import (
	"context"
	"crypto"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"

	"github.com/autobrr/bale/pkg/errors"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/lego"
	legolog "github.com/go-acme/lego/v5/log"
	"github.com/go-acme/lego/v5/registration"
)

const (
	// The answer is for the authority and the proxy's workers to read.
	answerMode fs.FileMode = 0o644
	// The account's key signs every request to the authority.
	accountMode fs.FileMode = 0o600
)

type files interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
}

// Client gets certificates from an authority.
type Client struct {
	files files
	// transport stands in for the transport lego talks to the authority
	// through, which it is given. Nil leaves lego's.
	transport func(base *http.Transport) http.RoundTripper
	// answers is where the answer for a token goes.
	answers   func(token string) string
	userAgent string
}

// NewClient returns a client that writes the answer for a token to the
// path answers gives, where the proxy serves /.well-known/acme-challenge/
// from. It talks to the authority through what transport makes of lego's
// own transport, and through lego's own when transport is nil.
func NewClient(f files, transport func(base *http.Transport) http.RoundTripper, answers func(token string) string, userAgent string) *Client {
	// lego logs each step it takes to the process's standard error. bale
	// says what it does itself, and reports what lego returns.
	legolog.SetDefault(slog.New(slog.DiscardHandler))

	return &Client{files: f, transport: transport, answers: answers, userAgent: userAgent}
}

// account is bale's account with one authority, as its file keeps it.
type account struct {
	Server string `json:"server"`
	Email  string `json:"email,omitzero"`
	// Key is the account's private key, as PEM.
	Key string `json:"key"`
	// URL is what the authority calls the account.
	URL string `json:"url"`

	key crypto.Signer
}

func (a *account) GetEmail() string {
	return a.Email
}

func (a *account) GetRegistration() *acme.ExtendedAccount {
	if a.URL == "" {
		return nil
	}

	return &acme.ExtendedAccount{Location: a.URL}
}

func (a *account) GetPrivateKey() crypto.Signer {
	return a.key
}

// Obtain asks the authority at server for a certificate for domain, and
// returns it, with the certificates that vouch for it after it, and its
// key, both as PEM. accountPath is the file the account with the authority
// is kept in, which Obtain makes at the first call.
//
// Making an account agrees to the authority's terms of service.
func (c *Client) Obtain(ctx context.Context, accountPath, server, email, domain string) (chain, key []byte, err error) {
	user, err := c.account(accountPath, server, email)
	if err != nil {
		return nil, nil, err
	}

	chain, key, err = c.obtain(ctx, user, accountPath, domain)
	if !unknownAccount(err) {
		return chain, key, err
	}

	// The authority has no such account: it closed it, or it is a test
	// authority that started over. A new one takes its place.
	if user, err = newAccount(server, email); err != nil {
		return nil, nil, err
	}

	return c.obtain(ctx, user, accountPath, domain)
}

// unknownAccount reports whether the authority turned a request down since
// it does not know the account that signed it.
func unknownAccount(err error) bool {
	problem, ok := errors.AsType[*acme.ProblemDetails](err)

	return ok && problem.Type == acme.AccountDoesNotExistErrorType
}

func (c *Client) obtain(ctx context.Context, user *account, accountPath, domain string) (chain, key []byte, err error) {
	config := lego.NewConfig(user)
	config.CADirURL = user.Server
	config.UserAgent = c.userAgent

	// lego's client keeps its timeouts, and the certificates LEGO_CA_* name.
	if base, ok := config.HTTPClient.Transport.(*http.Transport); ok && c.transport != nil {
		config.HTTPClient.Transport = c.transport(base)
	}

	client, err := lego.NewClient(config)
	if err != nil {
		return nil, nil, errors.Wrap(err, "could not reach the certificate authority: %s", user.Server)
	}

	// The authority gets one way to ask, the one the proxy answers.
	client.Challenge.Remove(challenge.TLSALPN01)
	client.Challenge.Remove(challenge.DNS01)

	if err := client.Challenge.SetHTTP01Provider(&answerer{files: c.files, path: c.answers}); err != nil {
		return nil, nil, errors.Wrap(err, "could not set up the proof for the certificate authority")
	}

	if user.URL == "" {
		if err := c.register(ctx, client, user, accountPath); err != nil {
			return nil, nil, err
		}
	}

	issued, err := client.Certificate.Obtain(ctx, certificate.ObtainRequest{
		Domains: []string{domain},
		Bundle:  true,
		KeyType: certcrypto.EC256,
	})
	if err != nil {
		return nil, nil, errors.Wrap(err, "the certificate authority gave no certificate")
	}

	return issued.Certificate, issued.PrivateKey, nil
}

// register makes the account with the authority and keeps it, so the next
// certificate comes from the same one.
func (c *Client) register(ctx context.Context, client *lego.Client, user *account, accountPath string) error {
	registered, err := client.Registration.Register(ctx, registration.RegisterOptions{TermsOfServiceAgreed: true})
	if err != nil {
		return errors.Wrap(err, "could not make an account with the certificate authority: %s", user.Server)
	}

	user.URL = registered.Location

	encoded, err := json.Marshal(user)
	if err != nil {
		return errors.Wrap(err, "could not encode the account with the certificate authority")
	}

	if err := c.files.MkdirAll(filepath.Dir(accountPath), 0o700); err != nil {
		return errors.Wrap(err, "could not keep the account with the certificate authority: %s", accountPath)
	}

	if err := c.files.WriteFile(accountPath, append(encoded, '\n'), accountMode); err != nil {
		return errors.Wrap(err, "could not keep the account with the certificate authority: %s", accountPath)
	}

	return nil
}

// account returns the account its file holds, or a new one with a key and
// no URL yet when there is none for this authority and email. An account is
// one authority's, and its email is part of what was registered.
func (c *Client) account(accountPath, server, email string) (*account, error) {
	data, err := c.files.ReadFile(accountPath)

	switch {
	case err == nil:
		kept := &account{}

		if err := json.Unmarshal(data, kept); err != nil {
			return nil, errors.Wrap(err, "could not read the account with the certificate authority, which bale makes anew once the file is gone: %s", accountPath)
		}

		if kept.Server != server || kept.Email != email {
			break
		}

		if kept.key, err = parseKey(kept.Key); err != nil {
			return nil, errors.Wrap(err, "could not read the account with the certificate authority, which bale makes anew once the file is gone: %s", accountPath)
		}

		return kept, nil
	case !errors.Is(err, fs.ErrNotExist):
		return nil, errors.Wrap(err, "could not read the account with the certificate authority: %s", accountPath)
	}

	return newAccount(server, email)
}

// newAccount makes an account with a key of its own, which the authority
// has yet to hear of.
func newAccount(server, email string) (*account, error) {
	key, err := certcrypto.GeneratePrivateKey(certcrypto.EC256)
	if err != nil {
		return nil, errors.Wrap(err, "could not make a key for the account with the certificate authority")
	}

	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode the key of the account with the certificate authority")
	}

	return &account{
		Server: server,
		Email:  email,
		Key:    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		key:    key,
	}, nil
}

func parseKey(text string) (crypto.Signer, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("the key is no PEM")
	}

	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.Wrap(err, "could not parse the key")
	}

	key, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, errors.New("the key signs nothing")
	}

	return key, nil
}

// answerer puts the answer to the authority's question where the proxy
// hands it out, and takes it away once the authority has asked.
type answerer struct {
	files files
	path  func(token string) string
}

// A token is base64url, as RFC 8555 has it. It names a file, so one that
// could name a file elsewhere is refused, whatever the authority says.
var rxpToken = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (a *answerer) Present(_ context.Context, _, token, keyAuth string) error {
	if !rxpToken.MatchString(token) {
		return errors.New("the certificate authority gave a token that is none: '%s'", token)
	}

	name := a.path(token)

	if err := a.files.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return errors.Wrap(err, "could not write the answer for the certificate authority: %s", name)
	}

	if err := a.files.WriteFile(name, []byte(keyAuth), answerMode); err != nil {
		return errors.Wrap(err, "could not write the answer for the certificate authority: %s", name)
	}

	return nil
}

func (a *answerer) CleanUp(_ context.Context, _, token, _ string) error {
	if !rxpToken.MatchString(token) {
		return nil
	}

	if err := a.files.Remove(a.path(token)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove the answer for the certificate authority")
	}

	return nil
}
