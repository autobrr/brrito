package bump

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"hash"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipe/upstream"
	"github.com/autobrr/brrito/pkg/errors"
)

// errMissing is a download or an image upstream has not published, which
// leaves a version incomplete and fails nothing.
var errMissing = errors.Sentinel("not published")

// maxFetched bounds what bump reads into memory: a checksum file, a
// signature, a certificate or an answer of the Servarr API.
const maxFetched = 16 << 20

// pin makes the lock entry of a candidate. A nil version is one upstream
// has not published all of, with the reason in the first Skipped.
func (j *job) pin(ctx context.Context, c *candidate) (*Added, *recipe.LockVersion, error) {
	added := &Added{Version: c.version.version}
	version := &recipe.LockVersion{Version: c.version.version}

	for _, kind := range j.kinds() {
		var err error

		switch kind {
		case recipe.SourcePrebuilt:
			version.Prebuilt, added.Prebuilt, err = j.pinPrebuilt(ctx, c)
		case recipe.SourceImage:
			version.Images, added.Images, err = j.pinImages(ctx, c)
		case recipe.SourceBuild:
			added.Skipped = append(added.Skipped, Skipped{
				Kind:   kind,
				Reason: "the sources of a build are not followed yet, so the version has no build: --source build installs the one before",
			})

			continue
		}

		switch {
		case errors.Is(err, errMissing) && kind == j.r.Source.Default:
			// Never half a version: a default install of it would fail
			// on the architecture or the variant upstream has not done.
			return &Added{Version: added.Version, Skipped: []Skipped{{Kind: kind, Reason: err.Error()}}}, nil, nil
		case errors.Is(err, errMissing):
			added.Skipped = append(added.Skipped, Skipped{Kind: kind, Reason: err.Error() + ", so the version goes in without one"})
		case err != nil:
			return nil, nil, err
		}
	}

	return added, version, nil
}

// kinds returns the recipe's kinds of source, its default first, so that a
// version its default install cannot take downloads nothing more.
func (j *job) kinds() []string {
	kinds := j.r.Source.Kinds()

	slices.SortStableFunc(kinds, func(a, b string) int {
		switch {
		case a == j.r.Source.Default:
			return -1
		case b == j.r.Source.Default:
			return 1
		default:
			return 0
		}
	})

	return kinds
}

var architectures = []string{"amd64", "arm64"}

func (j *job) pinPrebuilt(ctx context.Context, c *candidate) ([]recipe.Artifact, []PrebuiltPin, error) {
	spec := j.up.PrebuiltOf(c.track)

	extras, err := j.pickExtras(ctx, spec)
	if err != nil {
		return nil, nil, err
	}

	var (
		artifacts []recipe.Artifact
		pins      []PrebuiltPin
	)

	for _, combo := range j.combinations() {
		tg := c.version.tags[tagKey(c.track, combo)]
		values := upstream.Values{Version: c.version.version, Tag: tg.name, Variants: combo}

		for _, arch := range architectures {
			pin, err := j.pinDownload(ctx, c.track, spec, tg, values, arch)
			if err != nil {
				return nil, nil, err
			}

			pin.Variants = variantsOf(combo)
			artifact := recipe.Artifact{Arch: arch, Variants: pin.Variants, URL: pin.URL, SHA256: pin.SHA256}

			for _, name := range slices.Sorted(maps.Keys(spec.Extra)) {
				extra, picked := spec.Extra[name], extras[name]
				values := upstream.Values{Version: picked.version, Tag: picked.name, Variants: combo}

				extraPin, err := j.pinDownload(ctx, extra.Track(), extra.Prebuilt(), picked, values, arch)
				if err != nil {
					return nil, nil, errors.Wrap(err, "extra %s %s", name, picked.version)
				}

				pin.Extras = append(pin.Extras, ExtraPin{Name: name, Version: picked.version, PrebuiltPin: extraPin})
				artifact.Extra = append(artifact.Extra, recipe.ArtifactExtra{Name: name, URL: extraPin.URL, SHA256: extraPin.SHA256})
			}

			pins = append(pins, pin)
			artifacts = append(artifacts, artifact)
		}
	}

	return artifacts, pins, nil
}

