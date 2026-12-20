// Package upstream reads a recipe's upstream.toml: where its versions come
// from, how each kind of source of a new version is found, and what checks
// a pin of it has to pass. brrito recipe bump and brrito recipe lint read
// it, and recipe.Parse never does: where a version comes from is no part of
// installing it.
package upstream

import (
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
)

// File is the name of the file beside recipe.toml.
const File = "upstream.toml"

// SchemaVersion is the upstream.toml format this brrito reads.
const SchemaVersion = 1

// Where a track's versions come from.
const (
	// FromGitHubRelease reads a repository's releases, each with its tag,
	// its date, whether it is a prerelease, and the digest of every asset.
	FromGitHubRelease = "github-release"
	// FromGitHubTag reads a repository's tags, for a project that tags and
	// publishes no release.
	FromGitHubTag = "github-tag"
)

// Channels of a track.
const (
	// ChannelStable takes releases alone, and is the default.
	ChannelStable = "stable"
	// ChannelPrerelease takes prereleases too, for an upstream that marks
	// what brrito follows as one, such as Sonarr 5 or userdocs' builds on
	// libtorrent 1.2.
	ChannelPrerelease = "prerelease"
)

// Where the sha256 of a download comes from. Each one named has to agree
// with the others and with the bytes, which bump always downloads.
const (
	// ChecksumFile is upstream's checksum file in the release, in the form
	// sha256sum or sha512sum writes.
	ChecksumFile = "file"
	// ChecksumGitHubDigest is the digest GitHub's release API gives every
	// asset.
	ChecksumGitHubDigest = "github-digest"
	// ChecksumServarr is the hash in the Servarr update API.
	ChecksumServarr = "servarr"
	// ChecksumDownload is the bytes bump downloaded that day, over TLS, and
	// nothing more. The weakest, for an upstream that publishes no hash.
	ChecksumDownload = "download"
)

// What a pin is checked against beyond its hash.
const (
	// VerifyNone is a publisher that signs nothing.
	VerifyNone = "none"
	// VerifyCosign is an image signed with keyless cosign, checked with
	// cosign verify.
	VerifyCosign = "cosign"
	// VerifyCosignBlob is a checksum file signed with keyless cosign,
	// checked with cosign verify-blob. The downloads are then held to the
	// file.
	VerifyCosignBlob = "cosign-blob"
	// VerifyAttestation is a download with a build provenance attestation,
	// checked with gh attestation verify.
	VerifyAttestation = "attestation"
	// VerifyRelease is a download of an immutable release, checked with gh
	// release verify-asset.
	VerifyRelease = "release"
)

const (
	// DefaultKeep is how many versions of a track a lock holds by default,
	// per the "Earlier pins" row: the upgrade test always has a real move.
	DefaultKeep = 2
	// DefaultWait is how long a version has to be out before bump takes
	// it. A release upstream pulls or replaces in its first day never
	// reaches a lock.
	DefaultWait = 48 * time.Hour
)

// The architectures a download is named for, as the lock names them.
var architectures = []string{"amd64", "arm64"}

// Upstream is a recipe's upstream.toml.
type Upstream struct {
	Schema int `toml:"schema"`
	// Publish marks a recipe whose builds autobrr/brrito-builds publishes,
	// and says on which builder and release. Its downloads come from there
	// and not from upstream, so it has no [prebuilt].
	Publish *Publish `toml:"publish"`
	// Tracks are the lines of versions the lock follows, such as Sonarr 5
	// beside Sonarr 4.
	Tracks []Track `toml:"track"`
	// Prebuilt and Image are how a new version of each kind is found, for
	// every track that has no table of its own.
	Prebuilt *Prebuilt `toml:"prebuilt"`
	Image    *Image    `toml:"image"`
}

// Publish is the builder and the release the builds repo publishes a
// recipe's builds on. It is what a published build's identity is computed
// with, never what a release's manifest says.
type Publish struct {
	Builder string `toml:"builder"`
	// Release is the release a host build is made on, such as
	// ubuntu-22.04. A container build has none.
	Release string `toml:"release"`
}

