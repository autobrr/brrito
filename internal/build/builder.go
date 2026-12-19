package build

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// One name for every build's unit and container. Builds run one at a
	// time, under the apply lock, so whatever a killed brrito left under
	// the name is stopped by the next build.
	unitName      = "brrito-build.service"
	containerName = "brrito-build"

	// The work directory holds the tree the builder gets, and beside it
	// what the script must not reach: the patches, and the list of
	// packages to hand back to apt.
	treeDir      = "tree"
	patchesDir   = "patches"
	packagesFile = "packages"

	// In the tree.
	srcDir     = "src"
	outDir     = "out"
	homeDir    = "home"
	tmpDir     = "tmp"
	apkDir     = "apk"
	scriptFile = "build.sh"
	setupFile  = "setup.sh"
	runFile    = "run.sh"

	// shell runs the script, in the container and on the machine. The
	// script starts with #!/bin/sh, and is no program of its own: a file
	// system mounted noexec would refuse it.
	shell = "/bin/sh"

	// Other users pass through and read, as the unit's user has to.
	dirMode  fs.FileMode = 0o755
	fileMode fs.FileMode = 0o644

	// cleanupTimeout bounds what a build does after its context ended:
	// handing its packages back to apt.
	cleanupTimeout = 5 * time.Minute
)

