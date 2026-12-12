package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"time"

	"github.com/autobrr/brrito/pkg/errors"
)

// Fake is a certificate authority for tests. It signs what it is asked for
// itself and asks no one whether the machine answers for the name.
type Fake struct {
	// Now is the time a certificate starts at. Without one it is the
	// time of the call.
	Now func() time.Time
	// Lifetime is how long a certificate is good for. Without one it is
	// ninety days, as Let's Encrypt gives.
	Lifetime time.Duration
	// Err makes Obtain fail, as an authority that cannot reach the machine
	// does.
	Err error

	// Asked lists the calls, each as "server email domain".
	Asked []string

	serial int64
}

// Obtain returns a certificate for domain and its key, as PEM.
func (f *Fake) Obtain(_ context.Context, _, server, email, domain string) (chain, key []byte, err error) {
	f.Asked = append(f.Asked, server+" "+email+" "+domain)

	if f.Err != nil {
		return nil, nil, f.Err
	}

	now := time.Now()
	if f.Now != nil {
		now = f.Now()
	}

	lifetime := f.Lifetime
	if lifetime == 0 {
		lifetime = 90 * 24 * time.Hour
	}

	f.serial++

	return SelfSigned(domain, f.serial, now, now.Add(lifetime))
}

// SelfSigned returns a certificate for domain that vouches for itself, and
// its key, both as PEM.
func SelfSigned(domain string, serial int64, from, until time.Time) (chain, key []byte, err error) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, errors.Wrap(err, "could not make a key")
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     []string{domain},
		NotBefore:    from,
		NotAfter:     until,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	if err != nil {
		return nil, nil, errors.Wrap(err, "could not sign a certificate")
	}

	encoded, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return nil, nil, errors.Wrap(err, "could not encode a key")
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), nil
}
