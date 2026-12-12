package acme

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io/fs"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testAccount = "/var/lib/bale/acme/account.json"
	testServer  = "https://acme.example.com/directory"
	testAnswers = "/var/lib/bale/acme-challenge"
)

func answers(token string) string {
	return testAnswers + "/" + token
}

func TestAnswerer(t *testing.T) {
	f := host.NewFake()
	a := &answerer{files: f, path: answers}

	// The answer is where the proxy hands it out, for its workers to read.
	require.NoError(t, a.Present(t.Context(), "box.example.com", "abc_DEF-123", "abc_DEF-123.thumbprint"))

	data, err := f.ReadFile(testAnswers + "/abc_DEF-123")
	require.NoError(t, err)
	assert.Equal(t, "abc_DEF-123.thumbprint", string(data))

	info, err := f.Stat(testAnswers + "/abc_DEF-123")
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o644), info.Mode.Perm())

	// It goes once the authority has asked, and twice is no error.
	require.NoError(t, a.CleanUp(t.Context(), "box.example.com", "abc_DEF-123", ""))
	require.NoError(t, a.CleanUp(t.Context(), "box.example.com", "abc_DEF-123", ""))

	_, err = f.Stat(testAnswers + "/abc_DEF-123")
	require.ErrorIs(t, err, fs.ErrNotExist)

	// A token names a file, so one that could name a file elsewhere is
	// refused, and nothing is removed for it.
	require.NoError(t, f.MkdirAll("/etc", 0o755))
	require.NoError(t, f.WriteFile("/etc/passwd", []byte("root\n"), 0o644))

	for _, token := range []string{"", "../../../etc/passwd", "a/b", "a.b", "a b", ".."} {
		require.ErrorContains(t, a.Present(t.Context(), "box.example.com", token, "x"), "gave a token that is none", "%q", token)
		require.NoError(t, a.CleanUp(t.Context(), "box.example.com", token, "x"), "%q", token)
	}

	data, err = f.ReadFile("/etc/passwd")
	require.NoError(t, err)
	assert.Equal(t, "root\n", string(data))
}

func TestClient_Account(t *testing.T) {
	f := host.NewFake()
	c := NewClient(f, nil, answers, "bale/test")

	// Without a file the account is new: a key, and no name with the
	// authority yet. Nothing is kept until the authority knows it.
	made, err := c.account(testAccount, testServer, "me@example.com")
	require.NoError(t, err)
	assert.Equal(t, "me@example.com", made.GetEmail())
	assert.NotNil(t, made.GetPrivateKey())
	assert.Nil(t, made.GetRegistration())

	_, err = f.Stat(testAccount)
	require.ErrorIs(t, err, fs.ErrNotExist)

	require.NoError(t, f.MkdirAll("/var/lib/bale/acme", 0o700))
	require.NoError(t, f.WriteFile(testAccount, []byte(`{"server":"`+testServer+`","email":"me@example.com","key":`+strconv.Quote(made.Key)+`,"url":"https://acme.example.com/acct/1"}`), 0o600))

	// The same authority and address get the account that is kept.
	kept, err := c.account(testAccount, testServer, "me@example.com")
	require.NoError(t, err)
	assert.Equal(t, "https://acme.example.com/acct/1", kept.GetRegistration().Location)
	assert.Equal(t, made.Key, kept.Key)
	assert.NotNil(t, kept.GetPrivateKey())

	// An account is one authority's, and its address is part of it.
	for _, other := range [][2]string{{testServer, "you@example.com"}, {testServer, ""}, {"https://other.example.com/directory", "me@example.com"}} {
		fresh, err := c.account(testAccount, other[0], other[1])
		require.NoError(t, err)
		assert.Nil(t, fresh.GetRegistration())
		assert.NotEqual(t, made.Key, fresh.Key)
	}

	for name, content := range map[string]string{
		"no JSON":       "gone",
		"no key":        `{"server":"` + testServer + `","email":"me@example.com","key":"none","url":"x"}`,
		"a key of none": `{"server":"` + testServer + `","email":"me@example.com","key":"-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n","url":"x"}`,
	} {
		require.NoError(t, f.WriteFile(testAccount, []byte(content), 0o600))

		_, err = c.account(testAccount, testServer, "me@example.com")
		require.ErrorContains(t, err, "could not read the account with the certificate authority, which bale makes anew once the file is gone: "+testAccount, name)
	}
}

// down is an authority that cannot be reached.
type down struct{}

func (down) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no route to host")
}

func TestClient_Obtain_Unreachable(t *testing.T) {
	f := host.NewFake()
	var base *http.Transport

	c := NewClient(f, func(given *http.Transport) http.RoundTripper {
		base = given

		return down{}
	}, answers, "bale/test")

	_, _, err := c.Obtain(t.Context(), testAccount, testServer, "", "box.example.com")
	require.ErrorContains(t, err, "could not reach the certificate authority: "+testServer)
	require.ErrorContains(t, err, "no route to host")

	// The transport it asks through is made of lego's, which holds lego's
	// timeouts.
	require.NotNil(t, base)
	assert.NotZero(t, base.ResponseHeaderTimeout)

	// No account is kept that the authority never heard of.
	_, err = f.Stat(testAccount)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestFake(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	authority := &Fake{Now: func() time.Time { return from }, Lifetime: time.Hour}

	chain, key, err := authority.Obtain(t.Context(), testAccount, testServer, "me@example.com", "box.example.com")
	require.NoError(t, err)
	assert.Equal(t, []string{testServer + " me@example.com box.example.com"}, authority.Asked)

	_, err = tls.X509KeyPair(chain, key)
	require.NoError(t, err)

	block, _ := pem.Decode(chain)
	require.NotNil(t, block)

	leaf, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	require.NoError(t, leaf.VerifyHostname("box.example.com"))
	assert.Equal(t, from, leaf.NotBefore)
	assert.Equal(t, from.Add(time.Hour), leaf.NotAfter)

	authority.Err = errors.New("down")

	_, _, err = authority.Obtain(t.Context(), testAccount, testServer, "", "box.example.com")
	require.ErrorContains(t, err, "down")
	assert.Len(t, authority.Asked, 2)
}
