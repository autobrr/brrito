package lint

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/registry"
	"github.com/autobrr/brrito/pkg/errors"
)

// onlineWorkers is how many requests go out at once. Deluge's build alone
// has about 60 sources.
const onlineWorkers = 8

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

			for _, extra := range a.Extra {
				probes = append(probes, probe{version: v.Version, url: extra.URL})
			}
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
// a pull by digest does.
func (o *online) checkImage(ctx context.Context, image recipe.LockImage) error {
	resp, err := registry.NewClient(o.client, o.userAgent).Manifest(ctx, http.MethodHead, image.Image, image.Digest)
	if err != nil {
		return err //nolint:wrapcheck // The finding names the image.
	}

	switch {
	case resp.Status == http.StatusNotFound:
		return errors.New("the registry has no image of the digest")
	case !resp.OK():
		return errors.New("the registry answered %s", resp.StatusText)
	}

	if got := resp.Header.Get("Docker-Content-Digest"); got != "" && got != image.Digest {
		return errors.New("the registry answered with digest %s", got)
	}

	return nil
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
