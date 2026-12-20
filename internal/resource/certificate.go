package resource

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/pkg/errors"
)

const KindCertificate = "certificate"

const (
	// The files of a certificate, named as certbot names them.
	certificateChain = "fullchain.pem"
	certificateKey   = "privkey.pem"
	// certificateAuthority holds the directory URL of the authority that
	// gave the certificate. Nothing in a certificate names it.
	certificateAuthority = "authority"

	// The key is root's alone. nginx reads it before it drops to its
	// workers' user.
	certificateDirMode   fs.FileMode = 0o700
	certificateChainMode fs.FileMode = 0o644
	certificateKeyMode   fs.FileMode = 0o600

	// The proxy's workers read the probe, as they read the authority's
	// answer.
	probeMode fs.FileMode = 0o644
	// probeTimeout is how long a reload of the proxy has to take the
	// server that answers the authority. A reload takes well under a
	// second; a machine that runs behind takes longer.
	probeTimeout = 30 * time.Second
	probeEvery   = 100 * time.Millisecond
)

// certificateServer is the proxy the certificate is for, and the machine
// that asks it over HTTP.
type certificateServer interface {
	proxyServer

	HTTPStatus(ctx context.Context, url string) (int, error)
}

// issuer asks a certificate authority for a certificate, over ACME. account
// is the file it keeps its account with the authority in.
type issuer interface {
	Obtain(ctx context.Context, account, server, email, domain string) (chain, key []byte, err error)
}

type certificateFiles interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error
}

// Certificate is the certificate a machine serves https with, for one name,
// and the key that goes with it. brrito asks a certificate authority for it,
// and for the next one when a third of its time is left.
//
// What is on the machine is the record: a certificate that is there, is for
// the name and has time left is kept, whoever put it there. So a remove
// without purge keeps it for the next install, which then asks the authority
// for nothing. An authority gives a name only so many certificates a week.
type Certificate struct {
	// Domain is the name the certificate is for.
	Domain string `json:"-"`
	// Dir holds the certificate and its key, and nothing else.
	Dir string `json:"dir"`
	// Account is the file that keeps brrito's account with the authority.
	// It is outside Dir and no part of what an apply undoes: an apply that
	// fails keeps the account for the next try, since an authority lets
	// an address make only so many.
	Account string `json:"account"`
	// Server is the directory URL of the authority, and Email what it may
	// write to about the certificate. Email can be empty.
	Server string `json:"server"`
	Email  string `json:"email,omitzero"`
	// Unit is the unit of the proxy that serves the certificate, which
	// reads it again at a reload.
	Unit string `json:"unit"`

	// check has the proxy read its whole config, as ProxyFile's does.
	check ProxyCheck
	// reread has Apply tell the proxy of a certificate that is as it
	// should be.
	reread bool

	files  certificateFiles
	server certificateServer
	issuer issuer
	now    func() time.Time
	// probeTimeout and probeEvery are how long Apply waits for the proxy
	// to hand out the probe, and how often it asks.
	probeTimeout, probeEvery time.Duration
}

func NewCertificate(files certificateFiles, server certificateServer, authority issuer, check ProxyCheck, unit, dir, account, domain, directory, email string) *Certificate {
	return &Certificate{
		Domain:  domain,
		Dir:     dir,
		Account: account,
		Server:  directory,
		Email:   email,
		Unit:    unit,
		check:   check,
		files:   files,
		server:  server,
		issuer:  authority,
		now:     time.Now,

		probeTimeout: probeTimeout,
		probeEvery:   probeEvery,
	}
}

// LoadCertificate builds a certificate from what state keeps of it, with
// the check of the proxy that runs as its unit. It can be deleted and
// restored, and asks no authority for anything.
func LoadCertificate(files certificateFiles, server certificateServer, checkOf func(unit string) ProxyCheck, id string, attrs jsontext.Value) (*Certificate, error) {
	c := &Certificate{Domain: id, files: files, server: server, now: time.Now, probeTimeout: probeTimeout, probeEvery: probeEvery}

	if err := json.Unmarshal(attrs, c); err != nil {
		return nil, errors.Wrap(err, "could not read certificate from state: %s", id)
	}

	c.check = checkOf(c.Unit)

	return c, nil
}

func (c *Certificate) Kind() string {
	return KindCertificate
}

func (c *Certificate) ID() string {
	return c.Domain
}

