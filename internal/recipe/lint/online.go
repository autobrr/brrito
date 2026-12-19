package lint

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
)

// onlineWorkers is how many requests go out at once. Deluge's build alone
// has about 60 sources.
const onlineWorkers = 8

// manifestTypes are what a registry may hold under an image's digest: an
// index of one image per platform, or one image.
var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// online asks upstream whether it still serves what a lock pins. It
// downloads nothing: a URL that answers is not one whose bytes match the
// lock, which only an install checks.
type online struct {
	client    *http.Client
	userAgent string
}

// SetOnline has lint ask upstream for each URL and image of the newest
// version of each kind of source.
func (l *Linter) SetOnline(client *http.Client, userAgent string) {
	l.online = &online{client: client, userAgent: userAgent}
}

// probe is one thing to ask for: a URL, or an image by its digest.
type probe struct {
	version string
	url     string
	image   *recipe.LockImage
}

func (p probe) String() string {
	if p.image != nil {
		return p.image.Pinned()
	}

	return p.url
}

// check asks for every URL and image of the newest version that has each
// kind of source: the version a plain install of that kind takes.
func (o *online) check(ctx context.Context, r *recipe.Recipe) []Finding {
	probes := newestProbes(r)
	failures := make([]error, len(probes))

	var (
		wg      sync.WaitGroup
		workers = make(chan struct{}, onlineWorkers)
	)

	for n, p := range probes {
		wg.Go(func() {
			select {
			case workers <- struct{}{}:
			case <-ctx.Done():
				failures[n] = ctx.Err()

				return
			}

			defer func() { <-workers }()

			if p.image != nil {
				failures[n] = o.checkImage(ctx, *p.image)
			} else {
				failures[n] = o.checkURL(ctx, p.url)
			}
		})
	}

	wg.Wait()

	var findings []Finding

	for n, err := range failures {
		if err == nil {
			continue
		}

		findings = append(findings, Finding{
			Severity: SeverityError,
			Code:     CodeOnline,
			File:     lockFile,
			Message:  fmt.Sprintf("version %s: %s: %s", probes[n].version, probes[n], err),
		})
	}

	return findings
}

// newestProbes returns each URL and image of the newest version of each
// kind, once each, in the lock's order.
func newestProbes(r *recipe.Recipe) []probe {
	var probes []probe

	seen := map[string]bool{}

	for _, kind := range r.Source.Kinds() {
		i := slices.IndexFunc(r.Lock.Versions, func(v recipe.LockVersion) bool { return hasKind(v, kind) })
		if i < 0 {
			continue
		}

		for _, p := range probesOf(r.Lock.Versions[i], kind) {
			if !seen[p.String()] {
				seen[p.String()] = true
				probes = append(probes, p)
			}
		}
	}

	return probes
}

// probesOf returns what a version pins of a kind of source.
func probesOf(v recipe.LockVersion, kind string) []probe {
	var probes []probe

	switch kind {
	case recipe.SourcePrebuilt:
		for _, a := range v.Prebuilt {
			probes = append(probes, probe{version: v.Version, url: a.URL})
		}
	case recipe.SourceImage:
		for _, i := range v.Images {
			probes = append(probes, probe{version: v.Version, image: &i})
		}
	case recipe.SourceBuild:
		for _, b := range v.Builds {
			for _, s := range b.Sources {
				probes = append(probes, probe{version: v.Version, url: s.URL})
			}
		}
	}

	return probes
}

// checkURL asks for a URL with HEAD, and with a GET of its first byte
// where the server refuses the HEAD. A redirect is followed, as a download
// follows it.
func (o *online) checkURL(ctx context.Context, rawURL string) error {
	resp, err := o.do(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return err
	}

	// A server may refuse HEAD, and one that signs its URLs signs the
	// method too and refuses a HEAD of a URL signed for a GET.
	switch resp.status {
	case http.StatusMethodNotAllowed, http.StatusNotImplemented, http.StatusForbidden:
		resp, err = o.do(ctx, http.MethodGet, rawURL, http.Header{"Range": {"bytes=0-0"}})
		if err != nil {
			return err
		}
	}

	if !resp.ok() {
		return errors.New("answered %s", resp.text)
	}

	return nil
}

