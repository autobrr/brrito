// Package bump is brrito recipe bump: it reads a recipe's upstream.toml,
// asks upstream what is new, pins the downloads and images of a new version
// with the hashes and signatures upstream.toml names, drops the versions
// the lock no longer has to keep, and writes the lock in its canonical form.
//
// It is the one part of brrito that asks upstream what exists, which rule 4
// keeps out of an install and not out of the binary. It never runs what it
// downloads: it hashes, and hands files to cosign and gh.
//
// A build's sources are not bumped yet, and neither is a recipe the builds
// repo publishes, whose downloads come from its builds.
package bump

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipe/upstream"
	"github.com/autobrr/brrito/internal/registry"
	"github.com/autobrr/brrito/pkg/errors"
)

const lockFile = "versions.lock"

// DefaultGitHubAPI is where GitHub's API is.
const DefaultGitHubAPI = "https://api.github.com"

// files is the machine as bump uses it: to keep a download for the
// programs that check its signature, to run them, and to write the lock.
type files interface {
	Lstat(name string) (host.FileInfo, error)
	MkdirAll(name string, perm fs.FileMode) error
	CreateFile(name string, r io.Reader, perm fs.FileMode) error
	WriteFile(name string, data []byte, perm fs.FileMode) error
	RemoveAll(name string) error
	Run(ctx context.Context, cmd host.Command) (host.Result, error)
}

type Bumper struct {
	files     files
	client    *http.Client
	registry  *registry.Client
	userAgent string
	githubAPI string
	token     string
	// workDir is where downloads are kept while a program checks them. It
	// is the caller's, and bump leaves it as it found it.
	workDir string
	now     func() time.Time
}

func NewBumper(files files, client *http.Client, userAgent, workDir string) *Bumper {
	// A redirect off https would pin bytes anyone on the way could have
	// changed, and for a recipe whose one checksum is the download's own,
	// nothing would notice.
	httpsOnly := *client
	httpsOnly.CheckRedirect = checkRedirect

	return &Bumper{
		files:     files,
		client:    &httpsOnly,
		registry:  registry.NewClient(&httpsOnly, userAgent),
		userAgent: userAgent,
		githubAPI: DefaultGitHubAPI,
		workDir:   workDir,
		now:       time.Now,
	}
}

// maxRedirects is as many as net/http follows by default.
const maxRedirects = 10

func checkRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return errors.New("%s redirects to %s, which is not https", via[0].URL.Redacted(), req.URL.Redacted())
	}

	if len(via) >= maxRedirects {
		return errors.New("%s redirects more than %d times", via[0].URL.Redacted(), maxRedirects)
	}

	return nil
}

// SetGitHub sets where GitHub's API is and the token bump asks it with. A
// token is not needed, and raises the rate limit from 60 requests an hour.
func (b *Bumper) SetGitHub(api, token string) {
	b.githubAPI = strings.TrimSuffix(api, "/")
	b.token = token
}

// Target is a recipe to bump.
type Target struct {
	// Name is the name of the recipe's directory, which its own name has
	// to be.
	Name string
	FS   fs.FS
	// Dir is where the recipe is on disk, and empty for one of the binary,
	// whose lock bump cannot write.
	Dir string
}

type Options struct {
	// Version pins this version of a track, whatever its age and whether
	// it is the newest.
	Version string
	// DryRun writes nothing.
	DryRun bool
	// NoVerify skips the signature checks, for a machine without cosign
	// or gh. Hashes are still checked.
	NoVerify bool
}

// The status of a track after a run.
const (
	// StatusCurrent is a track whose newest version upstream is in the
	// lock.
	StatusCurrent = "current"
	// StatusAdded is a track a version was added to.
	StatusAdded = "added"
	// StatusWaiting is a track whose newer versions are all younger than
	// its wait.
	StatusWaiting = "waiting"
	// StatusIncomplete is a track whose new version upstream has published
	// for some variants or architectures and not all. Nothing is added
	// until it has them all.
	StatusIncomplete = "incomplete"
)

