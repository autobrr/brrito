package engine

import (
	"context"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// certificatesDir holds a directory per name the machine has a
	// certificate for. The keys in it are root's alone.
	certificatesDir                   = "/var/lib/brrito/certificates"
	certificatesDirPerm resource.Perm = 0o700

	// The authority and the proxy's workers read the answer to the
	// authority's question.
	challengeDirPerm resource.Perm = 0o755

	// accountPath keeps brrito's account with the certificate authority.
	accountPath = "/var/lib/brrito/acme/account.json"

	renewTimer = "brrito-renew.timer"
)

// certificateIssuer asks a certificate authority for a certificate.
type certificateIssuer interface {
	Obtain(ctx context.Context, account, server, email, domain string) (chain, key []byte, err error)
}

// SetCertificates gives the engine what a proxy with a domain needs: the
// way to ask a certificate authority, and the path of the brrito that the
// renewal timer runs.
func (e *Engine) SetCertificates(issuer certificateIssuer, brrito string) {
	e.issuer = issuer
	e.brrito = brrito
}

// checkTLS checks what a proxy is told about https. Each value goes into the
// proxy's config, a path or a request to the certificate authority.
func checkTLS(inputs map[string]string) error {
	if _, ok := inputs[recipe.ProxyDomainInput]; !ok {
		return nil
	}

	if domain := inputs[recipe.ProxyDomainInput]; domain != "" {
		if err := proxy.CheckDomain(domain); err != nil {
			return errors.MarkInvalid(err)
		}
	}

	// The rest is checked without a domain too, so that a mistake shows
	// when it is made and not on the day the domain comes.
	if email := inputs[recipe.ProxyEmailInput]; email != "" {
		if err := proxy.CheckEmail(email); err != nil {
			return errors.MarkInvalid(err)
		}
	}

	// A URL with a login in it would go into state and brrito.toml as it is.
	server := inputs[recipe.ProxyServerInput]
	if parsed, err := url.Parse(server); err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || strings.ContainsFunc(server, unicode.IsSpace) {
		return errors.Invalid("invalid %s '%s': must be an https URL", recipe.ProxyServerInput, server)
	}

	if redirect := inputs[recipe.ProxyRedirectInput]; redirect != "true" && redirect != "false" {
		return errors.Invalid("%s is '%s' and has to be true or false", recipe.ProxyRedirectInput, redirect)
	}

	return nil
}

// tlsConfig builds what a proxy that serves https with a certificate of
// brrito's has on top of proxyConfig. A proxy that gets its own certificate
// has none of it: its server says all there is, and it keeps what the
// authority gave it with its own data.
//
// Every one has the directories: where the answer to a
// certificate authority goes, and where the certificates and the account
// with the authority are kept. They are there without a domain too, so that
// a purge takes a certificate that an earlier remove, or a domain that was
// taken away, left for the next time.
//
// With a domain it has the certificate, the server on port 443 that serves
// with it, what sends port 80 there, and the timer that renews the
// certificate. Without one, what state records of those goes as any stale
// resource, but the certificate, which stays.
//
// It comes after the proxy's unit, so the proxy runs when the authority
// asks it. The order is also what keeps http working until https does: the
// server on port 80 answers the authority, then comes the certificate, then
// the server that needs it, and last the redirect to that server.
func (e *Engine) tlsConfig(i *instance) ([]managed, error) {
	if i.recipe.Proxy == nil {
		return nil, nil
	}

	if _, ok := i.recipe.Inputs[recipe.ProxyDomainInput]; !ok {
		return nil, nil
	}

	p, err := e.serving(i.recipe)
	if err != nil {
		return nil, err
	}

	taker, ok := p.proxyProvider.(certified)
	if !ok {
		return nil, nil
	}

	root := resource.Owner{}

	config := []managed{
		resource.NewDir(e.host, proxy.ChallengeDir, challengeDirPerm, root),
		// What the authority gave stays when the apply that asked is
		// undone: it counts each account and certificate it gives.
		resource.NewLastingDir(e.host, filepath.Dir(accountPath), certificatesDirPerm, root),
		resource.NewLastingDir(e.host, certificatesDir, certificatesDirPerm, root),
	}

	domain := i.inputs[recipe.ProxyDomainInput]
	if domain == "" {
		return config, nil
	}

	certificate := resource.NewCertificate(e.host, e.host, e.issuer, p.check, p.unit, filepath.Join(certificatesDir, domain), accountPath, domain,
		i.inputs[recipe.ProxyServerInput], i.inputs[recipe.ProxyEmailInput])

	config = append(config,
		certificate,
		e.proxyFile(p, taker.TLSServer(certificate.ChainPath(), certificate.KeyPath()), proxyFilePerm, root),
	)

	if i.inputs[recipe.ProxyRedirectInput] == "true" {
		redirect, err := taker.Redirect(domain)
		if err != nil {
			return nil, errors.Wrap(err, "could not plan instance: %s", i.key)
		}

		config = append(config,
			resource.NewDir(e.host, filepath.Dir(redirect.Path), proxyDirPerm, root),
			e.proxyFile(p, redirect, proxyFilePerm, root),
		)
	}

	return append(config, resource.NewTimer(e.host, e.host, renewTimer, []byte(renewTimerUnit), []byte(e.renewService()))), nil
}

