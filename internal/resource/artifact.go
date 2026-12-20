package resource

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"io/fs"
	"path"
	"path/filepath"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

const KindArtifact = "artifact"

// FormatBuild is the format of an artifact brrito compiled, where a
// download's says how the download holds the app.
const FormatBuild store.Format = "build"

// The unit runs as the instance's owner through the link, so the directory
// the link is in has to be open to them.
const linkDirMode fs.FileMode = 0o755

type artifactFiles interface {
	Stat(name string) (host.FileInfo, error)
	Readlink(name string) (string, error)
	Open(name string) (io.ReadCloser, error)
	MkdirAll(name string, perm fs.FileMode) error
	Symlink(target, name string) error
	Rename(oldname, newname string) error
	Remove(name string) error
}

type artifactStore interface {
	Dir(a store.Artifact) string
	Add(ctx context.Context, a store.Artifact) (string, error)
}

// Artifact is the version of an app that an instance runs: an artifact in
// the store, and the link that points the instance at it. The instance's
// unit runs through the link, so moving the link is what changes the version.
type Artifact struct {
	// Link is the instance's `current` symlink.
	Link    string `json:"-"`
	App     string `json:"app"`
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	// Format is how the download holds the app. State from before formats
	// existed has none, and that download was a tar.gz.
	Format store.Format `json:"format"`
	Bins   []string     `json:"bins"`
	// Extras are the downloads the artifact holds beside its own. State
	// from before they existed has none, and so does every artifact of a
	// recipe that declares none.
	Extras []store.Extra `json:"extras,omitzero"`
	// Dir is the artifact's directory in the store. State keeps it so that
	// what an instance uses can be told without its recipe.
	Dir string `json:"dir"`
	// Build is what the artifact was compiled from and on, for one brrito
	// built. A download has none.
	Build *ArtifactBuild `json:"build,omitzero"`

	files artifactFiles
	store artifactStore
	// compile puts a build into the store and returns the sha256 of each
	// bin as built. An artifact read from state has none: it is only ever
	// removed or put back.
	compile func(ctx context.Context) (map[string]string, error)
}

// ArtifactBuild is what state keeps of a build: all that went into it, so
// that what an instance runs can be told without its recipe, and the hash
// of each program that came out.
type ArtifactBuild struct {
	// Builder is the builder that compiled it, and Image the builder image
	// by its digest, or Release the release of the machine it was compiled
	// against.
	Builder string `json:"builder"`
	Image   string `json:"image,omitzero"`
	Release string `json:"release,omitzero"`
	// Sources are the tarballs it was compiled from.
	Sources []BuildSource `json:"sources"`
	// Definition is the sha256 over the recipe's script and its patches.
	Definition string `json:"definition"`
	// Patches are the user's patches, in the order they applied.
	Patches []BuildPatch `json:"patches,omitzero"`
	// Skipped are the recipe's patches the build left out, since it fetched
	// no source of theirs.
	Skipped []string `json:"skipped,omitzero"`
	// Outputs holds the sha256 of each bin as built, by the bin's path.
	Outputs map[string]string `json:"outputs,omitzero"`
}

// BuildSource is one source of a build, by the name the lock gives it.
type BuildSource struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// BuildPatch is one patch of the user's that a build applied.
type BuildPatch struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// BuiltArtifact is a build as the store holds it.
type BuiltArtifact struct {
	App     string
	Version string
	Bins    []string
	// Dir is the build's directory in the store.
	Dir   string
	Build ArtifactBuild
}

// NewBuiltArtifact is the artifact of an instance that runs what brrito
// compiled. compile puts the build into the store when it is not there, and
// returns the sha256 of each bin.
func NewBuiltArtifact(files artifactFiles, link string, b BuiltArtifact, compile func(ctx context.Context) (map[string]string, error)) *Artifact {
	return &Artifact{
		Link:    link,
		App:     b.App,
		Version: b.Version,
		Format:  FormatBuild,
		Bins:    b.Bins,
		Dir:     b.Dir,
		Build:   &b.Build,
		files:   files,
		compile: compile,
	}
}

func NewArtifact(files artifactFiles, artifacts artifactStore, link string, a store.Artifact) *Artifact {
	return &Artifact{
		Link:    link,
		App:     a.App,
		Version: a.Version,
		URL:     a.URL,
		SHA256:  a.SHA256,
		Format:  a.Format,
		Bins:    a.Bins,
		Extras:  a.Extras,
		Dir:     artifacts.Dir(a),
		files:   files,
		store:   artifacts,
	}
}

// LoadArtifact builds an artifact from what state keeps of it.
func LoadArtifact(files artifactFiles, artifacts artifactStore, id string, attrs jsontext.Value) (*Artifact, error) {
	a := &Artifact{Link: id, files: files, store: artifacts}

	if err := json.Unmarshal(attrs, a); err != nil {
		return nil, errors.Wrap(err, "could not read artifact from state: %s", id)
	}

	a.Format = cmp.Or(a.Format, store.FormatTarGz)

	return a, nil
}

func (a *Artifact) Kind() string {
	return KindArtifact
}

func (a *Artifact) ID() string {
	return a.Link
}

func (a *Artifact) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(a)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode artifact: %s", a.Link)
	}

	return attrs, nil
}