// Report is what a run found and did.
type Report struct {
	Recipe string
	Tracks []TrackReport
	// Added are the versions put into the lock.
	Added []Added
	// Dropped are the versions taken out, each with keep newer ones of
	// every kind it had.
	Dropped []string
	// Written is whether the lock was written.
	Written bool
}

// Changed reports whether the lock changed.
func (r *Report) Changed() bool {
	return len(r.Added) > 0 || len(r.Dropped) > 0
}

type TrackReport struct {
	Track  string
	Status string
	// Locked is the newest version the lock had of the track.
	Locked string
	// Newest is the newest version upstream has that the track takes,
	// however young.
	Newest string
	// Added is the version the run added, which a newer one still in its
	// wait leaves short of Newest.
	Added  string
	Detail string
}

// Added is one version put into the lock, with what each pin rests on.
type Added struct {
	Version  string
	Prebuilt []PrebuiltPin
	Images   []ImagePin
	// Skipped names each kind of source the version went in without, and
	// why.
	Skipped []Skipped
}

type PrebuiltPin struct {
	Arch     string
	Variants map[string]string
	URL      string
	SHA256   string
	// Checksums are the sources of the hash that agreed with the bytes,
	// the first one first.
	Checksums []string
	// Verified is the signature check that passed.
	Verified string
	// Extras are the extra downloads pinned beside this one.
	Extras []ExtraPin
}

// ExtraPin is an extra download pinned beside an artifact, with the
// version of the extra's own release it is of.
type ExtraPin struct {
	Name    string
	Version string
	PrebuiltPin
}

type ImagePin struct {
	Variants map[string]string
	Image    string
	Digest   string
	Verified string
}

type Skipped struct {
	Kind   string
	Reason string
}

// job is one run of Bump, with what it has read and downloaded.
type job struct {
	*Bumper

	r    *recipe.Recipe
	up   *upstream.Upstream
	opts Options

	pages     map[string]pageOf
	fetched   map[string][]byte
	downloads map[string]download
	tools     map[string]error
	counter   int
}

// Bump finds what is new for a recipe and pins it. The error is a failed
// run: upstream that could not be asked, a hash that disagrees, or a
// signature that does not verify. Nothing is written then.
func (b *Bumper) Bump(ctx context.Context, target Target, opts Options) (*Report, error) {
	// A recipe with no lock yet, or a lock of no versions, gets its first
	// version here.
	parse := recipe.Parse
	if unlocked(target.FS) {
		parse = recipe.ParseUnlocked
	}

	r, err := parse(target.FS)
	if err != nil {
		return nil, errors.Wrap(err, "could not load recipe %s", target.Name)
	}

	if r.Name != target.Name {
		return nil, errors.New("recipe %s is named '%s', which must match the directory", target.Name, r.Name)
	}

	if r.Packaged() {
		return nil, errors.Invalid("%s comes as a package of the release, so its lock has nothing to bump", r.Name)
	}

	up, err := upstream.Parse(target.FS, r)
	if err != nil {
		return nil, errors.Wrap(err, "could not read %s of %s", upstream.File, r.Name)
	}

	// Each is a recipe that is fine, and that a later brrito bumps.
	switch {
	case up.Publish != nil:
		return nil, errors.Invalid("%s is not bumped yet: autobrr/brrito-builds makes its downloads from its builds, and the sources of a build are not followed yet", r.Name)
	case r.Source.Default == recipe.SourceBuild:
		return nil, errors.Invalid("%s is not bumped yet: it installs from a build by default, and the sources of a build are not followed yet", r.Name)
	}

	j := &job{
		Bumper:    b,
		r:         r,
		up:        up,
		opts:      opts,
		pages:     map[string]pageOf{},
		fetched:   map[string][]byte{},
		downloads: map[string]download{},
		tools:     map[string]error{},
	}

	defer j.cleanup()

	return j.run(ctx, target)
}