// Track is one line of versions.
type Track struct {
	From string `toml:"from"`
	// Repo is the GitHub repository, as owner/name.
	Repo string `toml:"repo"`
	// Match is what a tag has to be to be read at all, and its first group
	// is the version. A group named for a variant of the recipe is that
	// variant's value, such as libtorrent in qBittorrent's
	// release-5.3.1_v2.1.3. It is also the guard on what upstream can put
	// into a file, a branch name or a command.
	Match   string `toml:"match"`
	Channel string `toml:"channel"`
	// Keep is how many versions of the track the lock holds, counted per
	// source. Nil is DefaultKeep.
	Keep *int `toml:"keep"`
	// Wait is how long a version has to be out. Unset is DefaultWait.
	Wait recipe.Duration `toml:"wait"`
	// Prebuilt and Image stand in for the file's own for this track, such
	// as Sonarr 4, whose downloads are named for another branch.
	Prebuilt *Prebuilt `toml:"prebuilt"`
	Image    *Image    `toml:"image"`

	match *regexp.Regexp
}

// Prebuilt is how a version's downloads are found and checked. Every URL is
// a template: {{version}}, {{tag}}, the tag the version was read from, and
// {{variants.<name>}}.
type Prebuilt struct {
	AMD64 string `toml:"amd64"`
	ARM64 string `toml:"arm64"`
	// Checksum names where the sha256 comes from, the first, and what it
	// is checked against, the rest.
	Checksum []string `toml:"checksum"`
	// ChecksumFile is the URL of upstream's checksum file, for file.
	ChecksumFile string `toml:"checksum_file"`
	// Servarr is the URL of the Servarr update API per architecture, for
	// servarr.
	Servarr map[string]string `toml:"servarr"`
	Verify  string            `toml:"verify"`
	// Signature and Certificate are the URLs of the checksum file's
	// signature and certificate, for cosign-blob.
	Signature   string `toml:"signature"`
	Certificate string `toml:"certificate"`
	Signer
	// Extra is how each extra download the recipe's prebuilt source names
	// is found, by its name.
	Extra map[string]*Extra `toml:"extra"`
}

// Extra is how an extra download of a version is found: the newest release
// of its own repository that has been out for its wait, at the time bump
// pins the version. It moves with the app's versions and never on its own,
// so a version once pinned keeps its extras. Its URLs are templates of the
// extra's own release: {{version}} and {{tag}} are the extra's.
type Extra struct {
	From string `toml:"from"`
	// Repo is the GitHub repository, as owner/name.
	Repo string `toml:"repo"`
	// Match is what a tag has to be to be read at all, and its first group
	// is the extra's version. It has no group named for a variant.
	Match   string          `toml:"match"`
	Channel string          `toml:"channel"`
	Wait    recipe.Duration `toml:"wait"`

	AMD64        string   `toml:"amd64"`
	ARM64        string   `toml:"arm64"`
	Checksum     []string `toml:"checksum"`
	ChecksumFile string   `toml:"checksum_file"`
	Verify       string   `toml:"verify"`

	track    *Track
	prebuilt *Prebuilt
}

// Track returns the extra as a track of its repository, which bump reads
// its releases by. Parse made it.
func (e *Extra) Track() *Track {
	return e.track
}

// Prebuilt returns how the extra's downloads are found and checked. Parse
// made it.
func (e *Extra) Prebuilt() *Prebuilt {
	return e.prebuilt
}