// ChainPath is where the certificate is, with the ones that vouch for it
// after it.
func (c *Certificate) ChainPath() string {
	return filepath.Join(c.Dir, certificateChain)
}

// KeyPath is where the certificate's key is.
func (c *Certificate) KeyPath() string {
	return filepath.Join(c.Dir, certificateKey)
}

func (c *Certificate) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(c)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode certificate: %s", c.Domain)
	}

	return attrs, nil
}

// Reread has the next Apply tell the proxy of the certificate even when it
// is as it should be. An apply that was killed may have written it and never
// told the proxy, and nothing on the machine says which.
func (c *Certificate) Reread() {
	c.reread = true
}

// Diff reports a certificate that is missing, that the proxy could not
// serve the name with, that has a third of its time or less left, or that
// brrito got from another authority than the one it is to ask now. The
// authority is not asked: Diff reads the machine alone.
//
// A certificate with no note of its authority is one that someone else put
// there, and is taken from whomever it came.
func (c *Certificate) Diff(_ context.Context) (Change, error) {
	chain, err := c.files.ReadFile(c.ChainPath())
	if errors.Is(err, fs.ErrNotExist) {
		return Change{Action: ActionCreate}, nil
	}

	if err != nil {
		return Change{}, errors.Wrap(err, "could not read certificate: %s", c.Domain)
	}

	key, err := c.files.ReadFile(c.KeyPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Change{}, errors.Wrap(err, "could not read the key of certificate: %s", c.Domain)
	}

	differences := c.differences(chain, key)

	authority, err := c.files.ReadFile(c.authorityPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Change{}, errors.Wrap(err, "could not read the authority of certificate: %s", c.Domain)
	}

	if have := strings.TrimSpace(string(authority)); err == nil && have != c.Server {
		differences = append(differences, Difference{Field: "authority", Have: have, Want: c.Server})
	}

	return update(differences), nil
}

func (c *Certificate) authorityPath() string {
	return filepath.Join(c.Dir, certificateAuthority)
}

func (c *Certificate) differences(chain, key []byte) []Difference {
	pair, err := tls.X509KeyPair(chain, key)
	if err != nil {
		// The error names no part of the key.
		return []Difference{{Field: "certificate", Have: "not one the proxy can serve: " + err.Error(), Want: "a certificate and its key"}}
	}

	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return []Difference{{Field: "certificate", Have: "unreadable: " + err.Error(), Want: "a certificate"}}
	}

	var differences []Difference

	if err := leaf.VerifyHostname(c.Domain); err != nil {
		differences = append(differences, Difference{Field: "domain", Have: strings.Join(leaf.DNSNames, " "), Want: c.Domain})
	}

	// A third of the time left is when the authorities ask for a renewal,
	// whatever time they give a certificate.
	due := leaf.NotAfter.Add(-leaf.NotAfter.Sub(leaf.NotBefore) / 3)

	if now := c.now(); !now.Before(due) {
		have := "until " + leaf.NotAfter.UTC().Format(time.RFC3339)
		if !now.Before(leaf.NotAfter) {
			have = "ended " + leaf.NotAfter.UTC().Format(time.RFC3339)
		}

		differences = append(differences, Difference{Field: "valid", Have: have, Want: "more than a third of its time left"})
	}

	return differences
}

// Apply asks the authority for a certificate and has the proxy read it.
//
// The proxy's config is tested first. A config the proxy refuses would keep
// it from reading the new certificate, and the timer would get one after the
// other that no one serves. A config that is refused for this certificate
// alone, which is missing or does not go with its key, is what Apply is
// here to mend.
//
// Then the proxy has to hand out what is in the challenge directory, as
// the authority will ask it to: see awaitChallenges.
func (c *Certificate) Apply(ctx context.Context) error {
	change, err := c.Diff(ctx)
	if err != nil {
		return err
	}

	if change.Action == ActionNone {
		if !c.reread {
			return nil
		}

		return settle(ctx, c.server, c.check, c.Unit, "the certificate of "+c.Domain)
	}

	if c.issuer == nil {
		return errors.New("could not get a certificate for %s: this brrito has no way to ask for one", c.Domain)
	}

	if err := checkConfig(ctx, c.server, c.check, "what is there now, so brrito asks for no certificate"); err != nil && !c.refusedForItself(err) {
		return err
	}

	if err := c.awaitChallenges(ctx); err != nil {
		return err
	}

	if err := c.files.MkdirAll(c.Dir, certificateDirMode); err != nil {
		return errors.Wrap(err, "could not create the directory of certificate: %s", c.Domain)
	}

	chain, key, err := c.issuer.Obtain(ctx, c.Account, c.Server, c.Email, c.Domain)
	if err != nil {
		return errors.Wrap(err, "could not get a certificate for %s", c.Domain)
	}

	if _, err := tls.X509KeyPair(chain, key); err != nil {
		return errors.Wrap(err, "the authority gave a certificate for %s that does not go with its key", c.Domain)
	}

	// The key goes first: a kill in between leaves a pair that Diff reports.
	if err := c.files.WriteFile(c.KeyPath(), key, certificateKeyMode); err != nil {
		return errors.Wrap(err, "could not write the key of certificate: %s", c.Domain)
	}

	if err := c.files.WriteFile(c.ChainPath(), chain, certificateChainMode); err != nil {
		return errors.Wrap(err, "could not write certificate: %s", c.Domain)
	}

	if err := c.files.WriteFile(c.authorityPath(), []byte(c.Server+"\n"), certificateChainMode); err != nil {
		return errors.Wrap(err, "could not write the authority of certificate: %s", c.Domain)
	}

	return settle(ctx, c.server, c.check, c.Unit, "the certificate of "+c.Domain)
}

