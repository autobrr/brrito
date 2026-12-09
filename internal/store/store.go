// Package store keeps artifacts: what a source produced for one version of
// an app. Each artifact unpacks to a directory of its own that never changes
// afterwards, and an instance points at the one it runs. Several versions
// then sit side by side, and an upgrade or a rollback moves a link.
package store

import (
	"context"
	"crypto/sha256"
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

	"github.com/autobrr/bale/internal/buildinfo"
	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/pkg/errors"
)

// ErrChecksum reports a download whose content is not what its sha256 pins.
var ErrChecksum = errors.Sentinel("checksum mismatch")

const (
	downloadsDir = "downloads"
	// The download unpacks into files, and bin links to its executables.
	filesDir = "files"
	binDir   = "bin"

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
	RemoveAll(name string) error
	Sync(name string) error
}

type httpClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// Artifact is one download for one version of an app.
type Artifact struct {
	// App is the name of the recipe.
	App     string
	Version string
	URL     string
	SHA256  string
	// Bins are the executables inside the download, as paths relative to
	// its root.
	Bins []string
}

// ID names the artifact's directory: the version, then a hash over
// everything that decides what the directory holds. Two artifacts that
// differ in any of it never share a directory, which is what lets a stored
// one stay untouched.
func (a Artifact) ID() string {
	// The order a recipe lists its bins in changes nothing in the directory.
	bins := slices.Sorted(slices.Values(a.Bins))
	sum := sha256.Sum256([]byte(a.SHA256 + "\n" + strings.Join(bins, "\n")))

	return a.Version + "-" + hex.EncodeToString(sum[:])[:12]
}

func (a Artifact) validate() error {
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

	if !isTarGz(a.URL) {
		return errors.New("url '%s' is not a .tar.gz or .tgz, the only format supported", a.URL)
	}

	names := make(map[string]struct{}, len(a.Bins))

	for _, bin := range a.Bins {
		if path.Clean(bin) != bin || !filepath.IsLocal(bin) {
			return errors.New("bin '%s' must be a plain path relative to the download", bin)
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

func isTarGz(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}

	return strings.HasSuffix(u.Path, ".tar.gz") || strings.HasSuffix(u.Path, ".tgz")
}

// Store keeps artifacts below one directory, /opt/bale/store on a real
// machine, and downloads that wait to be unpacked below another,
// /var/lib/bale/cache.
//
// Two processes must not add to it at once. The apply lock sees to that.
type Store struct {
	files    files
	http     httpClient
	dir      string
	cacheDir string
}

func NewStore(files files, client httpClient, dir, cacheDir string) *Store {
	return &Store{
		files:    files,
		http:     client,
		dir:      dir,
		cacheDir: cacheDir,
	}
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
	if err := a.validate(); err != nil {
		return "", errors.Wrap(err, "could not add artifact")
	}

	dir := s.Dir(a)

	_, err := s.files.Stat(dir)
	if err == nil {
		return dir, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return "", errors.Wrap(err, "could not add artifact: %s %s", a.App, a.Version)
	}

	archive, err := s.fetch(ctx, a)
	if err != nil {
		return "", err
	}

	if err := s.unpack(a, archive, dir); err != nil {
		return "", err
	}

	// The archive has no use once it is unpacked, and it can be large.
	if err := s.files.RemoveAll(archive); err != nil {
		return "", errors.Wrap(err, "could not remove download: %s", a.URL)
	}

	return dir, nil
}

// fetch returns the path of the artifact's download, verified. It skips the
// network when an earlier run got as far as the download and no further.
func (s *Store) fetch(ctx context.Context, a Artifact) (string, error) {
	name := filepath.Join(s.cacheDir, downloadsDir, a.SHA256)

	if _, err := s.files.Stat(name); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", errors.Wrap(err, "could not download: %s", a.URL)
		}

		if err := s.download(ctx, a.URL, name); err != nil {
			return "", err
		}
	}

	// A file from an earlier run is checked like a fresh one. Its name says
	// what it should hold, and only its content says what it does.
	if err := s.verify(name, a); err != nil {
		return "", err
	}

	return name, nil
}

func (s *Store) download(ctx context.Context, rawURL, name string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return errors.Wrap(err, "could not download: %s", rawURL)
	}

	req.Header.Set("User-Agent", "bale/"+buildinfo.Version)

	resp, err := s.http.Do(req)
	if err != nil {
		// The client's error names the method and the URL, and so does the wrap.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}

		return errors.Wrap(err, "could not download: %s", rawURL)
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return errors.New("could not download: %s: the server answered %s", rawURL, resp.Status)
	}

	if err := s.files.MkdirAll(filepath.Dir(name), dirMode); err != nil {
		return errors.Wrap(err, "could not download: %s", rawURL)
	}

	// The file gets its name once all of it has arrived, so a run that is
	// killed leaves nothing a later run takes for the download.
	partial := name + ".partial"

	if err := s.files.RemoveAll(partial); err != nil {
		return errors.Wrap(err, "could not download: %s", rawURL)
	}

	if err := s.files.CreateFile(partial, resp.Body, downloadMode); err != nil {
		return errors.Wrap(err, "could not download: %s", rawURL)
	}

	if err := s.files.Rename(partial, name); err != nil {
		return errors.Wrap(err, "could not download: %s", rawURL)
	}

	return nil
}

func (s *Store) verify(name string, a Artifact) error {
	file, err := s.files.Open(name)
	if err != nil {
		return errors.Wrap(err, "could not verify download: %s", a.URL)
	}

	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return errors.Wrap(err, "could not verify download: %s", a.URL)
	}

	got := hex.EncodeToString(hash.Sum(nil))
	if got == a.SHA256 {
		return nil
	}

	// Best effort. A file that stays is checked again by the next run, and
	// one that goes lets that run download afresh.
	_ = s.files.RemoveAll(name)

	return errors.Wrap(ErrChecksum, "could not verify download: %s: sha256 is %s, expected %s", a.URL, got, a.SHA256)
}