// unlocked reports whether a recipe has no lock, or one that pins no
// version. A lock that does not parse is for recipe.Parse to report.
func unlocked(fsys fs.FS) bool {
	if _, err := fs.Stat(fsys, lockFile); errors.Is(err, fs.ErrNotExist) {
		return true
	}

	var lock recipe.Lock
	if err := recipe.Decode(fsys, lockFile, recipe.LockSchemaVersion, &lock); err != nil {
		return false
	}

	return len(lock.Versions) == 0
}

func (j *job) run(ctx context.Context, target Target) (*Report, error) {
	report := &Report{Recipe: j.r.Name}

	lists, members, err := j.listTracks(ctx)
	if err != nil {
		return nil, err
	}

	candidates, err := j.candidates(ctx, lists, members, report)
	if err != nil {
		return nil, err
	}

	lock := &recipe.Lock{Schema: j.r.Lock.Schema, Versions: slices.Clone(j.r.Lock.Versions)}

	for n, c := range candidates {
		if c == nil {
			continue
		}

		added, version, err := j.pin(ctx, c)
		if err != nil {
			return nil, errors.Wrap(err, "could not pin %s %s", j.r.Name, c.version.version)
		}

		if version == nil {
			report.Tracks[n].Status = StatusIncomplete
			report.Tracks[n].Detail = added.Skipped[0].Reason

			continue
		}

		lock.Versions = insert(lock.Versions, *version)
		members[n] = append(members[n], version.Version)
		report.Tracks[n].Status = StatusAdded
		report.Tracks[n].Added = version.Version
		report.Added = append(report.Added, *added)

		report.Dropped = append(report.Dropped, drop(lock, members[n], version.Version, j.up.Tracks[n].KeepOr())...)
	}

	for _, dropped := range report.Dropped {
		lock.Versions = slices.DeleteFunc(lock.Versions, func(v recipe.LockVersion) bool { return v.Version == dropped })
	}

	if !report.Changed() {
		return report, nil
	}

	data := lock.Format(j.r.Variants)

	// The lock the bot writes is one an install takes: every rule of
	// Parse holds for it, or nothing is written.
	if _, err := recipe.Parse(withLock{FS: target.FS, lock: data}); err != nil {
		return nil, errors.Wrap(err, "the lock bump wrote for %s does not parse", j.r.Name)
	}

	if j.opts.DryRun || target.Dir == "" {
		return report, nil
	}

	if err := j.write(target, data); err != nil {
		return nil, err
	}

	report.Written = true

	return report, nil
}

// listTracks reads each track's versions upstream, and which versions of
// the lock are of each track.
func (j *job) listTracks(ctx context.Context) ([][]*upstreamVersion, [][]string, error) {
	var (
		tracks  = j.up.Tracks
		lists   = make([][]*upstreamVersion, len(tracks))
		members = make([][]string, len(tracks))
		oldest  string
	)

	if n := len(j.r.Lock.Versions); n > 0 {
		oldest = j.r.Lock.Versions[n-1].Version
	}

	for n := range tracks {
		list, err := j.list(ctx, j.r, &tracks[n], oldest)
		if err != nil {
			return nil, nil, errors.Wrap(err, "could not read the versions of %s", tracks[n].Repo)
		}

		lists[n] = list
	}

	// One track has every version of the lock. With more, each version is
	// of the track upstream lists it under, so a version of Sonarr 4 is
	// never counted against Sonarr 5's keep.
	for _, v := range j.r.Lock.Versions {
		var of []int

		for n := range tracks {
			if len(tracks) == 1 || slices.ContainsFunc(lists[n], func(u *upstreamVersion) bool { return u.version == v.Version }) {
				of = append(of, n)
			}
		}

		switch len(of) {
		case 0:
			return nil, nil, errors.New("version %s of the lock is in no track: upstream lists it under none", v.Version)
		case 1:
			members[of[0]] = append(members[of[0]], v.Version)
		default:
			return nil, nil, errors.New("version %s of the lock is in more than one track: their matches overlap", v.Version)
		}
	}

	return lists, members, nil
}

// candidate is a version a track would add, with its tags.
type candidate struct {
	track   *upstream.Track
	version *upstreamVersion
}

