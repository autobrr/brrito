// Package store keeps artifacts: what a source produced for one version of
// an app. Each artifact unpacks to a directory of its own that never changes
// afterwards, and an instance points at the one it runs. Several versions
// then sit side by side, and an upgrade or a rollback moves a link.
package store

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/autobrr/brrito/internal/buildinfo"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

// ErrChecksum reports a download whose content is not what its sha256 pins.
var ErrChecksum = errors.Sentinel("checksum mismatch")

var errStalled = errors.Sentinel("download stalled")

const (
	// CAPackage is the apt package that holds the CA certificates a download
	// over https is checked against. Go reads them once per process, so it
	// has to be installed before the first download of a run.
	CAPackage = "ca-certificates"

	// caBundle is where Go looks for them first on Debian and Ubuntu.
	caBundle = "/etc/ssl/certs/ca-certificates.crt"

	// stallTimeout is how long a server may send nothing. A download may take
	// as long as it needs, but the apply lock is held all the while, and a
	// connection that went quiet would hold it for good.
	stallTimeout = 2 * time.Minute

	downloadsDir = "downloads"
	// The download unpacks into files, and bin links to its executables.
	// Each extra download unpacks into a directory of its own in extra.
	filesDir = "files"
	binDir   = "bin"
	extraDir = "extra"

	// A unit runs as the instance's owner, who has to read everything in here.
	dirMode  fs.FileMode = 0o755
	fileMode fs.FileMode = 0o644
	execMode fs.FileMode = 0o755
	// A download is nobody's business until it is verified and unpacked.
	downloadMode fs.FileMode = 0o600
)