// The timer runs twice a day, at a time of its own, so that the machines
// brrito is on do not all ask the authority in the same minute. Persistent
// has a machine that was off at the time run it once it is up.
const renewTimerUnit = `# Written by brrito, which writes it again on every apply. A change made here is lost.
[Unit]
Description=Renew the certificates brrito keeps, twice a day

[Timer]
OnCalendar=*-*-* 00,12:00:00
RandomizedDelaySec=12h
Persistent=true

[Install]
WantedBy=timers.target
`

func (e *Engine) renewService() string {
	return `# Written by brrito, which writes it again on every apply. A change made here is lost.
[Unit]
Description=Renew the certificates brrito keeps
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=` + execProgram(e.brrito) + ` renew
`
}

// renews reports whether the plan asks for a certificate, a new one or the
// next one. A certificate the proxy is only told of again, after an apply
// that was cut off, is none: that is the next apply's to do.
func (p *Plan) renews() bool {
	for _, step := range p.Steps {
		if step.Kind != resource.KindCertificate {
			continue
		}

		if step.Action == ActionCreate {
			return true
		}

		if step.Action == ActionUpdate && slices.ContainsFunc(step.Differences, func(d resource.Difference) bool { return d.Field != rereadField }) {
			return true
		}
	}

	return false
}

// Renew applies every instance whose certificate is due, as state holds the
// instance: one with a third of its time or less left, one that is missing
// or no pair with its key, and one from another authority than the instance
// names. It returns the plans it applied. For a certificate with more time
// left the authority is asked nothing.
//
// The apply is a repair of the instance, so it puts back whatever else of
// it changed on the machine.
func (e *Engine) Renew(ctx context.Context) ([]*Plan, error) {
	unlock, err := e.state.Lock()
	if err != nil {
		return nil, errors.Wrap(err, "could not start apply")
	}

	defer func() { _ = unlock() }()

	keys, err := e.state.List()
	if err != nil {
		return nil, errors.Wrap(err, "could not read state")
	}

	var (
		plans  []*Plan
		failed []error
	)

	for _, key := range keys {
		plan, err := e.renew(ctx, key)
		if err != nil {
			failed = append(failed, errors.Wrap(err, "could not renew the certificate of instance: %s", key))

			continue
		}

		if plan != nil {
			plans = append(plans, plan)
		}
	}

	return plans, errors.MarkFailed(errors.Join(failed...))
}

// renew applies one instance when its certificate is due, and returns nil
// for an instance that has none or whose certificate has time left.
func (e *Engine) renew(ctx context.Context, key state.Key) (*Plan, error) {
	recorded, err := e.state.FindByKey(key)
	if err != nil {
		return nil, errors.Wrap(err, "could not read instance: %s", key)
	}

	if !records(recorded.Resources, resource.KindTimer, renewTimer) {
		return nil, nil //nolint:nilnil // No certificate is an answer: there is nothing to renew.
	}

	req, err := e.request(key)
	if err != nil {
		return nil, err
	}

	plan, err := e.Plan(ctx, req)
	if err != nil {
		return nil, err
	}

	if !plan.renews() {
		return nil, nil //nolint:nilnil // As above.
	}

	if err := e.apply(ctx, plan); err != nil {
		return nil, err
	}

	return plan, nil
}