func (e *Extra) validate(r *recipe.Recipe) error {
	e.track = &Track{From: e.From, Repo: e.Repo, Match: e.Match, Channel: e.Channel, Wait: e.Wait}
	e.prebuilt = &Prebuilt{AMD64: e.AMD64, ARM64: e.ARM64, Checksum: e.Checksum, ChecksumFile: e.ChecksumFile, Verify: e.Verify}

	if err := e.track.validate(r); err != nil {
		return err
	}

	// A variant's value is the app's, which its tag says and the extra's
	// does not.
	if names := e.track.Variants(); len(names) > 0 {
		return errors.New("match '%s' has a group named %s: an extra follows no variant", e.Match, names[0])
	}

	return e.prebuilt.validateDownloads(r, e.track)
}

// Image is how a version's image is found and checked. The repository is
// the recipe's [source.image], so upstream.toml cannot move an app to
// another publisher.
type Image struct {
	// Tag is a template, as a URL of Prebuilt is.
	Tag    string `toml:"tag"`
	Verify string `toml:"verify"`
	Signer
}

// Signer is who a keyless cosign signature has to be from. It is in the
// file and reviewed like any other line: bump never takes one from
// upstream.
type Signer struct {
	// Identity is the certificate's identity, a template, such as
	// https://github.com/caddyserver/caddy/.github/workflows/release.yml@refs/tags/v{{version}}.
	Identity string `toml:"identity"`
	// IdentityRegexp matches the identity, for a publisher that signs from
	// more than one workflow.
	IdentityRegexp string `toml:"identity_regexp"`
	// Issuer is the OIDC issuer, such as
	// https://token.actions.githubusercontent.com.
	Issuer string `toml:"issuer"`
}

// URL returns the template of an architecture's download.
func (p *Prebuilt) URL(arch string) string {
	switch arch {
	case "amd64":
		return p.AMD64
	case "arm64":
		return p.ARM64
	default:
		return ""
	}
}

// Has reports whether the download is checked against a source of hashes.
func (p *Prebuilt) Has(checksum string) bool {
	return slices.Contains(p.Checksum, checksum)
}

// Regexp returns the track's match, compiled.
func (t *Track) Regexp() *regexp.Regexp {
	return t.match
}

// KeepOr returns how many versions the track keeps.
func (t *Track) KeepOr() int {
	if t.Keep == nil {
		return DefaultKeep
	}

	return *t.Keep
}

// WaitOr returns how long a version has to be out.
func (t *Track) WaitOr() time.Duration {
	return t.Wait.Or(DefaultWait)
}

// PrebuiltOf returns how the track's downloads are found: its own table,
// or the file's.
func (u *Upstream) PrebuiltOf(t *Track) *Prebuilt {
	if t.Prebuilt != nil {
		return t.Prebuilt
	}

	return u.Prebuilt
}

// ImageOf returns how the track's images are found.
func (u *Upstream) ImageOf(t *Track) *Image {
	if t.Image != nil {
		return t.Image
	}

	return u.Image
}

var (
	rxpRepo     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	rxpTemplate = regexp.MustCompile(`\{\{([^{}]*)\}\}`)
)

// Parse reads upstream.toml of the recipe in fsys, and holds it to the
// recipe r, which recipe.Parse read from the same directory. An error is a
// *recipe.FileError.
func Parse(fsys fs.FS, r *recipe.Recipe) (*Upstream, error) {
	var u Upstream
	if err := recipe.Decode(fsys, File, SchemaVersion, &u); err != nil {
		return nil, err //nolint:wrapcheck // A *FileError, which lint reads the file and line of.
	}

	if err := u.validate(r); err != nil {
		return nil, &recipe.FileError{File: File, Err: errors.Wrap(err, "invalid %s", File)}
	}

	return &u, nil
}