// pickExtras takes the release of each extra a new version is pinned with:
// the newest the extra's match takes that has been out for its wait. It is
// picked once per run, so every download of the version has the same.
func (j *job) pickExtras(ctx context.Context, spec *upstream.Prebuilt) (map[string]*tag, error) {
	picked := make(map[string]*tag, len(spec.Extra))

	for _, name := range slices.Sorted(maps.Keys(spec.Extra)) {
		t := spec.Extra[name].Track()

		tg, err := j.pickExtra(ctx, t)
		if err != nil {
			return nil, errors.Wrap(err, "extra %s", name)
		}

		picked[name] = tg
	}

	return picked, nil
}

// pickExtra finds the newest release of an extra's track that is past its
// wait, a page at a time. Releases with the same numbers, such as a
// packaging revision upstream writes after a dash, go by upstream's order,
// which lists the newest first.
func (j *job) pickExtra(ctx context.Context, t *upstream.Track) (*tag, error) {
	var young []string

	for page := 1; page <= maxPages; page++ {
		tags, more, err := j.page(ctx, t, page)
		if err != nil {
			return nil, errors.Wrap(err, "could not read the releases of %s", t.Repo)
		}

		var taken []*tag

		for _, listed := range tags {
			tg := *listed
			if takes(j.r, t, &tg) {
				taken = append(taken, &tg)
			}
		}

		slices.SortStableFunc(taken, func(a, b *tag) int { return compareVersions(b.version, a.version) })

		for _, tg := range taken {
			published, err := j.published(ctx, t, tg)
			if err != nil {
				return nil, errors.Wrap(err, "could not tell when %s came out", tg.name)
			}

			if age := j.now().Sub(published); age < t.WaitOr() {
				young = append(young, fmt.Sprintf("%s is %s old", tg.version, age.Round(time.Hour)))

				continue
			}

			return tg, nil
		}

		if !more {
			break
		}
	}

	if len(young) > 0 {
		return nil, errors.Wrap(errMissing, "%s has no release past its wait of %s: %s", t.Repo, t.WaitOr(), strings.Join(young, ", "))
	}

	return nil, errors.New("%s has no release that match '%s' takes", t.Repo, t.Match)
}

// variantsOf is a set of variant values as the lock holds it: nil for a
// recipe without variants.
func variantsOf(combo map[string]string) map[string]string {
	if len(combo) == 0 {
		return nil
	}

	return combo
}

func (j *job) pinDownload(ctx context.Context, t *upstream.Track, spec *upstream.Prebuilt, tg *tag, values upstream.Values, arch string) (PrebuiltPin, error) {
	rawURL := upstream.Expand(spec.URL(arch), values)
	pin := PrebuiltPin{Arch: arch, URL: rawURL}

	got, err := j.download(ctx, rawURL)
	if err != nil {
		return pin, errors.Wrap(err, "%s download %s", arch, rawURL)
	}

	pin.SHA256 = got.sha256

	for _, checksum := range spec.Checksum {
		source, err := j.check(ctx, t, spec, tg, values, arch, rawURL, got, checksum)
		if err != nil {
			return pin, errors.Wrap(err, "%s download %s", arch, rawURL)
		}

		pin.Checksums = append(pin.Checksums, source)
	}

	// Whatever the source of the hash, the bytes were hashed too.
	if !spec.Has(upstream.ChecksumDownload) {
		pin.Checksums = append(pin.Checksums, upstream.ChecksumDownload)
	}

	pin.Verified, err = j.verifyDownload(ctx, t, spec, tg, values, got)
	if err != nil {
		return pin, errors.Wrap(err, "%s download %s", arch, rawURL)
	}

	return pin, nil
}