// awaitChallenges waits until the proxy that runs hands out a file of the
// challenge directory on port 80, as the authority asks for its answer.
//
// The steps before reload the proxy to take the server that does, and a
// reload is a signal: systemctl returns before nginx has read its config
// again and opened its ports. On a fresh machine the default site went in
// the reload before, which leaves nothing on port 80 for a moment. An
// authority that asks then fails the validation, which it counts against
// the name, and the apply is undone.
//
// The probe is a file of brrito's own, which only the new config hands out:
// a 200 for it is that config loaded. A port that takes connections is not,
// since the old config may still hold it.
//
// The probe asks over loopback and names no host, and the authority asks
// the public address for the domain. brrito's server takes both, as the
// default one on port 80, unless the admin has a server of their own that
// listens on 127.0.0.1 or is named so, such as one for nginx's status page.
// That one answers the probe and never with the file. So a port 80 that
// answers, but not with the probe, is no reason to give up: the authority
// is asked once the wait is over, as it was before brrito waited. A port 80
// that never answers is, since the authority would find nothing there.
func (c *Certificate) awaitChallenges(ctx context.Context) error {
	token := "brrito-probe-" + rand.Text()
	name := proxy.ChallengeFile(token)
	url := proxy.LocalChallengeURL(token)

	if err := c.files.WriteFile(name, []byte(token+"\n"), probeMode); err != nil {
		return errors.Wrap(err, "could not write the probe for the certificate authority's question: %s", name)
	}

	// A probe that is left behind does no harm, and an apply that already
	// failed reports what it failed on.
	defer func() { _ = c.files.Remove(name) }()

	wait, cancel := context.WithTimeout(ctx, c.probeTimeout)
	defer cancel()

	ticker := time.NewTicker(c.probeEvery)
	defer ticker.Stop()

	var (
		last     = url + " was never answered"
		answered bool
	)

	for {
		status, err := c.server.HTTPStatus(wait, url)

		switch {
		case err == nil && status == http.StatusOK:
			return nil
		case err == nil:
			last, answered = url+" answered "+strconv.Itoa(status), true
		case wait.Err() == nil:
			last, answered = err.Error(), false
		}

		select {
		case <-wait.Done():
			// The caller gave up, which is another thing than a proxy
			// that never answered.
			if cause := ctx.Err(); cause != nil {
				return errors.Wrap(cause, "could not wait for %s to answer for %s", c.Unit, c.Domain)
			}

			if answered {
				return nil
			}

			return errors.New("%s did not hand out the answers to the certificate authority within %s, so brrito asks for no certificate for %s: %s",
				c.Unit, c.probeTimeout, c.Domain, last)
		case <-ticker.C:
		}
	}
}

// refusedForItself reports whether the proxy refuses its config over this
// certificate or its key, which it names by their path, and nothing before
// them: nginx stops at the first thing it refuses.
func (c *Certificate) refusedForItself(err error) bool {
	refused, ok := errors.AsType[*refusedError](err)

	return ok && (strings.Contains(refused.output, c.ChainPath()) || strings.Contains(refused.output, c.KeyPath()))
}

// Stays reports true unless the remove purges: the certificate has weeks
// left, and the next install would have to ask for another.
func (c *Certificate) Stays(purge bool) bool {
	return !purge
}