type files interface {
	ReadFile(name string) ([]byte, error)
	Open(name string) (io.ReadCloser, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error

	// What a sweep walks a tree with, without following a symlink in it.
	Lstat(name string) (host.FileInfo, error)
	Readlink(name string) (string, error)
	ReadDir(name string) ([]string, error)
}

type runner interface {
	Run(ctx context.Context, cmd host.Command) (host.Result, error)
	RunIsolated(ctx context.Context, run host.IsolatedRun) error
	EndIsolated(ctx context.Context, unit string) error
	RunContainer(ctx context.Context, run host.ContainerRun) error
	EndContainer(ctx context.Context, name string) error
	SystemBus() (bool, error)
	StartUnit(ctx context.Context, name string) error
}

type images interface {
	ImageExists(ctx context.Context, reference string) (bool, error)
	PullImage(ctx context.Context, reference string) error
}

type apt interface {
	Packages(ctx context.Context, names []string) ([]host.Package, error)
	UpdatePackageLists(ctx context.Context) error
	InstallPackages(ctx context.Context, names []string) error
	MarkPackagesAuto(ctx context.Context, names []string) error
}

type machine interface {
	files
	runner
	images
	apt
}

type artifacts interface {
	Unpack(ctx context.Context, src store.Source, dir string) error
	HasBuild(b store.Build) (bool, error)
	BuildDir(b store.Build) string
	AddBuild(ctx context.Context, b store.Build, out string) (string, error)
}

// Builder runs builds. One runs at a time: every build has the same work
// directory, unit and container, and the apply lock sees to it.
type Builder struct {
	host  machine
	store artifacts
	// images pulls the builder image, which is the host unless SetImages
	// names what records each pull.
	images images
	// workDir is where a build unpacks and compiles,
	// /var/lib/brrito/cache/build on a real machine. Every directory above
	// it lets other users through, and it is in no /tmp and no home: the
	// host builder's unit runs as a user of its own and sees neither.
	workDir string
	// logDir holds a log per build, /var/lib/brrito/builds on a real
	// machine.
	logDir string
	// Jobs is how many compiles the script may run at once, which it gets
	// as BRRITO_JOBS. It is the machine's CPUs unless set.
	Jobs int
}

func NewBuilder(h machine, artifacts artifacts, workDir, logDir string) *Builder {
	return &Builder{
		host:    h,
		store:   artifacts,
		images:  h,
		workDir: workDir,
		logDir:  logDir,
		Jobs:    runtime.NumCPU(),
	}
}

// SetImages has the builder pull its builder image through images, which
// records the pull for brrito gc.
func (b *Builder) SetImages(images images) {
	b.images = images
}

// Result is a build in the store. A build that failed has a result too,
// with what is known of it: its ID, its log when it got as far as one, and
// whether the builder image was pulled.
type Result struct {
	// ID is the name of the build's directory in the store.
	ID string
	// Dir is that directory, laid out as a download's.
	Dir string
	// Log is the file the build's output is in. It is empty for a build
	// the store held already, whose log may be long gone, and for one that
	// failed before it had a log.
	Log string
	// Built says this call compiled the build. It is false for one the
	// store held already.
	Built bool
	// PulledImage says this call pulled the builder image, which was not
	// in the machine's container storage before. It is set for a build
	// that failed after the pull too, since the image is there either way.
	PulledImage bool
	// Outputs holds the sha256 of each bin as built, by the bin's path.
	Outputs map[string]string
}

// LogPath is the file the build's log is in, whether the build ran yet or
// not: a directory per app, and a file named as the build's directory in
// the store is.
func (b *Builder) LogPath(spec *Spec) string {
	return filepath.Join(b.logDir, spec.App, spec.ID()+logSuffix)
}

// Dir is the directory the build has in the store, whether it is there yet
// or not.
func (b *Builder) Dir(spec *Spec) string {
	return b.store.BuildDir(spec.stored())
}

// Build makes sure the store holds the build and returns where. One that
// is there is left alone, as a stored artifact never changes. A missing
// one is compiled: its sources are fetched by sha256 and unpacked, the
// recipe's patches and then the user's are applied, the builder gets its
// packages, and the recipe's script runs in the builder with no network.
// What the script installed goes into the store when all of it worked.
//
// A patch that does not apply fails the build before anything is installed
// or compiled, with a *PatchError. A machine where systemd does not isolate
// the host builder's unit fails it with host.ErrNotIsolated.
//
// A build that fails leaves nothing in the store and no work directory,
// and its log where LogPath says. Its result still says what is known of
// it. One that was killed leaves its work directory, which the next build
// clears.
func (b *Builder) Build(ctx context.Context, spec *Spec) (Result, error) {
	stored := spec.stored()
	res := Result{ID: stored.ID()}

	has, err := b.store.HasBuild(stored)
	if err != nil {
		return res, errors.Wrap(err, "could not build %s %s", spec.App, spec.Version)
	}

	if !has {
		r := &run{b: b, spec: spec, logFile: b.LogPath(spec)}

		err := r.build(ctx)

		res.PulledImage = r.pulled

		// The log is named only once it is this build's.
		if r.handed {
			res.Log = r.logFile
		}

		switch {
		case err != nil && r.handed:
			return res, errors.Wrap(err, "could not build %s %s, the log is %s", spec.App, spec.Version, r.logFile)
		case err != nil:
			return res, errors.Wrap(err, "could not build %s %s", spec.App, spec.Version)
		}

		res.Built = true
	}

	res.Dir = b.store.BuildDir(stored)

	if res.Outputs, err = b.outputs(res.Dir, spec.Bins); err != nil {
		return res, errors.Wrap(err, "could not read build %s of %s", res.ID, spec.App)
	}

	return res, nil
}

// outputs hashes each bin of a stored build, through the link the store
// made to it.
func (b *Builder) outputs(dir string, bins []string) (map[string]string, error) {
	outputs := make(map[string]string, len(bins))

	for _, bin := range bins {
		sum, err := b.hashFile(filepath.Join(dir, "bin", path.Base(bin)))
		if err != nil {
			return nil, err
		}

		outputs[bin] = sum
	}

	return outputs, nil
}

func (b *Builder) hashFile(name string) (string, error) {
	file, err := b.host.Open(name)
	if err != nil {
		return "", errors.Wrap(err, "could not hash bin")
	}

	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", errors.Wrap(err, "could not hash bin: %s", name)
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

// run is one build under way.
type run struct {
	b       *Builder
	spec    *Spec
	logFile string
	// notes is what brrito itself has to say in the log, until the builder
	// gets the file: systemd and Podman append to it, and brrito writes it
	// whole.
	notes strings.Builder
	// handed says the notes are in the log, and the log is the builder's.
	handed bool
	pulled bool
}

func (r *run) tree() string {
	return filepath.Join(r.b.workDir, treeDir)
}

func (r *run) sourceDir(name string) string {
	return filepath.Join(r.tree(), srcDir, name)
}

func (r *run) note(format string, args ...any) {
	fmt.Fprintf(&r.notes, format+"\n", args...)
}

// handLog writes brrito's notes to the log, which whatever runs next
// appends to.
func (r *run) handLog() error {
	if r.handed {
		return nil
	}

	if err := r.b.host.WriteFile(r.logFile, []byte(r.notes.String()), fileMode); err != nil {
		return errors.Wrap(err, "could not write log")
	}

	r.handed = true

	return nil
}

func (r *run) build(ctx context.Context) (err error) {
	if err := r.checkBus(ctx); err != nil {
		return err
	}

	if err := r.clear(ctx); err != nil {
		return err
	}

	defer func() {
		// A build that failed before its builder ran has its notes still.
		if logErr := r.handLog(); logErr != nil && err == nil {
			err = logErr
		}

		// A tree of gigabytes has no use once the build ended, either way.
		// The list of packages stays when they could not be handed back,
		// for the next build to try.
		for _, dir := range []string{r.tree(), filepath.Join(r.b.workDir, patchesDir)} {
			if rmErr := r.b.host.RemoveAll(dir); rmErr != nil && err == nil {
				err = errors.Wrap(rmErr, "could not remove work directory")
			}
		}
	}()

	if err := r.prepare(ctx); err != nil {
		return err
	}

	if err := r.compile(ctx); err != nil {
		return err
	}

	if _, err := r.b.store.AddBuild(ctx, r.spec.stored(), filepath.Join(r.tree(), outDir)); err != nil {
		return err //nolint:wrapcheck // The store's error says what failed, and Build's wrap which build.
	}

	return nil
}

// checkBus refuses a container build on a machine without the system bus.
// The container builder is a plain podman run as root, which has systemd
// make a scope for the container over D-Bus. Without the bus crun fails with
// "cannot open sd-bus" and exit 127, which names neither D-Bus nor the fix,
// and only after the sources were fetched and the image pulled. Quadlet
// units need no bus, so a machine can run brrito's containers without one.
//
// Debian's dbus package starts no bus when it is installed, so a machine
// that just got it has none until the next boot. The socket unit is then
// there to start, which is what the boot would do.
func (r *run) checkBus(ctx context.Context) error {
	if r.spec.Builder != recipe.BuilderContainer {
		return nil
	}

	bus, err := r.b.host.SystemBus()
	if err != nil {
		return errors.Wrap(err, "could not check for the container builder's needs")
	}

	if bus {
		return nil
	}

	// A machine without the dbus package has no unit to start, and the
	// refusal below says what to install.
	if err := r.b.host.StartUnit(ctx, host.SystemBusUnit); err == nil {
		r.note("started %s, which the system bus was not up without", host.SystemBusUnit)

		if bus, err = r.b.host.SystemBus(); err != nil {
			return errors.Wrap(err, "could not check for the container builder's needs")
		}
	}

	if !bus {
		return errors.New("the container builder runs podman, which needs D-Bus's system bus, and this machine has none: sudo brrito repair podman installs dbus, or build with --set builder=host")
	}

	return nil
}

// clear ends what a killed brrito left of a build and removes its work
// directory. The unit or the container of such a build may still compile
// into the tree, so it goes first. Both are looked for whatever the
// builder: the build before may have been on the other one.
func (r *run) clear(ctx context.Context) error {
	// A build of the same inputs that failed before left a log under the
	// same name, which is not this build's.
	if err := r.b.host.RemoveAll(r.logFile); err != nil {
		return errors.Wrap(err, "could not clear log")
	}

	if err := r.b.host.EndIsolated(ctx, unitName); err != nil {
		return errors.Wrap(err, "could not stop the build before")
	}

	if err := r.endContainer(ctx); err != nil {
		return err
	}

	if err := r.handBackLeftover(ctx); err != nil {
		return err
	}

	for _, dir := range []string{r.tree(), filepath.Join(r.b.workDir, patchesDir)} {
		if err := r.b.host.RemoveAll(dir); err != nil {
			return errors.Wrap(err, "could not clear work directory")
		}
	}

	for _, dir := range []string{r.tree(), filepath.Dir(r.logFile)} {
		if err := r.b.host.MkdirAll(dir, dirMode); err != nil {
			return errors.Wrap(err, "could not create directory")
		}
	}

	return nil
}

// endContainer removes the container a killed brrito left of a build.
func (r *run) endContainer(ctx context.Context) error {
	err := r.b.host.EndContainer(ctx, containerName)

	switch {
	// A machine without Podman has no container to remove.
	case err == nil, errors.Is(err, host.ErrNoPodman):
		return nil
	case ctx.Err() != nil, r.spec.Builder == recipe.BuilderContainer:
		return errors.Wrap(err, "could not stop the build before")
	}

	// A build on the host has no use for Podman, and one that is broken
	// runs no container that could write into the tree.
	r.note("podman could not be asked for a container the build before may have left: %v", err)

	return nil
}

// prepare leaves the tree ready for the builder: the sources unpacked and
// patched, and the script beside them.
func (r *run) prepare(ctx context.Context) error {
	spec := r.spec

	r.note("brrito build of %s %s as %s", spec.App, spec.Version, spec.ID())
	r.note("builder: %s", strings.TrimSpace(spec.Builder+" "+spec.Image+spec.Release))

	if variants := recipe.FormatVariants(spec.Variants); variants != "" {
		r.note("variants: %s", variants)
	}

	for _, patch := range spec.Skipped {
		r.note("patch %s is left out: this build fetches no source of its name", patch)
	}

	if err := r.ownPackages(ctx); err != nil {
		return err
	}

	for _, src := range spec.Sources {
		r.note("source %s: %s sha256 %s", src.Name, src.URL, src.SHA256)

		source := store.Source{URL: src.URL, SHA256: src.SHA256, Compression: src.Compression(), File: src.File()}

		if err := r.b.store.Unpack(ctx, source, r.sourceDir(src.Name)); err != nil {
			return err //nolint:wrapcheck // The store's error names the source, and Build's wrap the build.
		}
	}

	if err := r.applyPatches(ctx); err != nil {
		return err
	}

	for _, dir := range []string{outDir, homeDir, tmpDir} {
		if err := r.b.host.MkdirAll(filepath.Join(r.tree(), dir), dirMode); err != nil {
			return errors.Wrap(err, "could not create directory")
		}
	}

	if err := r.b.host.WriteFile(filepath.Join(r.tree(), scriptFile), []byte(spec.script), fileMode); err != nil {
		return errors.Wrap(err, "could not write script")
	}

	return nil
}

func (r *run) compile(ctx context.Context) error {
	if r.spec.Builder == recipe.BuilderContainer {
		return r.compileInContainer(ctx)
	}

	return r.compileOnHost(ctx)
}

// env is the script's contract: where its sources are, where to install,
// and what it builds.
func (r *run) env() []string {
	spec := r.spec
	tree := r.tree()

	env := make([]string, 0, 7+len(spec.Sources)+len(spec.Variants))
	env = append(env,
		"BRRITO_OUT="+filepath.Join(tree, outDir),
		"BRRITO_BUILDER="+spec.Builder,
		"BRRITO_ARCH="+spec.Arch,
		"BRRITO_VERSION="+spec.Version,
		"BRRITO_JOBS="+strconv.Itoa(max(r.b.Jobs, 1)),
		// The unit's user has no home, and its /tmp is in memory on some
		// releases, where a compile's temporary files do not fit.
		"HOME="+filepath.Join(tree, homeDir),
		"TMPDIR="+filepath.Join(tree, tmpDir),
	)

	for _, src := range spec.Sources {
		env = append(env, "BRRITO_SRC_"+strings.ToUpper(src.Name)+"="+r.sourceDir(src.Name))
	}

	for _, name := range slices.Sorted(maps.Keys(spec.Variants)) {
		env = append(env, "BRRITO_VARIANT_"+strings.ToUpper(name)+"="+spec.Variants[name])
	}

	return env
}

// compileOnHost runs the script as a unit of its own, against the
// release's libraries.
func (r *run) compileOnHost(ctx context.Context) (err error) {
	handBack, err := r.installPackages(ctx, r.spec.Packages)

	// Whatever was installed goes back to apt, also when the install
	// stopped half way and when ctx ended.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()

		if backErr := handBack(cleanup); backErr != nil && err == nil {
			err = backErr
		}
	}()

	if err != nil {
		return err
	}

	if err := r.handLog(); err != nil {
		return err
	}

	err = r.b.host.RunIsolated(ctx, host.IsolatedRun{
		Unit:    unitName,
		Command: []string{shell, "-eu", filepath.Join(r.tree(), scriptFile)},
		Env:     r.env(),
		Dir:     r.tree(),
		Log:     r.logFile,
	})
	if err != nil {
		return errors.Wrap(err, "host build failed")
	}

	return nil
}

// compileInContainer runs the script in a container of the builder image,
// which compiles every library in, so the program needs none of the
// machine's.
func (r *run) compileInContainer(ctx context.Context) error {
	spec := r.spec
	tree := r.tree()

	has, err := r.b.images.ImageExists(ctx, spec.Image)
	if err != nil {
		return errors.Wrap(err, "could not look for builder image")
	}

	if !has {
		r.note("pulling %s", spec.Image)

		if err := r.b.images.PullImage(ctx, spec.Image); err != nil {
			return errors.Wrap(err, "could not pull builder image")
		}

		r.pulled = true
	}

	if err := r.handLog(); err != nil {
		return err
	}

	container := host.ContainerRun{
		Container: containerName,
		Image:     spec.Image,
		Dir:       tree,
		Log:       r.logFile,
	}

	if len(spec.Packages) > 0 {
		if err := r.b.host.WriteFile(filepath.Join(tree, setupFile), []byte(setupScript(tree, spec.Packages)), fileMode); err != nil {
			return errors.Wrap(err, "could not write setup script")
		}

		// The one step with a network: the packages are the image's branch's
		// own, and the build that follows has none.
		setup := container
		setup.Command = []string{shell, filepath.Join(tree, setupFile)}
		setup.Network = true

		if err := r.b.host.RunContainer(ctx, setup); err != nil {
			return errors.Wrap(err, "could not fetch the builder's packages")
		}
	}

	if err := r.b.host.WriteFile(filepath.Join(tree, runFile), []byte(runScript(tree, len(spec.Packages) > 0)), fileMode); err != nil {
		return errors.Wrap(err, "could not write run script")
	}

	container.Command = []string{shell, filepath.Join(tree, runFile)}
	container.Env = r.env()

	if err := r.b.host.RunContainer(ctx, container); err != nil {
		return errors.Wrap(err, "container build failed")
	}

	return nil
}

// setupScript fetches the builder's packages into the tree, with every
// package they need, so that the build can install them with no network.
// A container is gone when its command ends, and what it installed with
// it, so the packages cross to the build's container as files.
//
// apk is the one package manager it knows, which is Alpine's. apk fetch
// exits 0 when it finds no package of a name, and then fetches none of
// them, so apk add is asked first, without installing, and fails for such a
// name. The tree's path and the package names hold nothing a shell reads.
func setupScript(tree string, packages []string) string {
	dir := filepath.Join(tree, apkDir)
	names := strings.Join(packages, " ")

	return `#!/bin/sh
set -eu
command -v apk >/dev/null || { echo "brrito: the builder image has no apk, the package manager a build's packages come from" >&2; exit 1; }
mkdir -p ` + dir + `
echo "brrito: fetching the builder's packages"
apk add --no-cache --simulate --quiet ` + names + `
apk fetch --no-cache --recursive --output ` + dir + ` ` + names + `
ls ` + dir + `/*.apk >/dev/null 2>&1 || { echo "brrito: apk fetched no package" >&2; exit 1; }
`
}

// runScript installs the packages the setup fetched and runs the build's
// script, with the shell options the script's contract names.
func runScript(tree string, packages bool) string {
	script := "#!/bin/sh\nset -eu\n"

	if packages {
		// No repository is asked: the files are all there is.
		script += `echo "brrito: installing the builder's packages"
apk add --no-network --repositories-file /dev/null ` + filepath.Join(tree, apkDir) + `/*.apk
`
	}

	return script + `echo "brrito: running the build script"
exec ` + shell + ` -eu ` + filepath.Join(tree, scriptFile) + "\n"
}