// check holds a download's bytes to one source of its hash, and returns
// the source as the report names it.
func (j *job) check(ctx context.Context, t *upstream.Track, spec *upstream.Prebuilt, tg *tag, values upstream.Values, arch, rawURL string, got download, checksum string) (string, error) {
	switch checksum {
	case upstream.ChecksumFile:
		file := upstream.Expand(spec.ChecksumFile, values)

		data, err := j.fetch(ctx, file)
		if err != nil {
			return "", errors.Wrap(err, "could not read checksum file %s", file)
		}

		want, ok := checksumLine(data, fileName(rawURL))
		if !ok {
			return "", errors.New("checksum file %s has no line for %s", file, fileName(rawURL))
		}

		algorithm, have := "sha256", got.sha256
		if len(want) == sha512.Size*2 {
			algorithm, have = "sha512", got.sha512
		}

		if want != have {
			return "", errors.Wrap(ErrChecksum, "its %s is %s, and checksum file %s says %s", algorithm, have, file, want)
		}

		return fmt.Sprintf("%s (%s)", checksum, algorithm), nil
	case upstream.ChecksumGitHubDigest:
		prefix := "https://github.com/" + t.Repo + "/releases/download/" + url.PathEscape(tg.name) + "/"

		name, ok := strings.CutPrefix(rawURL, prefix)
		if !ok {
			return "", errors.New("it is no asset of release %s of %s, which %s is of", tg.name, t.Repo, checksum)
		}

		want, ok := tg.assets[name]
		if !ok {
			return "", errors.New("release %s of %s has no asset %s", tg.name, t.Repo, name)
		}

		if want != "sha256:"+got.sha256 {
			return "", errors.Wrap(ErrChecksum, "its sha256 is %s, and GitHub gives the asset digest '%s'", got.sha256, want)
		}

		return checksum, nil
	case upstream.ChecksumServarr:
		return checksum, j.checkServarr(ctx, upstream.Expand(spec.Servarr[arch], values), rawURL, got)
	default:
		return checksum, nil
	}
}

// checkServarr holds a download to the hash the Servarr update API gives
// the same URL.
func (j *job) checkServarr(ctx context.Context, api, rawURL string, got download) error {
	data, err := j.fetch(ctx, api)
	if err != nil {
		return errors.Wrap(err, "could not ask the Servarr update API")
	}

	var updates []servarrUpdate

	if err := json.Unmarshal(data, &updates); err != nil {
		return errors.Wrap(err, "could not read the Servarr update API's answer from %s", api)
	}

	// The API lists the newest few builds only, so a version past its wait
	// may have left it. That version goes unchecked by nobody: it is not
	// pinned, and the next one is once its wait is over.
	i := slices.IndexFunc(updates, func(u servarrUpdate) bool { return u.URL == rawURL })
	if i < 0 {
		return errors.Wrap(errMissing, "the Servarr update API at %s no longer lists it, so its hash cannot be checked there", api)
	}

	if want := strings.ToLower(updates[i].Hash); want != got.sha256 {
		return errors.Wrap(ErrChecksum, "its sha256 is %s, and the Servarr update API says %s", got.sha256, want)
	}

	return nil
}

// servarrUpdate is one update the Servarr update API lists.
type servarrUpdate struct {
	URL  string `json:"url"`
	Hash string `json:"hash"`
}

// checksumLine finds a file's hash in a checksum file as sha256sum and
// sha512sum write it: the hash, a space, and the name, which a * marks as
// read in binary mode.
func checksumLine(data []byte, name string) (string, bool) {
	scanner := bufio.NewScanner(bytes.NewReader(data))

	for scanner.Scan() {
		sum, file, ok := strings.Cut(strings.TrimSpace(scanner.Text()), " ")
		if !ok {
			continue
		}

		file = strings.TrimPrefix(strings.TrimLeft(file, " "), "*")
		if file == name && rxpHex.MatchString(sum) {
			return strings.ToLower(sum), true
		}
	}

	return "", false
}

var (
	rxpHex = regexp.MustCompile(`^([0-9A-Fa-f]{64}|[0-9A-Fa-f]{128})$`)
	// rxpFileName is a name bump keeps a download under, which a program
	// gets as an argument.
	rxpFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
)