func (u *Upstream) validate(r *recipe.Recipe) error {
	if r.Packaged() {
		return errors.New("recipe %s comes as a package of the release, which has no version to follow", r.Name)
	}

	if err := u.validatePublish(r); err != nil {
		return err
	}

	if len(u.Tracks) == 0 {
		return errors.New("no [[track]]: name where the versions come from")
	}

	for n := range u.Tracks {
		if err := u.Tracks[n].validate(r); err != nil {
			return errors.Wrap(err, "track %d", n+1)
		}
	}

	for n := range u.Tracks {
		if err := u.validateKinds(r, &u.Tracks[n]); err != nil {
			return errors.Wrap(err, "track %d", n+1)
		}
	}

	// A table of the file is checked as the tracks use it, so one that
	// every track overrides would never be checked at all.
	switch {
	case u.Prebuilt != nil && !slices.ContainsFunc(u.Tracks, func(t Track) bool { return t.Prebuilt == nil }):
		return errors.New("every track has its own [track.prebuilt], so [prebuilt] is of none: remove it")
	case u.Image != nil && !slices.ContainsFunc(u.Tracks, func(t Track) bool { return t.Image == nil }):
		return errors.New("every track has its own [track.image], so [image] is of none: remove it")
	}

	return nil
}

func (u *Upstream) validatePublish(r *recipe.Recipe) error {
	p := u.Publish
	if p == nil {
		return nil
	}

	build := r.Source.Build
	if build == nil {
		return errors.New("publish names a builder, and the recipe has no [source.build] to publish")
	}

	if !slices.Contains(build.Builders, p.Builder) {
		return errors.New("publish builder '%s' is not one of the recipe's builders: %s", p.Builder, strings.Join(build.Builders, ", "))
	}

	switch {
	case p.Builder == recipe.BuilderHost && !slices.Contains(recipe.Releases, p.Release):
		return errors.New("publish release '%s' is not a release brrito supports: %s", p.Release, strings.Join(recipe.Releases, ", "))
	case p.Builder != recipe.BuilderHost && p.Release != "":
		return errors.New("publish names release %s, and a build on the %s builder is of no release", p.Release, p.Builder)
	}

	// The builds repo makes the downloads, from the lock's builds.
	if u.Prebuilt != nil || slices.ContainsFunc(u.Tracks, func(t Track) bool { return t.Prebuilt != nil }) {
		return errors.New("[prebuilt] finds downloads upstream, and a published recipe's come from autobrr/brrito-builds")
	}

	return nil
}

func (t *Track) validate(r *recipe.Recipe) error {
	switch t.From {
	case FromGitHubRelease, FromGitHubTag:
	case "":
		return errors.New("no from: name where the versions come from, %s or %s", FromGitHubRelease, FromGitHubTag)
	default:
		return errors.New("unknown from '%s': must be %s or %s", t.From, FromGitHubRelease, FromGitHubTag)
	}

	if !rxpRepo.MatchString(t.Repo) {
		return errors.New("invalid repo '%s': must be a GitHub repository as owner/name", t.Repo)
	}

	switch t.Channel {
	case "", ChannelStable:
	case ChannelPrerelease:
		if t.From == FromGitHubTag {
			return errors.New("channel %s: a tag is no release, and has no channel", t.Channel)
		}
	default:
		return errors.New("unknown channel '%s': must be %s or %s", t.Channel, ChannelStable, ChannelPrerelease)
	}

	if t.Keep != nil && *t.Keep < 1 {
		return errors.New("keep %d: a lock holds one version of a track at least", *t.Keep)
	}

	if t.Wait.Or(0) < 0 {
		return errors.New("wait is negative")
	}

	return t.compile(r)
}

// compile holds match to what it has to say: the version in its first
// group, and a variant of the recipe in each group with a name.
func (t *Track) compile(r *recipe.Recipe) error {
	match, err := regexp.Compile(t.Match)
	if err != nil {
		return errors.Wrap(err, "invalid match '%s'", t.Match)
	}

	if !anchored(t.Match) {
		return errors.New("match '%s' has to hold a whole tag: from ^ to $, around every alternative", t.Match)
	}

	names := match.SubexpNames()
	if len(names) < 2 {
		return errors.New("match '%s' has no group, and its first group is the version", t.Match)
	}

	if names[1] != "" {
		return errors.New("match '%s' names its first group %s, and the first group is the version", t.Match, names[1])
	}

	seen := map[string]bool{}

	for _, name := range names[2:] {
		if name == "" {
			continue
		}

		if _, ok := r.Variants[name]; !ok {
			return errors.New("match '%s' has a group named %s, which is no variant of the recipe", t.Match, name)
		}

		if seen[name] {
			return errors.New("match '%s' names %s twice", t.Match, name)
		}

		seen[name] = true
	}

	t.match = match

	return nil
}

