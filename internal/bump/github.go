package bump

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipe/upstream"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// perPage is the most GitHub's API lists at once.
	perPage = 100
	// maxPages bounds how far back a track is read. Sonarr's 5 and 4 share
	// one list, and the lock's versions are recent.
	maxPages = 10
	// maxAPIBody is past any page of releases GitHub sends: Caddy's has
	// about 130 assets a release.
	maxAPIBody = 64 << 20
)

// tag is one tag of upstream that a track's match took.
type tag struct {
	name     string
	version  string
	variants map[string]string
	// published is when the release was published, or when the tag's
	// commit was made, which a tag is read for only when it is the one
	// bump would take.
	published  time.Time
	prerelease bool
	// commit is the tag's commit, for a track that reads tags.
	commit string
	// assets are the release's assets by name, each with the digest
	// GitHub gives.
	assets map[string]string
}

// upstreamVersion is a version a track takes, with its tag per set of
// values of the variants the track reads from a tag.
type upstreamVersion struct {
	version string
	tags    map[string]*tag
}

type releaseJSON struct {
	TagName     string      `json:"tag_name"`
	Draft       bool        `json:"draft"`
	Prerelease  bool        `json:"prerelease"`
	PublishedAt time.Time   `json:"published_at"`
	Assets      []assetJSON `json:"assets"`
}

type assetJSON struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

type tagJSON struct {
	Name   string `json:"name"`
	Commit struct {
		SHA string `json:"sha"`
	} `json:"commit"`
}

// list reads a track's versions from upstream, newest first, reading pages
// until one reaches the oldest version the lock has of it, or the last.
func (j *job) list(ctx context.Context, r *recipe.Recipe, t *upstream.Track, oldest string) ([]*upstreamVersion, error) {
	var (
		versions []*upstreamVersion
		byName   = map[string]*upstreamVersion{}
	)

	for page := 1; page <= maxPages; page++ {
		tags, more, err := j.page(ctx, t, page)
		if err != nil {
			return nil, err
		}

		reached := false

		for _, listed := range tags {
			// A page is shared by the tracks of a repository, and each
			// reads its own version from a tag.
			tg := *listed
			if !takes(r, t, &tg) {
				continue
			}

			v, ok := byName[tg.version]
			if !ok {
				v = &upstreamVersion{version: tg.version, tags: map[string]*tag{}}
				byName[tg.version] = v
				versions = append(versions, v)
			}

			// The newest tag per set of values: upstream lists the newest
			// first.
			key := recipe.FormatVariants(tg.variants)
			if _, ok := v.tags[key]; !ok {
				v.tags[key] = &tg
			}

			reached = reached || oldest != "" && compareVersions(tg.version, oldest) <= 0
		}

		if !more || reached {
			break
		}
	}

	slices.SortStableFunc(versions, func(a, b *upstreamVersion) int { return compareVersions(b.version, a.version) })

	return versions, nil
}

// takes reports whether a track takes a tag, and reads its version and its
// variants. What does not match is never read further: match is the guard
// on what upstream can put into a lock, a branch name or a command.
func takes(r *recipe.Recipe, t *upstream.Track, tg *tag) bool {
	if tg.prerelease && t.Channel != upstream.ChannelPrerelease {
		return false
	}

	m := t.Regexp().FindStringSubmatch(tg.name)
	if m == nil {
		return false
	}

	tg.version = m[1]
	tg.variants = nil

	for n, name := range t.Regexp().SubexpNames() {
		if n < 2 || name == "" {
			continue
		}

		// A line the recipe does not offer, such as userdocs' builds on
		// libtorrent 2.0.
		if !slices.Contains(r.Variants[name].Values, m[n]) {
			return false
		}

		if tg.variants == nil {
			tg.variants = map[string]string{}
		}

		tg.variants[name] = m[n]
	}

	return true
}

// page reads one page of a track's releases or tags, and whether there are
// more.
func (j *job) page(ctx context.Context, t *upstream.Track, page int) ([]*tag, bool, error) {
	key := fmt.Sprintf("%s %s %d", t.From, t.Repo, page)
	if cached, ok := j.pages[key]; ok {
		return cached.tags, cached.more, nil
	}

	tags, more, err := j.fetchPage(ctx, t, page)
	if err != nil {
		return nil, false, err
	}

	j.pages[key] = pageOf{tags: tags, more: more}

	return tags, more, nil
}