var (
	rxpApp     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	rxpVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,63}$`)
	rxpSHA256  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type files interface {
	Stat(name string) (host.FileInfo, error)
	Open(name string) (io.ReadCloser, error)
	CreateFile(name string, r io.Reader, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Symlink(target, name string) error
	Rename(oldname, newname string) error
	Remove(name string) error
	RemoveAll(name string) error
	Sync(name string) error
}

// trees is what copying a build's output needs beside files: to walk a
// tree without following a symlink in it.
type trees interface {
	Lstat(name string) (host.FileInfo, error)
	Readlink(name string) (string, error)
	ReadDir(name string) ([]string, error)
}

type machine interface {
	files
	trees
}

type httpClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// Format is how a download holds the app.
type Format string

const (
	// FormatTarGz is a gzipped tar archive, unpacked into the artifact.
	FormatTarGz Format = "tar.gz"
	// FormatTarXz is a tar archive compressed with xz, unpacked the same
	// way.
	FormatTarXz Format = "tar.xz"
	// FormatBinary is a download that is the program itself, such as a
	// static build. It goes into the artifact under the name of its one bin.
	FormatBinary Format = "binary"
)

// Artifact is one download for one version of an app.
type Artifact struct {
	// App is the name of the recipe.
	App     string
	Version string
	URL     string
	SHA256  string
	Format  Format
	// Bins are the executables inside the download, as paths relative to
	// its root. A binary download has one, which is the name it gets.
	Bins []string
	// Extras are more downloads the app runs with, such as a program it
	// calls, each unpacked into a directory of its own beside the files.
	Extras []Extra
}

// Extra is a download an artifact holds beside its own, pinned by its hash
// as the artifact's is.
type Extra struct {
	// Name is the extra's directory in the artifact.
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	// Format is an archive's, tar.gz or tar.xz.
	Format Format `json:"format"`
}

// ExtraDir is the directory an artifact's directory holds an extra in.
func ExtraDir(name string) string {
	return filepath.Join(extraDir, name)
}

// rxpExtraName holds an extra's name to one plain directory name.
var rxpExtraName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ID names the artifact's directory: the version, then a hash over
// everything that decides what the directory holds. Two artifacts that
// differ in any of it never share a directory, which is what lets a stored
// one stay untouched.
func (a Artifact) ID() string {
	// The order a recipe lists its bins in changes nothing in the directory.
	// A line break keeps them apart, which validate refuses inside a bin.
	bins := slices.Sorted(slices.Values(a.Bins))
	input := a.SHA256 + "\n" + strings.Join(bins, "\n")

	// A tar.gz hashes as it did before formats existed, so its directory
	// keeps its name. Anything else starts with its format, which is no hex
	// digest, so the two never hash the same text.
	if a.Format != FormatTarGz {
		input = string(a.Format) + "\n" + input
	}

	// An artifact without extras hashes as it did before they existed. The
	// lines of the extras hold tabs, which validate refuses in a bin, so
	// they never read as one.
	var b strings.Builder

	b.WriteString(input)

	for _, extra := range slices.SortedFunc(slices.Values(a.Extras), func(x, y Extra) int { return strings.Compare(x.Name, y.Name) }) {
		b.WriteString("\nextra\t" + extra.Name + "\t" + string(extra.Format) + "\t" + extra.SHA256)
	}

	sum := sha256.Sum256([]byte(b.String()))

	return a.Version + "-" + hex.EncodeToString(sum[:])[:12]
}

// Validate refuses an artifact the store cannot hold: a name that would lead
// out of the store, a sha256 that is no hex digest, or bins the format
// cannot have.
func (a Artifact) Validate() error {
	// App and Version become directory names, so neither may hold a
	// separator or lead out of the store.
	if !rxpApp.MatchString(a.App) {
		return errors.New("app '%s' is not a recipe name", a.App)
	}

	if !rxpVersion.MatchString(a.Version) {
		return errors.New("version '%s' has characters outside letters, digits and . _ + ~ -", a.Version)
	}

	if !rxpSHA256.MatchString(a.SHA256) {
		return errors.New("sha256 must be 64 lowercase hex characters")
	}

	switch a.Format {
	case FormatTarGz, FormatTarXz:
	case FormatBinary:
		if len(a.Bins) != 1 || strings.Contains(a.Bins[0], "/") {
			return errors.New("a binary download has one bin, the file name it gets: %v", a.Bins)
		}
	default:
		return errors.New("unknown format '%s': must be tar.gz, tar.xz or binary", a.Format)
	}

	if err := validateExtras(a.Extras); err != nil {
		return err
	}

	return validateBins(a.Bins, "download")
}

// validateExtras holds each extra to a name that is one directory, of its
// own, and to a hash and an archive the store unpacks.
func validateExtras(extras []Extra) error {
	for n, extra := range extras {
		if !rxpExtraName.MatchString(extra.Name) {
			return errors.New("extra '%s' must be named with a lowercase letter, then lowercase letters, digits and underscores", extra.Name)
		}

		if slices.ContainsFunc(extras[:n], func(other Extra) bool { return other.Name == extra.Name }) {
			return errors.New("two extras are named '%s'", extra.Name)
		}

		if !rxpSHA256.MatchString(extra.SHA256) {
			return errors.New("extra %s: sha256 must be 64 lowercase hex characters", extra.Name)
		}

		if extra.Format != FormatTarGz && extra.Format != FormatTarXz {
			return errors.New("extra %s: unknown format '%s': must be tar.gz or tar.xz", extra.Name, extra.Format)
		}
	}

	return nil
}

// validateBins holds bins to plain paths inside what holds them, a download
// or a build's output, each with a base name of its own.
func validateBins(bins []string, in string) error {
	names := make(map[string]struct{}, len(bins))

	for _, bin := range bins {
		// The root itself passes for a clean local path.
		plain := bin != "." && path.Clean(bin) == bin && filepath.IsLocal(bin)
		if !plain || strings.ContainsFunc(bin, unicode.IsControl) {
			return errors.New("bin '%s' must be a plain path to a file in the %s", bin, in)
		}

		// Every bin is linked into one directory under its own name.
		name := path.Base(bin)
		if _, ok := names[name]; ok {
			return errors.New("two bins are named '%s'", name)
		}

		names[name] = struct{}{}
	}

	return nil
}

// Store keeps artifacts below one directory, /opt/brrito/store on a real
// machine, and downloads that wait to be unpacked below another,
// /var/lib/brrito/cache.
//
// Two processes must not add to it at once. The apply lock sees to that.
type Store struct {
	files    machine
	http     httpClient
	dir      string
	cacheDir string
	// retried hears of each download that failed and is about to be tried
	// again, and wait is the pause before that. Tests take the time out.
	retried func(Retry)
	wait    func(ctx context.Context, d time.Duration) error
}

func NewStore(files machine, client httpClient, dir, cacheDir string) *Store {
	return &Store{
		files:    files,
		http:     client,
		dir:      dir,
		cacheDir: cacheDir,
		retried:  func(Retry) {},
		wait:     sleep,
	}
}

// OnRetry sets the one listener that hears of a download brrito tries again.
func (s *Store) OnRetry(listener func(Retry)) {
	s.retried = listener
}

// Dir is the directory the artifact has once Add stored it.
func (s *Store) Dir(a Artifact) string {
	return filepath.Join(s.dir, a.App, a.ID())
}

// Add makes sure the store holds the artifact and returns its directory. A
// missing one is downloaded, checked against its sha256 and unpacked. One
// that is there is left alone, as a stored artifact never changes.
//
// The directory holds the download in files, and bin with a link to each
// executable under its base name.
func (s *Store) Add(ctx context.Context, a Artifact) (string, error) {
	if err := a.Validate(); err != nil {
		return "", errors.Wrap(err, "could not add artifact")
	}

	dir := s.Dir(a)
	archive := s.archive(a.SHA256)

	info, err := s.files.Stat(dir)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := s.fetch(ctx, a.URL, a.SHA256, archive); err != nil {
			return "", err
		}

		for _, extra := range a.Extras {
			if err := s.fetch(ctx, extra.URL, extra.SHA256, s.archive(extra.SHA256)); err != nil {
				return "", err
			}
		}

		if err := s.unpack(ctx, a, archive, dir); err != nil {
			return "", err
		}
	case err != nil:
		return "", errors.Wrap(err, "could not add artifact: %s %s", a.App, a.Version)
	case !info.IsDir():
		return "", errors.New("could not add artifact: %s %s: %s is not a directory", a.App, a.Version, dir)
	}

	// The archive has no use once it is unpacked, and it can be large. A
	// stored artifact comes through here as well: a run that was killed right
	// after it unpacked left its download behind.
	if err := s.files.RemoveAll(archive); err != nil {
		return "", errors.Wrap(err, "could not remove download: %s", a.URL)
	}

	for _, extra := range a.Extras {
		if err := s.files.RemoveAll(s.archive(extra.SHA256)); err != nil {
			return "", errors.Wrap(err, "could not remove download: %s", extra.URL)
		}
	}

	return dir, nil
}

// archive is where a download waits to be unpacked, by its hash.
func (s *Store) archive(sum string) string {
	return filepath.Join(s.cacheDir, downloadsDir, sum)
}

// fetch leaves what the URL names at name, verified against its sha256. It
// skips the network when an earlier run got as far as the download and no
// further.
func (s *Store) fetch(ctx context.Context, rawURL, sum, name string) error {
	_, err := s.files.Stat(name)

	switch {
	case err == nil:
		// A file from an earlier run is checked like a fresh one. Its name
		// says what it should hold, and only its content says what it does:
		// nothing flushes a download to disk, so a power cut leaves the name
		// on a file that is short or empty.
		err := s.verify(name, rawURL, sum)
		if err == nil {
			return nil
		}

		// verify removed the file, and the server still has the right one.
		if !errors.Is(err, ErrChecksum) {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return errors.Wrap(err, "could not download: %s", rawURL)
	}

	if err := s.get(ctx, rawURL, name); err != nil {
		return err
	}

	return s.verify(name, rawURL, sum)
}

// get leaves what the URL names at name. A URL that is an absolute path is a
// file on the machine, such as a program the user built, and it is copied
// the way a download is saved.
func (s *Store) get(ctx context.Context, rawURL, name string) error {
	if !filepath.IsAbs(rawURL) {
		return s.download(ctx, rawURL, name)
	}

	// A regular file copies in moments, so the context is checked once,
	// before the copy starts.
	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "could not copy: %s", rawURL)
	}

	info, err := s.files.Stat(rawURL)
	if err != nil {
		return errors.Wrap(err, "could not copy: %s", rawURL)
	}

	// The open of a FIFO waits for a writer, and a device such as /dev/zero
	// never ends, so brrito would hang or fill the disk.
	if !info.Mode.IsRegular() {
		return errors.New("could not copy: %s: not a regular file", rawURL)
	}

	file, err := s.files.Open(rawURL)
	if err != nil {
		return errors.Wrap(err, "could not copy: %s", rawURL)
	}

	defer file.Close()

	return s.save(file, name, "copy", rawURL)
}

// download fetches the URL and tries again, a few times and with a longer
// pause each time, when the network or the server failed in a way that may
// pass: a dropped connection, a timeout, a 5xx or a 429. An answer such as
// 404 stays the same however often it is asked, and a checksum mismatch is
// found after the download and is the file's.
func (s *Store) download(ctx context.Context, rawURL, name string) error {
	for attempt := 1; ; attempt++ {
		err := s.attempt(ctx, rawURL, name)

		failure, ok := errors.AsType[*transient](err)
		if !ok {
			return err
		}

		if attempt == downloadAttempts {
			return errors.Wrap(failure.err, "gave up after %d attempts", downloadAttempts)
		}

		delay := retryDelay(attempt, failure.after)
		s.retried(Retry{URL: rawURL, Attempt: attempt, Delay: delay, Err: failure.err})

		if err := s.wait(ctx, delay); err != nil {
			return errors.Wrap(err, "could not download: %s", rawURL)
		}
	}
}

// attempt is one try at the download.
func (s *Store) attempt(ctx context.Context, rawURL, name string) error {
	parent := ctx

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// The timer runs from the request on and starts over each time the
	// server sends something.
	stall := time.AfterFunc(stallTimeout, func() { cancel(errStalled) })
	defer stall.Stop()

	err := s.transfer(ctx, rawURL, name, stall)
	if err == nil {
		return nil
	}

	// A stall ends the request through its context, and reported as it comes
	// that reads as if someone had stopped the run. A stall is not retried:
	// it held the apply lock for two minutes already, and every try would
	// hold it as long again. A server that sends no headers fails sooner,
	// on the client's own timeout, and that is retried.
	if errors.Is(context.Cause(ctx), errStalled) {
		return errors.New("could not download: %s: the server sent nothing for %s", rawURL, stallTimeout)
	}

	// A run that was stopped is not tried again, whatever the network said
	// as the request ended.
	if parent.Err() != nil {
		if failure, ok := errors.AsType[*transient](err); ok {
			return failure.err
		}
	}

	return err
}

func (s *Store) transfer(ctx context.Context, rawURL, name string, stall *time.Timer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return errors.Wrap(err, "could not download: %s", rawURL)
	}

	req.Header.Set("User-Agent", "brrito/"+buildinfo.Version)
	// The sha256 pins the bytes of the file. Left to itself the client asks
	// for gzip and unpacks an answer marked as gzip, which is how some
	// servers mark a .tar.gz, and then the hash is of other bytes.
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := s.http.Do(req)
	if err != nil {
		// The client's error names the method and the URL, and so does the wrap.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}

		if s.noCertificates(err) {
			return errors.Wrap(err, "could not download: %s: the machine has no CA certificates to check the server against, which the %s package installs", rawURL, CAPackage)
		}

		err = errors.Wrap(err, "could not download: %s", rawURL)
		if passing(err) {
			return &transient{err: err}
		}

		return err
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := errors.New("could not download: %s: the server answered %s", rawURL, resp.Status)

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
			return &transient{err: err, after: retryAfter(resp.Header.Get("Retry-After"))}
		}

		return err
	}

	body := &bodyReader{r: resp.Body}

	err = s.save(io.TeeReader(body, progress{stall: stall}), name, "download", rawURL)
	// A body that broke off is the network's failure, whatever the protocol
	// called it: HTTP/2 reports a reset stream with an error type of its
	// own. One of the disk's, such as a full one, comes back the same next
	// time. A run that was stopped or stalled is told apart by attempt.
	if err != nil && body.err != nil {
		return &transient{err: err}
	}

	return err
}

// save writes what r holds to name, and an error says it could not do what
// verb names with the source. The file gets its name once all of it has
// arrived, so a run that is killed leaves nothing a later run takes for the
// download.
func (s *Store) save(r io.Reader, name, verb, source string) error {
	if err := s.files.MkdirAll(filepath.Dir(name), dirMode); err != nil {
		return errors.Wrap(err, "could not %s: %s", verb, source)
	}

	partial := name + partialSuffix

	if err := s.files.RemoveAll(partial); err != nil {
		return errors.Wrap(err, "could not %s: %s", verb, source)
	}

	if err := s.files.CreateFile(partial, r, downloadMode); err != nil {
		return errors.Wrap(err, "could not %s: %s", verb, source)
	}

	if err := s.files.Rename(partial, name); err != nil {
		return errors.Wrap(err, "could not %s: %s", verb, source)
	}

	return nil
}

// progress takes a copy of what a download reads and starts the stall timer
// over each time something arrives.
type progress struct {
	stall *time.Timer
}

func (p progress) Write(b []byte) (int, error) {
	p.stall.Reset(stallTimeout)

	return len(b), nil
}

func (s *Store) verify(name, rawURL, sum string) error {
	file, err := s.files.Open(name)
	if err != nil {
		return errors.Wrap(err, "could not verify download: %s", rawURL)
	}

	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return errors.Wrap(err, "could not verify download: %s", rawURL)
	}

	got := hex.EncodeToString(hash.Sum(nil))
	if got == sum {
		return nil
	}

	// Best effort. The next download replaces a file that stays.
	_ = s.files.RemoveAll(name)

	return errors.Wrap(ErrChecksum, "could not verify download: %s: sha256 is %s, expected %s", rawURL, got, sum)
}

// noCertificates reports whether a download failed for want of the
// machine's CA certificates, rather than for a server whose certificate
// nobody vouches for.
func (s *Store) noCertificates(err error) bool {
	_, unknown := errors.AsType[x509.UnknownAuthorityError](err)
	_, none := errors.AsType[x509.SystemRootsError](err)

	if !unknown && !none {
		return false
	}

	_, statErr := s.files.Stat(caBundle)

	return errors.Is(statErr, fs.ErrNotExist)
}