// Variants returns the variants the track reads from a tag.
func (t *Track) Variants() []string {
	var names []string

	for _, name := range t.match.SubexpNames()[2:] {
		if name != "" {
			names = append(names, name)
		}
	}

	return names
}

// validateKinds holds what a track finds to the kinds of source the recipe
// has: a table for a kind the recipe lacks is refused, and a kind the bot
// bumps has to have one. A published recipe's bump starts from its build,
// so its image may wait for that: Deluge's is tagged with libtorrent's
// whole version, which only the build's sources hold.
func (u *Upstream) validateKinds(r *recipe.Recipe, t *Track) error {
	prebuilt, image := u.PrebuiltOf(t), u.ImageOf(t)

	switch {
	case prebuilt != nil && r.Source.Prebuilt == nil:
		return errors.New("[prebuilt] finds downloads, and the recipe has no [source.prebuilt]")
	case image != nil && r.Source.Image == nil:
		return errors.New("[image] finds images, and the recipe has no [source.image]")
	case prebuilt == nil && r.Source.Prebuilt != nil && u.Publish == nil:
		return errors.New("no [prebuilt], and the recipe has a download: say how a new version's downloads are found")
	case image == nil && r.Source.Image != nil && u.Publish == nil:
		return errors.New("no [image], and the recipe has an image: say how a new version's image is tagged")
	}

	if prebuilt != nil {
		if err := prebuilt.validate(r, t); err != nil {
			return errors.Wrap(err, "prebuilt")
		}
	}

	if image != nil {
		if err := image.validate(r); err != nil {
			return errors.Wrap(err, "image")
		}
	}

	return nil
}

func (p *Prebuilt) validate(r *recipe.Recipe, t *Track) error {
	if err := p.validateDownloads(r, t); err != nil {
		return err
	}

	return p.validateExtras(r)
}

// validateDownloads checks how the downloads of a version are found, and
// what they are checked against.
func (p *Prebuilt) validateDownloads(r *recipe.Recipe, t *Track) error {
	for _, arch := range architectures {
		if p.URL(arch) == "" {
			return errors.New("no URL for %s", arch)
		}

		if err := checkURL(p.URL(arch), r); err != nil {
			return errors.Wrap(err, "%s", arch)
		}
	}

	if err := p.validateChecksum(r, t); err != nil {
		return err
	}

	return p.validateVerify(r, t)
}

// validateExtras holds the extras to those the recipe's prebuilt source
// names: one way to find each, and none for an extra it does not name.
func (p *Prebuilt) validateExtras(r *recipe.Recipe) error {
	names := r.Source.ExtraNames()

	for _, name := range slices.Sorted(maps.Keys(p.Extra)) {
		if !slices.Contains(names, name) {
			return errors.New("extra %s is not one source.prebuilt names", name)
		}

		extra := p.Extra[name]
		if extra == nil {
			return errors.New("extra %s is empty", name)
		}

		if err := extra.validate(r); err != nil {
			return errors.Wrap(err, "extra %s", name)
		}
	}

	for _, name := range names {
		if _, ok := p.Extra[name]; !ok {
			return errors.New("no [prebuilt.extra.%s], and source.prebuilt names it: say how its downloads are found", name)
		}
	}

	return nil
}