// checkImage asks the image's registry for the manifest of its digest, as
// a pull by digest does, with an anonymous token where the registry wants
// one.
func (o *online) checkImage(ctx context.Context, image recipe.LockImage) error {
	registry, repository := splitImage(image.Image)
	manifest := "https://" + registry + "/v2/" + repository + "/manifests/" + image.Digest
	header := http.Header{"Accept": {manifestTypes}}

	resp, err := o.do(ctx, http.MethodHead, manifest, header)
	if err != nil {
		return err
	}

	if resp.status == http.StatusUnauthorized {
		token, err := o.token(ctx, resp.header.Get("WWW-Authenticate"))
		if err != nil {
			return err
		}

		header.Set("Authorization", "Bearer "+token)

		resp, err = o.do(ctx, http.MethodHead, manifest, header)
		if err != nil {
			return err
		}
	}

	switch {
	case resp.status == http.StatusNotFound:
		return errors.New("the registry has no image of the digest")
	case !resp.ok():
		return errors.New("the registry answered %s", resp.text)
	}

	if got := resp.header.Get("Docker-Content-Digest"); got != "" && got != image.Digest {
		return errors.New("the registry answered with digest %s", got)
	}

	return nil
}

// token gets an anonymous pull token from where the registry's challenge
// sends a client, as the distribution spec has it.
func (o *online) token(ctx context.Context, challenge string) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", errors.New("the registry wants a login brrito does not have: %s", challenge)
	}

	values := challengeParams(params)

	realm, err := url.Parse(values["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" {
		return "", errors.New("the registry sent a token realm that is not an https url: '%s'", values["realm"])
	}

	query := realm.Query()

	for _, key := range []string{"service", "scope"} {
		if value := values[key]; value != "" {
			query.Set(key, value)
		}
	}

	realm.RawQuery = query.Encode()

	req, err := o.request(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}

	resp, err := o.client.Do(req)
	if err != nil {
		return "", errors.Wrap(err, "could not get a token")
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", errors.New("could not get a token: %s", resp.Status)
	}

	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}

	// A token is a few kilobytes. A server that sends more is not one.
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, 1<<20), &body); err != nil {
		return "", errors.Wrap(err, "could not read the token")
	}

	if token := cmp.Or(body.Token, body.AccessToken); token != "" {
		return token, nil
	}

	return "", errors.New("could not get a token: the answer holds none")
}

// challengeParams reads the key="value" pairs of a WWW-Authenticate
// challenge. A value holds no quote in what registries send.
func challengeParams(params string) map[string]string {
	values := map[string]string{}

	for params != "" {
		key, rest, ok := strings.Cut(params, "=")
		if !ok {
			break
		}

		key = strings.TrimSpace(strings.TrimLeft(key, ", "))

		var value string

		if strings.HasPrefix(rest, `"`) {
			value, rest, _ = strings.Cut(rest[1:], `"`)
		} else {
			value, rest, _ = strings.Cut(rest, ",")
		}

		values[strings.ToLower(key)] = value
		params = rest
	}

	return values
}

// splitImage parts an image reference with its tag into its registry and
// its repository, as a container runtime reads it: a first part with a dot
// or a port, or localhost, names the registry, and anything else is on
// Docker Hub, whose official images are under library/.
func splitImage(image string) (string, string) {
	name, _, _ := strings.Cut(image, "@")
	if colon := strings.LastIndex(name, ":"); colon > strings.LastIndex(name, "/") {
		name = name[:colon]
	}

	const hub = "registry-1.docker.io"

	first, rest, ok := strings.Cut(name, "/")

	switch {
	case ok && first == "docker.io":
		name = rest
	case ok && (strings.ContainsAny(first, ".:") || first == "localhost"):
		return first, rest
	}

	if !strings.Contains(name, "/") {
		name = "library/" + name
	}

	return hub, name
}

func (o *online) request(ctx context.Context, method, rawURL string, header http.Header) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, errors.Wrap(err, "could not ask for %s", rawURL)
	}

	maps.Copy(req.Header, header)

	req.Header.Set("User-Agent", o.userAgent)

	return req, nil
}

// answer is what lint reads of a response: its status and its headers.
type answer struct {
	status int
	text   string
	header http.Header
}

func (a answer) ok() bool {
	return a.status >= 200 && a.status <= 299
}

// do sends a request and closes the body of its answer unread.
func (o *online) do(ctx context.Context, method, rawURL string, header http.Header) (answer, error) {
	req, err := o.request(ctx, method, rawURL, header)
	if err != nil {
		return answer{}, err
	}

	resp, err := o.client.Do(req)
	if err != nil {
		// The client's error names the method and the URL, which the
		// finding names already.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}

		return answer{}, errors.Wrap(err, "no answer")
	}

	if err := resp.Body.Close(); err != nil {
		return answer{}, errors.Wrap(err, "could not read the answer")
	}

	return answer{status: resp.StatusCode, text: resp.Status, header: resp.Header}, nil
}