// fileName is the last part of a URL's path.
func fileName(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}

	return path.Base(parsed.Path)
}

// verifyDownload runs the publisher's signature check of a download, and
// returns what passed.
func (j *job) verifyDownload(ctx context.Context, t *upstream.Track, spec *upstream.Prebuilt, tg *tag, values upstream.Values, got download) (string, error) {
	if spec.Verify == upstream.VerifyNone {
		return upstream.VerifyNone, nil
	}

	if j.opts.NoVerify {
		return "not checked: --no-verify", nil
	}

	switch spec.Verify {
	case upstream.VerifyCosignBlob:
		return j.verifyBlob(ctx, spec, values)
	case upstream.VerifyAttestation:
		err := j.runTool(ctx, "gh", "attestation", "verify", got.path, "--repo", t.Repo)

		return fmt.Sprintf("%s of %s", spec.Verify, t.Repo), err
	case upstream.VerifyRelease:
		err := j.runTool(ctx, "gh", "release", "verify-asset", tg.name, got.path, "--repo", t.Repo)

		return fmt.Sprintf("%s %s of %s", spec.Verify, tg.name, t.Repo), err
	default:
		return "", errors.New("verify %s is not one a download has", spec.Verify)
	}
}

// verifyBlob checks the signature of the checksum file the download was
// held to. The file is the bytes the hash was read from.
func (j *job) verifyBlob(ctx context.Context, spec *upstream.Prebuilt, values upstream.Values) (string, error) {
	file := upstream.Expand(spec.ChecksumFile, values)
	identity := upstream.Expand(spec.Identity, values)

	paths := make([]string, 0, 3)

	for _, rawURL := range []string{file, upstream.Expand(spec.Signature, values), upstream.Expand(spec.Certificate, values)} {
		data, err := j.fetch(ctx, rawURL)
		if err != nil {
			return "", errors.Wrap(err, "could not read %s", rawURL)
		}

		kept, err := j.keep(rawURL, bytes.NewReader(data))
		if err != nil {
			return "", err
		}

		paths = append(paths, kept)
	}

	args := slices.Concat(
		[]string{"verify-blob", "--certificate", paths[2], "--signature", paths[1], "--certificate-oidc-issuer", spec.Issuer},
		identityArgs(spec.Signer, identity),
		[]string{paths[0]},
	)

	if err := j.runTool(ctx, "cosign", args...); err != nil {
		return "", err
	}

	return fmt.Sprintf("%s of %s by %s", spec.Verify, fileName(file), identity+spec.IdentityRegexp), nil
}

func identityArgs(s upstream.Signer, identity string) []string {
	if s.IdentityRegexp != "" {
		return []string{"--certificate-identity-regexp", s.IdentityRegexp}
	}

	return []string{"--certificate-identity", identity}
}

// runTool runs a program that checks a signature, after asking once
// whether it is there at all.
func (j *job) runTool(ctx context.Context, name string, args ...string) error {
	if err := j.tool(ctx, name); err != nil {
		return err
	}

	res, err := j.files.Run(ctx, host.Command{Name: name, Args: args})
	if err != nil {
		if exit, ok := errors.AsType[*host.ExitError](err); ok {
			return errors.Wrap(ErrSignature, "%s %s exited %d: %s", name, strings.Join(args, " "), exit.Result.ExitCode, strings.TrimSpace(res.Stderr))
		}

		return errors.Wrap(err, "could not run %s", name)
	}

	return nil
}

// ErrChecksum and ErrSignature are a download or an image that failed a
// check: a hash that disagrees with a source the recipe names, or a
// signature that does not hold. Either may be an upstream under attack, so
// the bot tells them apart from a failure to ask.
var (
	ErrChecksum  = errors.Sentinel("the checksums disagree")
	ErrSignature = errors.Sentinel("the signature check failed")
)

// ErrNoTool is a program a signature check needs that the machine lacks.
var ErrNoTool = errors.Sentinel("no program to check a signature with")