func (p *Prebuilt) validateChecksum(r *recipe.Recipe, t *Track) error {
	if len(p.Checksum) == 0 {
		return errors.New("no checksum: name where the sha256 comes from, such as [\"%s\"]", ChecksumFile)
	}

	for n, checksum := range p.Checksum {
		if slices.Index(p.Checksum, checksum) != n {
			return errors.New("checksum names %s twice", checksum)
		}

		if err := p.validateSource(checksum, r, t); err != nil {
			return err
		}
	}

	if p.ChecksumFile != "" && !p.Has(ChecksumFile) {
		return errors.New("checksum_file is set, and checksum does not name %s", ChecksumFile)
	}

	if len(p.Servarr) > 0 && !p.Has(ChecksumServarr) {
		return errors.New("servarr is set, and checksum does not name %s", ChecksumServarr)
	}

	for _, arch := range slices.Sorted(maps.Keys(p.Servarr)) {
		if !slices.Contains(architectures, arch) {
			return errors.New("servarr names unknown architecture '%s': must be amd64 or arm64", arch)
		}
	}

	return nil
}

// validateSource checks that a checksum source has what it reads.
func (p *Prebuilt) validateSource(checksum string, r *recipe.Recipe, t *Track) error {
	switch checksum {
	case ChecksumFile:
		if err := checkURL(p.ChecksumFile, r); err != nil {
			return errors.Wrap(err, "checksum_file")
		}
	case ChecksumGitHubDigest:
		if t.From != FromGitHubRelease {
			return errors.New("checksum %s is of a release's assets, and the track reads %s", checksum, t.From)
		}
	case ChecksumServarr:
		for _, arch := range architectures {
			if err := checkURL(p.Servarr[arch], r); err != nil {
				return errors.Wrap(err, "servarr %s", arch)
			}
		}
	case ChecksumDownload:
	default:
		return errors.New("unknown checksum '%s': must be %s, %s, %s or %s", checksum, ChecksumFile, ChecksumGitHubDigest, ChecksumServarr, ChecksumDownload)
	}

	return nil
}

func (p *Prebuilt) validateVerify(r *recipe.Recipe, t *Track) error {
	blob := p.Verify == VerifyCosignBlob

	switch p.Verify {
	case VerifyNone:
	case VerifyCosignBlob:
		if !p.Has(ChecksumFile) {
			return errors.New("verify %s checks the checksum file, and checksum does not name %s", p.Verify, ChecksumFile)
		}

		if err := checkURL(p.Signature, r); err != nil {
			return errors.Wrap(err, "signature")
		}

		if err := checkURL(p.Certificate, r); err != nil {
			return errors.Wrap(err, "certificate")
		}

		if err := p.Signer.validate(r); err != nil {
			return err
		}
	case VerifyAttestation, VerifyRelease:
		if t.From != FromGitHubRelease {
			return errors.New("verify %s checks a release of %s, and the track reads %s", p.Verify, t.Repo, t.From)
		}
	case VerifyCosign:
		return errors.New("verify %s checks an image: a download's signed checksum file is %s", p.Verify, VerifyCosignBlob)
	case "":
		return errors.New("no verify: name the publisher's signature check, or %s for one that signs nothing", VerifyNone)
	default:
		return errors.New("unknown verify '%s' for a download: must be %s, %s, %s or %s", p.Verify, VerifyNone, VerifyCosignBlob, VerifyAttestation, VerifyRelease)
	}

	if !blob && (p.Signature != "" || p.Certificate != "" || p.Signer != (Signer{})) {
		return errors.New("signature, certificate, identity and issuer are for verify %s", VerifyCosignBlob)
	}

	return nil
}

func (i *Image) validate(r *recipe.Recipe) error {
	if i.Tag == "" {
		return errors.New("no tag")
	}

	if err := checkTemplate(i.Tag, r); err != nil {
		return errors.Wrap(err, "tag")
	}

	switch i.Verify {
	case VerifyNone:
		if i.Signer != (Signer{}) {
			return errors.New("identity and issuer are for verify %s", VerifyCosign)
		}
	case VerifyCosign:
		return i.Signer.validate(r)
	case "":
		return errors.New("no verify: name the publisher's signature check, or %s for one that signs nothing", VerifyNone)
	default:
		return errors.New("unknown verify '%s' for an image: must be %s or %s", i.Verify, VerifyNone, VerifyCosign)
	}

	return nil
}