// candidates picks what each track adds: the newest version upstream has
// been out for the track's wait and is newer than the lock's, or the
// version --version names.
func (j *job) candidates(ctx context.Context, lists [][]*upstreamVersion, members [][]string, report *Report) ([]*candidate, error) {
	out := make([]*candidate, len(lists))

	if j.opts.Version != "" {
		if err := j.pinned(lists, members, report, out); err != nil {
			return nil, err
		}

		return out, nil
	}

	for n, list := range lists {
		t := &j.up.Tracks[n]
		tr := TrackReport{Track: t.String(), Status: StatusCurrent}

		if len(members[n]) > 0 {
			tr.Locked = members[n][0]
		}

		if len(list) > 0 {
			tr.Newest = list[0].version
		}

		i, err := j.pick(ctx, t, list, &tr)
		if err != nil {
			return nil, err
		}

		if i >= 0 {
			out[n] = &candidate{track: t, version: list[i]}
		}

		report.Tracks = append(report.Tracks, tr)
	}

	return out, nil
}

// pick finds the newest version of a track's list that is newer than the
// lock's, has been out for the track's wait and has every release the
// recipe's variants need, and returns its index, or -1 with why in tr.
func (j *job) pick(ctx context.Context, t *upstream.Track, list []*upstreamVersion, tr *TrackReport) (int, error) {
	for n, v := range list {
		if tr.Locked != "" && compareVersions(v.version, tr.Locked) <= 0 {
			return -1, nil
		}

		age, err := j.age(ctx, t, v)
		if err != nil {
			return -1, err
		}

		if age < t.WaitOr() {
			tr.Status = StatusWaiting
			tr.Detail = fmt.Sprintf("%s is %s old, and the track waits %s", v.version, age.Round(time.Hour), t.WaitOr())

			continue
		}

		if missing := j.missingTags(t, v); len(missing) > 0 {
			tr.Status = StatusIncomplete
			tr.Detail = fmt.Sprintf("%s has no release for %s", v.version, strings.Join(missing, ", "))

			return -1, nil
		}

		return n, nil
	}

	return -1, nil
}

// pinned takes the version --version names, from the one track that has
// it.
func (j *job) pinned(lists [][]*upstreamVersion, members [][]string, report *Report, out []*candidate) error {
	found := false

	for n, list := range lists {
		t := &j.up.Tracks[n]
		tr := TrackReport{Track: t.String(), Status: StatusCurrent}

		if len(members[n]) > 0 {
			tr.Locked = members[n][0]
		}

		if len(list) > 0 {
			tr.Newest = list[0].version
		}

		i := slices.IndexFunc(list, func(v *upstreamVersion) bool { return v.version == j.opts.Version })
		if i >= 0 {
			found = true

			switch missing := j.missingTags(t, list[i]); {
			case slices.Contains(members[n], j.opts.Version):
				tr.Detail = j.opts.Version + " is in the lock"
			case len(missing) > 0:
				tr.Status = StatusIncomplete
				tr.Detail = fmt.Sprintf("%s has no release for %s", j.opts.Version, strings.Join(missing, ", "))
			default:
				out[n] = &candidate{track: t, version: list[i]}
			}
		}

		report.Tracks = append(report.Tracks, tr)
	}

	if !found {
		return errors.Invalid("no track of %s takes a version %s that upstream has", j.r.Name, j.opts.Version)
	}

	return nil
}

// age returns how long a version has been out: since the last of its tags
// came out, since a version is out once all of it is.
func (j *job) age(ctx context.Context, t *upstream.Track, v *upstreamVersion) (time.Duration, error) {
	var newest time.Time

	for _, key := range slices.Sorted(maps.Keys(v.tags)) {
		published, err := j.published(ctx, t, v.tags[key])
		if err != nil {
			return 0, errors.Wrap(err, "could not tell when %s came out", v.tags[key].name)
		}

		if published.After(newest) {
			newest = published
		}
	}

	return j.now().Sub(newest), nil
}

