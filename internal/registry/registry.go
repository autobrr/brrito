// Package registry asks a container registry for a manifest the way a pull
// does, with the anonymous token a public image needs. brrito recipe lint
// asks whether a pinned digest is still served, and brrito recipe bump what
// digest a new tag has.
package registry

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// ManifestTypes are what a registry may hold under a tag or a digest: an
// index of one image per platform, or one image.
var ManifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// maxManifest is far past any index or manifest a registry sends. A body
// that is larger is not one.
const maxManifest = 4 << 20

type Client struct {
	client    *http.Client
	userAgent string
}

func NewClient(client *http.Client, userAgent string) *Client {
	return &Client{client: client, userAgent: userAgent}
}

// Manifest is a registry's answer to a request for a manifest.
type Manifest struct {
	Status     int
	StatusText string
	Header     http.Header
	// Body is empty for a HEAD.
	Body []byte
}

func (m Manifest) OK() bool {
	return m.Status >= 200 && m.Status <= 299
}

// Manifest asks the registry of an image, a reference such as
// ghcr.io/autobrr/autobrr with or without a tag, for the manifest of a tag
// or a digest. The method is HEAD or GET. An answer the registry gave, such
// as a 404, is no error: the caller reads its status.
func (c *Client) Manifest(ctx context.Context, method, image, reference string) (Manifest, error) {
	registry, repository := Split(image)
	manifest := "https://" + registry + "/v2/" + repository + "/manifests/" + reference
	header := http.Header{"Accept": {ManifestTypes}}

	resp, err := c.do(ctx, method, manifest, header)
	if err != nil {
		return Manifest{}, err
	}

	if resp.Status == http.StatusUnauthorized {
		token, err := c.token(ctx, resp.Header.Get("WWW-Authenticate"))
		if err != nil {
			return Manifest{}, err
		}

		header.Set("Authorization", "Bearer "+token)

		return c.do(ctx, method, manifest, header)
	}

	return resp, nil
}

// token gets an anonymous pull token from where the registry's challenge
// sends a client, as the distribution spec has it.
func (c *Client) token(ctx context.Context, challenge string) (string, error) {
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

	req, err := c.request(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}

	resp, err := c.client.Do(req)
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

// Split parts an image reference, with or without a tag or a digest, into
// its registry and its repository, as a container runtime reads it: a first
// part with a dot or a port, or localhost, names the registry, and anything
// else is on Docker Hub, whose official images are under library/.
func Split(image string) (string, string) {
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

func (c *Client) request(ctx context.Context, method, rawURL string, header http.Header) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, errors.Wrap(err, "could not ask for %s", rawURL)
	}

	maps.Copy(req.Header, header)

	req.Header.Set("User-Agent", c.userAgent)

	return req, nil
}

// do sends a request and reads the body of a GET's answer.
func (c *Client) do(ctx context.Context, method, rawURL string, header http.Header) (Manifest, error) {
	req, err := c.request(ctx, method, rawURL, header)
	if err != nil {
		return Manifest{}, err
	}

	resp, err := c.client.Do(req)
	if err != nil {
		// The client's error names the method and the URL, which the
		// caller names already.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}

		return Manifest{}, errors.Wrap(err, "no answer")
	}

	defer resp.Body.Close()

	answer := Manifest{Status: resp.StatusCode, StatusText: resp.Status, Header: resp.Header}

	if method == http.MethodGet && answer.OK() {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest+1))
		if err != nil {
			return Manifest{}, errors.Wrap(err, "could not read the manifest")
		}

		if len(body) > maxManifest {
			return Manifest{}, errors.New("the manifest is past %d bytes", maxManifest)
		}

		answer.Body = body
	}

	return answer, nil
}