func (a *Artifact) Diff(_ context.Context) (Change, error) {
	target, err := a.files.Readlink(a.Link)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Change{Action: ActionCreate}, nil
		}

		return Change{}, errors.Wrap(err, "could not check artifact link: %s", a.Link)
	}

	if target != a.Dir {
		return update([]Difference{{Field: "artifact", Have: filepath.Base(target), Want: filepath.Base(a.Dir)}}), nil
	}

	// The link is right and leads nowhere when the store lost the artifact.
	if _, err := a.files.Stat(a.Dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return update([]Difference{{Field: "store", Have: "missing", Want: filepath.Base(a.Dir)}}), nil
		}

		return Change{}, errors.Wrap(err, "could not check artifact: %s", a.Dir)
	}

	return Change{Action: ActionNone}, nil
}

func (a *Artifact) Apply(ctx context.Context) error {
	change, err := a.Diff(ctx)
	if err != nil {
		return err
	}

	if change.Action == ActionNone {
		return nil
	}

	dir, err := a.fetch(ctx)
	if err != nil {
		return err
	}

	if err := a.files.MkdirAll(filepath.Dir(a.Link), linkDirMode); err != nil {
		return errors.Wrap(err, "could not link artifact: %s", a.Link)
	}

	return a.point(dir)
}

// Fetch puts the artifact into the store and leaves the link alone. An apply
// that has to stop the app before the link moves downloads first with it.
func (a *Artifact) Fetch(ctx context.Context) error {
	_, err := a.fetch(ctx)

	return err
}

func (a *Artifact) fetch(ctx context.Context) (string, error) {
	if a.Format == FormatBuild {
		return a.built(ctx)
	}

	dir, err := a.store.Add(ctx, store.Artifact{
		App:     a.App,
		Version: a.Version,
		URL:     a.URL,
		SHA256:  a.SHA256,
		Format:  a.Format,
		Bins:    a.Bins,
		Extras:  a.Extras,
	})
	if err != nil {
		return "", errors.Wrap(err, "could not store artifact: %s %s", a.App, a.Version)
	}

	return dir, nil
}

// built makes sure the store holds the build, and keeps the hash of each
// bin for state.
func (a *Artifact) built(ctx context.Context) (string, error) {
	if a.compile == nil || a.Build == nil {
		return "", errors.New("could not store artifact: %s %s: nothing says how it was built", a.App, a.Version)
	}

	outputs, err := a.compile(ctx)
	if err != nil {
		return "", err
	}

	a.Build.Outputs = outputs

	return a.Dir, nil
}

// Altered compares each bin of a build with the hash state keeps of it as
// built, and returns a difference for each that is another file by now. A
// download, and a build from before its hashes were kept, has none.
func (a *Artifact) Altered() ([]Difference, error) {
	if a.Build == nil {
		return nil, nil
	}

	var differences []Difference

	for _, bin := range a.Bins {
		want, ok := a.Build.Outputs[bin]
		if !ok {
			continue
		}

		have, err := a.hash(filepath.Join(a.Dir, "bin", path.Base(bin)))
		if errors.Is(err, fs.ErrNotExist) {
			have = "missing"
		} else if err != nil {
			return nil, err
		}

		if have != want {
			differences = append(differences, Difference{Field: bin, Have: have, Want: want + ", as it was built"})
		}
	}

	return differences, nil
}

func (a *Artifact) hash(name string) (string, error) {
	file, err := a.files.Open(name)
	if err != nil {
		return "", errors.Wrap(err, "could not check artifact")
	}

	defer file.Close()

	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", errors.Wrap(err, "could not check artifact: %s", name)
	}

	return hex.EncodeToString(sum.Sum(nil)), nil
}

// point moves the link to target in one step, so whoever follows the link
// finds the old artifact or the new one and never a gap.
func (a *Artifact) point(target string) error {
	tmp := a.Link + ".tmp"

	// A run that was killed between the two steps below may have left one.
	if err := a.files.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not link artifact: %s", a.Link)
	}

	if err := a.files.Symlink(target, tmp); err != nil {
		return errors.Wrap(err, "could not link artifact: %s", a.Link)
	}

	if err := a.files.Rename(tmp, a.Link); err != nil {
		return errors.Wrap(err, "could not link artifact: %s", a.Link)
	}

	return nil
}

// Stays is always false: the link is brrito's own and holds nothing of the
// user's.
func (a *Artifact) Stays(_ bool) bool {
	return false
}

// Delete removes the link. The artifact stays in the store, where another
// instance may use it.
func (a *Artifact) Delete(_ context.Context, _ bool) error {
	if err := a.files.Remove(a.Link); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove artifact link: %s", a.Link)
	}

	return nil
}

type artifactSnapshot struct {
	Exists bool   `json:"exists"`
	Target string `json:"target,omitzero"`
}

// ArtifactTarget returns where an artifact link pointed when the snapshot
// was taken, and nothing for a link that was not there.
func ArtifactTarget(snapshot jsontext.Value) (string, error) {
	var found artifactSnapshot
	if err := json.Unmarshal(snapshot, &found); err != nil {
		return "", errors.Wrap(err, "could not read snapshot of artifact link")
	}

	return found.Target, nil
}

func (a *Artifact) Snapshot(_ context.Context) (jsontext.Value, error) {
	var snapshot artifactSnapshot

	target, err := a.files.Readlink(a.Link)

	switch {
	case err == nil:
		snapshot = artifactSnapshot{Exists: true, Target: target}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return nil, errors.Wrap(err, "could not check artifact link: %s", a.Link)
	}

	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of artifact link: %s", a.Link)
	}

	return data, nil
}

// Restore points the link back at the artifact Snapshot found, which is how
// a failed upgrade returns to the version that ran before.
func (a *Artifact) Restore(ctx context.Context, data jsontext.Value) error {
	var snapshot artifactSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of artifact link: %s", a.Link)
	}

	if !snapshot.Exists {
		return a.Delete(ctx, false)
	}

	return a.point(snapshot.Target)
}