func (s Signer) validate(r *recipe.Recipe) error {
	switch {
	case (s.Identity == "") == (s.IdentityRegexp == ""):
		return errors.New("name the signer's identity, or identity_regexp, and not both")
	case s.Identity != "":
		if err := checkTemplate(s.Identity, r); err != nil {
			return errors.Wrap(err, "identity")
		}
	default:
		if _, err := regexp.Compile(s.IdentityRegexp); err != nil {
			return errors.Wrap(err, "invalid identity_regexp")
		}

		if !anchored(s.IdentityRegexp) {
			return errors.New("identity_regexp '%s' has to hold a whole identity: from ^ to $, around every alternative", s.IdentityRegexp)
		}
	}

	parsed, err := url.Parse(s.Issuer)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New("issuer '%s' is not an https url", s.Issuer)
	}

	return nil
}

// checkURL holds a template to an https URL whatever it expands to.
func checkURL(template string, r *recipe.Recipe) error {
	if template == "" {
		return errors.New("no URL")
	}

	if err := checkTemplate(template, r); err != nil {
		return err
	}

	sample := Expand(template, Values{Version: "1.0.0", Tag: "v1.0.0", Variants: sampleVariants(r)})

	parsed, err := url.Parse(sample)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New("'%s' is not an https url", template)
	}

	return nil
}

func sampleVariants(r *recipe.Recipe) map[string]string {
	values := make(map[string]string, len(r.Variants))
	for name, v := range r.Variants {
		values[name] = v.Default
	}

	return values
}

// checkTemplate holds every {{...}} of a template to a value bump has.
func checkTemplate(template string, r *recipe.Recipe) error {
	for _, m := range rxpTemplate.FindAllStringSubmatch(template, -1) {
		name := m[1]

		switch {
		case name == "version" || name == "tag":
		case strings.HasPrefix(name, "variants."):
			if _, ok := r.Variants[strings.TrimPrefix(name, "variants.")]; !ok {
				return errors.New("'%s' names {{%s}}, and the recipe has no such variant", template, name)
			}
		default:
			return errors.New("'%s' names {{%s}}: must be {{version}}, {{tag}} or {{variants.<name>}}", template, name)
		}
	}

	if strings.Count(template, "{{") != len(rxpTemplate.FindAllString(template, -1)) {
		return errors.New("'%s' has a {{ that is not closed", template)
	}

	return nil
}

// anchored reports whether a regexp that compiles holds the whole of what
// it matches. A ^ and a $ at the ends of the text are not enough: in
// '^a|b$' each holds one alternative, and 'xb' matches. So the parsed
// expression has to be a sequence that begins and ends at the ends of the
// text.
func anchored(expr string) bool {
	re, err := syntax.Parse(expr, syntax.Perl)
	if err != nil || re.Op != syntax.OpConcat || len(re.Sub) < 2 {
		return false
	}

	return re.Sub[0].Op == syntax.OpBeginText && re.Sub[len(re.Sub)-1].Op == syntax.OpEndText
}

// Values are what a template is filled in with.
type Values struct {
	Version  string
	Tag      string
	Variants map[string]string
}

// Expand fills in a template that checkTemplate let through.
func Expand(template string, v Values) string {
	return rxpTemplate.ReplaceAllStringFunc(template, func(m string) string {
		name := m[2 : len(m)-2]

		switch name {
		case "version":
			return v.Version
		case "tag":
			return v.Tag
		default:
			return v.Variants[strings.TrimPrefix(name, "variants.")]
		}
	})
}

// String names the track as a person reads it in a report.
func (t *Track) String() string {
	return fmt.Sprintf("%s %s %s", t.From, t.Repo, t.Match)
}