// tool reports whether a program runs. One that exits non-zero runs: it
// is there.
func (j *job) tool(ctx context.Context, name string) error {
	if err, ok := j.tools[name]; ok {
		return err
	}

	arg := "version"
	if name == "gh" {
		arg = "--version"
	}

	var missing error

	if _, err := j.files.Run(ctx, host.Command{Name: name, Args: []string{arg}}); err != nil {
		if _, ran := errors.AsType[*host.ExitError](err); !ran {
			missing = errors.MarkInvalid(errors.Wrap(ErrNoTool, "%s checks this recipe's signatures and does not run here (%s): install it, or bump with --no-verify, and then nothing checks them, the pull request's CI included", name, err))
		}
	}

	j.tools[name] = missing

	return missing
}

func (j *job) pinImages(ctx context.Context, c *candidate) ([]recipe.LockImage, []ImagePin, error) {
	spec := j.up.ImageOf(c.track)

	var (
		images []recipe.LockImage
		pins   []ImagePin
	)

	for _, combo := range j.combinations() {
		tg := c.version.tags[tagKey(c.track, combo)]
		values := upstream.Values{Version: c.version.version, Tag: tg.name, Variants: combo}

		pin, err := j.pinImage(ctx, spec, values)
		if err != nil {
			return nil, nil, err
		}

		pin.Variants = variantsOf(combo)
		pins = append(pins, pin)
		images = append(images, recipe.LockImage{Arch: slices.Clone(architectures), Variants: pin.Variants, Image: pin.Image, Digest: pin.Digest})
	}

	return images, pins, nil
}

// pinImage reads the digest of an image's index from its registry, as
// skopeo inspect --raw does, with no pull, and holds the index to both
// architectures.
func (j *job) pinImage(ctx context.Context, spec *upstream.Image, values upstream.Values) (ImagePin, error) {
	repository := j.r.Source.Image.Image
	tagName := upstream.Expand(spec.Tag, values)
	pin := ImagePin{Image: repository + ":" + tagName}

	resp, err := j.registry.Manifest(ctx, http.MethodGet, repository, tagName)
	if err != nil {
		return pin, errors.Wrap(err, "could not ask for image %s", pin.Image)
	}

	switch {
	case resp.Status == http.StatusNotFound:
		return pin, errors.Wrap(errMissing, "image %s", pin.Image)
	case !resp.OK():
		return pin, errors.New("could not ask for image %s: the registry answered %s", pin.Image, resp.StatusText)
	}

	// The digest is the hash of what the registry sent, which a pull by
	// digest gets the same bytes of. A header that says otherwise is a
	// registry not to be believed.
	sum := sha256.Sum256(resp.Body)
	pin.Digest = "sha256:" + hex.EncodeToString(sum[:])

	if header := resp.Header.Get("Docker-Content-Digest"); header != "" && header != pin.Digest {
		return pin, errors.Wrap(ErrChecksum, "image %s: the registry sent bytes of digest %s and says %s", pin.Image, pin.Digest, header)
	}

	if missing := missingPlatforms(resp.Body); len(missing) > 0 {
		return pin, errors.Wrap(errMissing, "image %s has no %s image", pin.Image, strings.Join(missing, " or "))
	}

	pin.Verified = upstream.VerifyNone

	switch {
	case spec.Verify == upstream.VerifyNone:
	case j.opts.NoVerify:
		pin.Verified = "not checked: --no-verify"
	default:
		args := slices.Concat(
			[]string{"verify", "--certificate-oidc-issuer", spec.Issuer},
			identityArgs(spec.Signer, upstream.Expand(spec.Identity, values)),
			[]string{repository + "@" + pin.Digest},
		)

		if err := j.runTool(ctx, "cosign", args...); err != nil {
			return pin, errors.Wrap(err, "image %s", pin.Image)
		}

		pin.Verified = fmt.Sprintf("%s by %s", spec.Verify, spec.Identity+spec.IdentityRegexp)
	}

	return pin, nil
}