// pageOf is a page read once in a run, since Sonarr's 5 and 4 read the
// same list.
type pageOf struct {
	tags []*tag
	more bool
}

func (j *job) fetchPage(ctx context.Context, t *upstream.Track, page int) ([]*tag, bool, error) {
	kind := "releases"
	if t.From == upstream.FromGitHubTag {
		kind = "tags"
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s?per_page=%d&page=%d", j.githubAPI, t.Repo, kind, perPage, page)

	var tags []*tag

	if t.From == upstream.FromGitHubTag {
		var list []tagJSON
		if err := j.api(ctx, endpoint, &list); err != nil {
			return nil, false, err
		}

		for _, tj := range list {
			tags = append(tags, &tag{name: tj.Name, commit: tj.Commit.SHA})
		}

		return tags, len(list) == perPage, nil
	}

	var list []releaseJSON
	if err := j.api(ctx, endpoint, &list); err != nil {
		return nil, false, err
	}

	for _, rj := range list {
		// A draft is not out, and its tag may yet move.
		if rj.Draft {
			continue
		}

		assets := make(map[string]string, len(rj.Assets))
		for _, a := range rj.Assets {
			assets[a.Name] = a.Digest
		}

		tags = append(tags, &tag{name: rj.TagName, published: rj.PublishedAt, prerelease: rj.Prerelease, assets: assets})
	}

	return tags, len(list) == perPage, nil
}

// published returns when a tag came out: the release's date, or for a tag
// alone its commit's. GitHub keeps no date of a lightweight tag, so a tag
// pushed today on a commit of last month is past its wait at once. The
// wait is for a release upstream pulls in its first day, and a tag on an
// old commit is one upstream made with care.
func (j *job) published(ctx context.Context, t *upstream.Track, tg *tag) (time.Time, error) {
	if t.From != upstream.FromGitHubTag || !tg.published.IsZero() {
		return tg.published, nil
	}

	var commit struct {
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}

	if err := j.api(ctx, fmt.Sprintf("%s/repos/%s/commits/%s", j.githubAPI, t.Repo, url.PathEscape(tg.commit)), &commit); err != nil {
		return time.Time{}, err
	}

	tg.published = commit.Commit.Committer.Date

	return tg.published, nil
}

// api asks GitHub's API, with the token when there is one.
func (j *job) api(ctx context.Context, endpoint string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errors.Wrap(err, "could not ask %s", endpoint)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", j.userAgent)

	if j.token != "" {
		req.Header.Set("Authorization", "Bearer "+j.token)
	}

	resp, err := j.client.Do(req)
	if err != nil {
		return errors.Wrap(err, "could not ask GitHub")
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// GitHub says why, such as a rate limit, in a line of JSON.
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))

		return errors.New("GitHub answered %s for %s: %s", resp.Status, endpoint, cmp.Or(strings.TrimSpace(string(detail)), "no detail"))
	}

	if err := json.UnmarshalRead(io.LimitReader(resp.Body, maxAPIBody), target); err != nil {
		return errors.Wrap(err, "could not read GitHub's answer for %s", endpoint)
	}

	return nil
}

// compareVersions orders two versions by their numbers, as the lock does:
// 1.10.0 is newer than 1.9.0. A version that is not all numbers goes by the
// numbers it starts with, and after one that is when those are equal.
func compareVersions(a, b string) int {
	left, leftAll := numbers(a)
	right, rightAll := numbers(b)

	if order := slices.Compare(left, right); order != 0 {
		return order
	}

	switch {
	case leftAll == rightAll:
		return 0
	case leftAll:
		return 1
	default:
		return -1
	}
}

// numbers returns the numbers a version starts with, and whether it is
// nothing else.
func numbers(version string) ([]uint64, bool) {
	var out []uint64

	rest := version

	for rest != "" {
		end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
		if end == 0 {
			return out, false
		}

		if end < 0 {
			end = len(rest)
		}

		n, err := strconv.ParseUint(rest[:end], 10, 64)
		if err != nil {
			return out, false
		}

		out = append(out, n)
		rest = rest[end:]

		if rest == "" {
			return out, true
		}

		if rest[0] != '.' || len(rest) == 1 {
			return out, false
		}

		rest = rest[1:]
	}

	return out, len(out) > 0
}