// Delete removes the certificate and its key, unless the certificate
// stays. The proxy is not told: what read the certificate is gone from its
// config by then. The account with the authority is not the certificate's
// to remove.
func (c *Certificate) Delete(_ context.Context, purge bool) error {
	if c.Stays(purge) {
		return nil
	}

	if err := c.files.RemoveAll(c.Dir); err != nil {
		return errors.Wrap(err, "could not remove certificate: %s", c.Domain)
	}

	return nil
}

// certificateSnapshot is the certificate, its key and the note of its
// authority as they were.
type certificateSnapshot struct {
	Chain     fileSnapshotData `json:"chain"`
	Key       fileSnapshotData `json:"key"`
	Authority fileSnapshotData `json:"authority"`
}

// fileSnapshotData is what a file held, or that it was not there.
type fileSnapshotData struct {
	Exists bool   `json:"exists"`
	Data   []byte `json:"data,omitzero"`
}

func (c *Certificate) Snapshot(_ context.Context) (jsontext.Value, error) {
	var (
		snapshot certificateSnapshot
		err      error
	)

	if snapshot.Chain, err = c.read(c.ChainPath()); err != nil {
		return nil, err
	}

	if snapshot.Key, err = c.read(c.KeyPath()); err != nil {
		return nil, err
	}

	if snapshot.Authority, err = c.read(c.authorityPath()); err != nil {
		return nil, err
	}

	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode the snapshot of certificate: %s", c.Domain)
	}

	return encoded, nil
}

func (c *Certificate) read(name string) (fileSnapshotData, error) {
	data, err := c.files.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fileSnapshotData{}, nil
	}

	if err != nil {
		return fileSnapshotData{}, errors.Wrap(err, "could not read certificate %s: %s", c.Domain, name)
	}

	return fileSnapshotData{Exists: true, Data: data}, nil
}

// Restore puts the certificate and its key back as Snapshot found them, and
// has the proxy read them, unless the certificate that is there now is one
// to serve with: for the name, from the authority, with its time ahead of
// it. That one stays, though the apply that got it is undone. The authority
// gave it and counts it, and the next apply would only ask for another.
func (c *Certificate) Restore(ctx context.Context, encoded jsontext.Value) error {
	var snapshot certificateSnapshot

	if err := json.Unmarshal(encoded, &snapshot); err != nil {
		return errors.Wrap(err, "could not read the snapshot of certificate: %s", c.Domain)
	}

	if change, err := c.Diff(ctx); err == nil && change.Action == ActionNone {
		return nil
	}

	changed, err := c.putBack(snapshot)
	if err != nil {
		return err
	}

	// A certificate that was not there had its directory made by Apply.
	if !snapshot.Chain.Exists && !snapshot.Key.Exists {
		if err := c.files.Remove(c.Dir); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
			return errors.Wrap(err, "could not restore certificate: %s", c.Domain)
		}

		return nil
	}

	if !changed {
		return nil
	}

	return settle(ctx, c.server, c.check, c.Unit, "the certificate of "+c.Domain+" from before")
}

// putBack writes each file of the certificate as the snapshot has it, and
// reports whether any of them had changed.
func (c *Certificate) putBack(snapshot certificateSnapshot) (bool, error) {
	changed := false

	// A purge that is undone took the directory with the files.
	if snapshot.Key.Exists || snapshot.Chain.Exists {
		if err := c.files.MkdirAll(c.Dir, certificateDirMode); err != nil {
			return false, errors.Wrap(err, "could not restore the directory of certificate: %s", c.Domain)
		}
	}

	for _, file := range []struct {
		name string
		was  fileSnapshotData
		mode fs.FileMode
	}{
		{c.KeyPath(), snapshot.Key, certificateKeyMode},
		{c.ChainPath(), snapshot.Chain, certificateChainMode},
		{c.authorityPath(), snapshot.Authority, certificateChainMode},
	} {
		now, err := c.read(file.name)
		if err != nil {
			return false, err
		}

		if now.Exists == file.was.Exists && bytes.Equal(now.Data, file.was.Data) {
			continue
		}

		changed = true

		if file.was.Exists {
			err = c.files.WriteFile(file.name, file.was.Data, file.mode)
		} else {
			err = c.files.Remove(file.name)
		}

		if err != nil {
			return false, errors.Wrap(err, "could not restore certificate %s: %s", c.Domain, file.name)
		}
	}

	return changed, nil
}