// missingPlatforms returns the architectures an index has no Linux image
// for. A manifest of one image says no platform, and has them all missing.
func missingPlatforms(body []byte) []string {
	var index struct {
		Manifests []indexEntry `json:"manifests"`
	}

	if err := json.Unmarshal(body, &index); err != nil {
		return slices.Clone(architectures)
	}

	return slices.DeleteFunc(slices.Clone(architectures), func(arch string) bool {
		return slices.ContainsFunc(index.Manifests, func(m indexEntry) bool {
			return m.Platform.OS == "linux" && m.Platform.Architecture == arch
		})
	})
}

// indexEntry is one image of an index.
type indexEntry struct {
	Platform struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform"`
}

// download is a file bump downloaded, kept for the programs that check
// it, with its hashes.
type download struct {
	path   string
	sha256 string
	sha512 string
}

// download fetches a URL once in a run, hashing it as it goes to disk.
func (j *job) download(ctx context.Context, rawURL string) (download, error) {
	if got, ok := j.downloads[rawURL]; ok {
		return got, nil
	}

	resp, err := j.get(ctx, rawURL)
	if err != nil {
		return download{}, err
	}

	defer resp.Body.Close()

	sum256, sum512 := sha256.New(), sha512.New()

	kept, err := j.keep(rawURL, io.TeeReader(resp.Body, io.MultiWriter(sum256, sum512)))
	if err != nil {
		return download{}, err
	}

	got := download{path: kept, sha256: hexOf(sum256), sha512: hexOf(sum512)}
	j.downloads[rawURL] = got

	return got, nil
}

func hexOf(h hash.Hash) string {
	return hex.EncodeToString(h.Sum(nil))
}

// keep writes what a URL served into the work directory, in a directory
// of its own under the URL's file name, which gh and cosign are handed.
func (j *job) keep(rawURL string, r io.Reader) (string, error) {
	j.counter++

	dir := filepath.Join(j.workDir, fmt.Sprintf("%03d", j.counter))
	if err := j.files.MkdirAll(dir, 0o700); err != nil {
		return "", errors.Wrap(err, "could not keep %s", rawURL)
	}

	name := fileName(rawURL)
	if !rxpFileName.MatchString(name) {
		name = "download"
	}

	kept := filepath.Join(dir, name)

	if err := j.files.CreateFile(kept, r, 0o600); err != nil {
		return "", errors.Wrap(err, "could not download %s", rawURL)
	}

	return kept, nil
}

// fetch reads a small file of upstream into memory, once in a run.
func (j *job) fetch(ctx context.Context, rawURL string) ([]byte, error) {
	if data, ok := j.fetched[rawURL]; ok {
		return data, nil
	}

	resp, err := j.get(ctx, rawURL)
	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFetched+1))
	if err != nil {
		return nil, errors.Wrap(err, "could not read %s", rawURL)
	}

	if len(data) > maxFetched {
		return nil, errors.New("%s is past %d bytes", rawURL, maxFetched)
	}

	j.fetched[rawURL] = data

	return data, nil
}

// get asks for a URL, and has a 404 be errMissing: upstream has not
// published it.
func (j *job) get(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.Wrap(err, "could not ask for %s", rawURL)
	}

	req.Header.Set("User-Agent", j.userAgent)

	resp, err := j.client.Do(req)
	if err != nil {
		return nil, errors.Wrap(err, "could not download %s", rawURL)
	}

	switch {
	case resp.StatusCode == http.StatusNotFound:
		resp.Body.Close()

		return nil, errors.Wrap(errMissing, "%s", rawURL)
	case resp.StatusCode != http.StatusOK:
		resp.Body.Close()

		return nil, errors.New("could not download %s: %s", rawURL, resp.Status)
	}

	return resp, nil
}

// cleanup takes what the run kept out of the work directory.
func (j *job) cleanup() {
	for n := 1; n <= j.counter; n++ {
		// Best effort: the caller removes the work directory too.
		_ = j.files.RemoveAll(filepath.Join(j.workDir, fmt.Sprintf("%03d", n)))
	}
}