// combinations returns every set of values of the recipe's variants, by
// the recipe's order of the values, or one empty set for a recipe without
// variants.
func (j *job) combinations() []map[string]string {
	combos := []map[string]string{nil}

	for _, name := range slices.Sorted(maps.Keys(j.r.Variants)) {
		var next []map[string]string

		for _, combo := range combos {
			for _, value := range j.r.Variants[name].Values {
				c := maps.Clone(combo)
				if c == nil {
					c = map[string]string{}
				}

				c[name] = value
				next = append(next, c)
			}
		}

		combos = next
	}

	return combos
}

// tagKey returns the key of a version's tag for a set of variant values:
// the values of the variants the track reads from a tag.
func tagKey(t *upstream.Track, combo map[string]string) string {
	read := map[string]string{}
	for _, name := range t.Variants() {
		read[name] = combo[name]
	}

	if len(read) == 0 {
		return recipe.FormatVariants(nil)
	}

	return recipe.FormatVariants(read)
}

// missingTags returns the sets of variant values a version has no tag
// for.
func (j *job) missingTags(t *upstream.Track, v *upstreamVersion) []string {
	var missing []string

	for _, combo := range j.combinations() {
		key := tagKey(t, combo)
		if _, ok := v.tags[key]; !ok && !slices.Contains(missing, key) {
			missing = append(missing, key)
		}
	}

	return missing
}

// insert puts a version into the lock where its number puts it, newest
// first, as the lock's validation holds it.
func insert(versions []recipe.LockVersion, v recipe.LockVersion) []recipe.LockVersion {
	at := slices.IndexFunc(versions, func(have recipe.LockVersion) bool { return compareVersions(have.Version, v.Version) < 0 })
	if at < 0 {
		at = len(versions)
	}

	return slices.Insert(versions, at, v)
}

// drop returns the versions of a track the lock no longer keeps: those
// with keep newer versions of every kind of source they have. A version
// whose build waits for its download so never pushes out the last
// download a default install can get. The version just added stays.
func drop(lock *recipe.Lock, members []string, added string, keep int) []string {
	var dropped []string

	newer := map[string]int{}

	for _, v := range lock.Versions {
		if !slices.Contains(members, v.Version) {
			continue
		}

		kinds := kindsOf(v)

		if v.Version != added && len(kinds) > 0 && !slices.ContainsFunc(kinds, func(kind string) bool { return newer[kind] < keep }) {
			dropped = append(dropped, v.Version)
		}

		for _, kind := range kinds {
			newer[kind]++
		}
	}

	return dropped
}

func kindsOf(v recipe.LockVersion) []string {
	var kinds []string

	if len(v.Prebuilt) > 0 {
		kinds = append(kinds, recipe.SourcePrebuilt)
	}

	if len(v.Images) > 0 {
		kinds = append(kinds, recipe.SourceImage)
	}

	if len(v.Builds) > 0 {
		kinds = append(kinds, recipe.SourceBuild)
	}

	return kinds
}

// write puts the lock over the one on disk. A symlink is left alone, as
// lint --fix leaves it: the write would put a file in its place.
func (j *job) write(target Target, data []byte) error {
	name := filepath.Join(target.Dir, lockFile)

	// A first lock is as readable as the recipe beside it.
	mode := fs.FileMode(0o644)

	info, err := j.files.Lstat(name)

	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return errors.Wrap(err, "could not write %s", name)
	case info.IsSymlink():
		return errors.Invalid("%s is a symlink, which bump leaves alone: run it on the directory the lock is in", name)
	default:
		mode = info.Mode.Perm()
	}

	if err := j.files.WriteFile(name, data, mode); err != nil {
		return errors.Wrap(err, "could not write %s", name)
	}

	return nil
}

// withLock is a recipe's directory with another lock in it.
type withLock struct {
	fs.FS

	lock []byte
}

func (w withLock) ReadFile(name string) ([]byte, error) {
	if name == lockFile {
		return slices.Clone(w.lock), nil
	}

	return fs.ReadFile(w.FS, name) //nolint:wrapcheck // As an fs.FS returns it.
}
