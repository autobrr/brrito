package cli

import (
	"archive/tar"
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/incus"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/recipetest"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

const (
	// recipeDirFlag lays a recipe directory over the catalog. It is hidden:
	// brrito recipe test passes it to the brrito in its machine, with
	// recipeTestEnv set to 1, without which brrito refuses it.
	recipeDirFlag = "recipe-dir"
	recipeTestEnv = "BRRITO_RECIPE_TEST"

	// The machine of brrito recipe test.
	testImage          = "images:debian/13"
	testInstancePrefix = "brrito-recipe-test-"
	testBrrito         = "/usr/local/bin/brrito"
	// testRecipes is where a recipe from a directory goes on the machine.
	// It is outside the paths the test lists, so the remove step does not
	// take it for something the app left.
	testRecipes = "/var/lib/brrito-recipe-test"
	// A build compiles on a VM of this size, the one CI's build jobs use.
	testBuildCPUs   = 4
	testBuildMemory = "12GiB"

	// Covers an image download and a VM boot.
	testLaunchTimeout = 10 * time.Minute
	testDeleteTimeout = time.Minute
)

// testMachine is the throwaway machine of brrito recipe test, which an
// *incus.Instance is.
type testMachine interface {
	WaitReady(ctx context.Context) error
	Exec(ctx context.Context, command ...string) (incus.Result, error)
	PushFile(ctx context.Context, src, dst string, mode fs.FileMode) error
	Delete(ctx context.Context) error
}

const recipeTestLong = `Take one recipe through its life on a throwaway Incus machine: install with
what it requires and from its previous pin, upgrade to the newest, route
behind nginx, restart, repair, apply with nothing to change, and remove. The
first step that fails ends the test. It needs Incus, and no Go or checkout:
the machine runs this brrito, which it pushes in.

A recipe is one of this brrito's by name, or a directory with a slash in it,
such as ./recipes/sonarr, which stands in for the recipe of its name. What it
requires still comes from this brrito.

The steps:
  machine     online, with the owner, and Podman for an image or a build in
              a container
  install     what the recipe requires, then the recipe from its previous pin
  upgrade     brrito upgrade to the newest pin
  route       nginx after the app: its 401 without the login or with a wrong
              one, below 500 and not nginx's 401 with it, or the app's own
              401 for an app with a login of its own
  restart     brrito restart, healthy in a new run of the unit
  repair      the unit file deleted, doctor finds it, repair puts it back
  idempotent  brrito apply changes nothing
  remove      remove, then remove --purge of a second install, which leaves
              nothing

A step that does not apply to the recipe is skipped with the reason. So is
the whole test on a release the recipe does not install on, that has no
Podman for an image, or that no builder of a build runs on.

--source build compiles on a VM of 4 CPUs and 12 GiB. --keep leaves the
machine for a look, passed or not.`

func CommandRecipeTest(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "test <name | dir>",
		Short: "Take a recipe through its life on a throwaway machine",
		Long:  recipeTestLong,
		Example: `  brrito recipe test sonarr
  brrito recipe test ./recipes/sonarr --source image --image images:ubuntu/24.04
  brrito recipe test qbittorrent --source build --output=json`,
		Args: cobra.ExactArgs(1),
	}

	var opts recipeTestOptions

	addOutputFlag(command, &opts.output)
	command.Flags().StringVar(&opts.image, "image", testImage, "the Incus image the machine is launched from")
	command.Flags().StringVar(&opts.source, "source", "", "what the recipe is installed from, such as prebuilt, image or build (default: the recipe's default)")
	command.Flags().BoolVar(&opts.vm, "vm", false, "launch a virtual machine in place of a system container")
	command.Flags().BoolVar(&opts.keep, "keep", false, "keep the machine once the test ends")

	command.RunE = func(cmd *cobra.Command, args []string) error {
		return runRecipeTest(cmd, a, args[0], opts)
	}

	return command
}

type recipeTestOptions struct {
	output string
	image  string
	source string
	vm     bool
	keep   bool
}

func runRecipeTest(cmd *cobra.Command, a *app, arg string, opts recipeTestOptions) (err error) {
	ctx := cmd.Context()

	out, err := newPrinter(cmd.OutOrStdout(), opts.output)
	if err != nil {
		return err
	}

	u, err := recipeUnder(a.recipes, arg, opts.source)
	if err != nil {
		return err
	}

	launch := incus.LaunchOptions{
		Image: opts.image,
		Name:  testInstancePrefix + strings.ToLower(rand.Text()[:8]),
		VM:    opts.vm || u.source == recipe.SourceBuild,
		// An image runs in Podman, in the machine.
		Nesting: u.source == recipe.SourceImage,
	}

	if u.source == recipe.SourceBuild {
		launch.CPUs, launch.Memory = testBuildCPUs, testBuildMemory
	}

	self, err := a.executable()
	if err != nil {
		return errors.Wrap(err, "could not find the path of brrito")
	}

	out.line("test %s from %s on %s, in %s", u.shown, u.source, opts.image, launch.Name)

	doc := recipeTestJSON{
		Recipe:   u.recipe.Name,
		Source:   u.source,
		Image:    opts.image,
		VM:       launch.VM,
		Instance: launch.Name,
		Kept:     opts.keep,
		Steps:    []recipeTestStepJSON{},
	}

	if u.fromDir {
		doc.Dir = u.shown
	}

	m, brrito, err := a.bootMachine(ctx, launch, self, u.tree, u.recipe.Name, u.fromDir)
	if m != nil {
		// A machine that is left behind is an error of its own, and the
		// error of a test before it keeps the exit code.
		defer func() {
			if leaveErr := a.leaveMachine(out, m, launch.Name, opts.keep); leaveErr != nil {
				if err == nil {
					err = leaveErr
				} else {
					fmt.Fprintf(cmd.ErrOrStderr(), "Error: %s\n", leaveErr)
				}
			}
		}()
	}

	if err != nil {
		return err
	}

	test := recipetest.New(u.recipe, u.catalog, m, recipetest.Options{Source: u.source, Brrito: brrito})

	result, runErr := test.Run(ctx, &recipeTestReporter{out: out, doc: &doc})

	return out.recipeTest(&doc, result, runErr, ctx.Err() != nil)
}

// recipeUnderTest is the recipe brrito recipe test takes, and the catalog
// it is in.
type recipeUnderTest struct {
	recipe  *recipe.Recipe
	catalog *catalog.Catalog
	// tree is the catalog's, with a recipe from a directory laid over it.
	tree    fs.FS
	fromDir bool
	// shown is the recipe as it was named.
	shown  string
	source string
}

// recipeUnder resolves the argument of brrito recipe test, a recipe of the
// binary or a directory, and the source it is installed from. A recipe that
// does not parse, or has no such source, is bad input.
func recipeUnder(base fs.FS, arg, source string) (recipeUnderTest, error) {
	names, err := catalog.Names(base)
	if err != nil {
		return recipeUnderTest{}, errors.Wrap(err, "could not load recipes")
	}

	target, err := lintTargetOf(arg, names, false)
	if err != nil {
		return recipeUnderTest{}, err
	}

	name, dir := target.target.Name, target.target.Dir
	u := recipeUnderTest{tree: base, fromDir: dir != "", shown: target.shown}

	if u.fromDir {
		u.tree = catalog.Overlay(base, map[string]fs.FS{name: os.DirFS(dir)})
	}

	u.catalog, err = catalog.NewCatalog(u.tree)
	if err != nil {
		return recipeUnderTest{}, errors.MarkInvalid(errors.Wrap(err, "brrito recipe lint %s says more", target.shown))
	}

	u.recipe, err = u.catalog.FindByName(name)
	if err != nil {
		return recipeUnderTest{}, errors.MarkInvalid(err)
	}

	u.source = cmp.Or(source, u.recipe.Source.Default)
	if !slices.Contains(u.recipe.Source.Kinds(), u.source) {
		return recipeUnderTest{}, errors.Invalid("recipe %s has no %s source, only %s", name, u.source, strings.Join(u.recipe.Source.Kinds(), ", "))
	}

	return u, nil
}

// recipeCanceled is the result of a test that was stopped, whose step
// failed for that.
const recipeCanceled = "canceled"

// recipeTest prints how the test ended, and returns an error when a step
// failed or the test was stopped.
func (p *printer) recipeTest(doc *recipeTestJSON, result recipetest.Result, runErr error, canceled bool) error {
	doc.Release, doc.Arch = result.Release, result.Arch
	doc.Seconds = seconds(result.Elapsed)

	took := shortDuration(result.Elapsed.Round(time.Second))
	failed, isFailed := result.Failed()

	switch {
	case result.Skipped != "":
		doc.Result, doc.Reason = string(recipetest.Skipped), result.Skipped
		p.line("%s skipped on %s: %s", doc.Recipe, doc.Image, result.Skipped)
	case isFailed && canceled:
		doc.Result = recipeCanceled
		p.line("%s was stopped in its %s step on %s from %s, in %s", doc.Recipe, failed.Name, doc.Image, doc.Source, took)
	case isFailed:
		doc.Result = string(recipetest.Failed)
		p.line("%s failed its %s step on %s from %s, in %s", doc.Recipe, failed.Name, doc.Image, doc.Source, took)
	case runErr != nil:
		return errors.Wrap(runErr, "could not test recipe %s", doc.Recipe)
	default:
		doc.Result = string(recipetest.Passed)
		p.line("%s passed on %s from %s, in %s", doc.Recipe, doc.Image, doc.Source, took)
	}

	if p.json {
		if err := p.value(doc); err != nil {
			return err
		}
	}

	switch {
	case isFailed && canceled:
		return errors.New("the test of recipe %s was stopped in its %s step", doc.Recipe, failed.Name)
	case isFailed:
		return errors.New("recipe %s failed its %s step", doc.Recipe, failed.Name)
	}

	return nil
}

// bootMachine launches the machine, waits for it to boot, and pushes this
// brrito in, with the recipe when it is from a directory. It returns the
// command line that runs brrito there. The machine comes back once it is
// launched, so that the caller deletes it whatever fails after.
func (a *app) bootMachine(ctx context.Context, launch incus.LaunchOptions, self string, tree fs.FS, name string, fromDir bool) (testMachine, []string, error) {
	launchCtx, cancel := context.WithTimeout(ctx, testLaunchTimeout)
	defer cancel()

	m, err := a.launch(launchCtx, launch)
	if err != nil {
		if m != nil {
			dropLaunch(m)
		}

		return nil, nil, errors.Wrap(err, "could not launch the machine; incus delete --force %s takes it if incus made it after all", launch.Name)
	}

	if err := m.WaitReady(launchCtx); err != nil {
		return m, nil, errors.Wrap(err, "could not boot machine %s", launch.Name)
	}

	if err := m.PushFile(ctx, self, testBrrito, 0o755); err != nil {
		return m, nil, err //nolint:wrapcheck // incus says what it pushed where.
	}

	brrito := []string{"brrito"}

	if fromDir {
		dst, err := pushRecipe(ctx, m, tree, name)
		if err != nil {
			return m, nil, err
		}

		brrito = []string{"env", recipeTestEnv + "=1", "brrito", "--" + recipeDirFlag, dst}
	}

	return m, brrito, nil
}

// dropLaunch deletes what a launch that failed may have made. Most never
// made anything, so what the delete says is of no use.
func dropLaunch(m testMachine) {
	ctx, cancel := context.WithTimeout(context.Background(), testDeleteTimeout)
	defer cancel()

	_ = m.Delete(ctx)
}

// leaveMachine deletes the machine, or says where it is when it is kept.
// The command's context may be canceled by now.
func (a *app) leaveMachine(out *printer, m testMachine, name string, keep bool) error {
	if keep {
		out.line("kept %s: incus delete --force %s takes it", name, name)

		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), testDeleteTimeout)
	defer cancel()

	if err := m.Delete(ctx); err != nil {
		return errors.Wrap(err, "could not delete %s, which incus delete --force %s takes", name, name)
	}

	return nil
}

// pushRecipe copies the recipe of name in tree onto the machine, as it was
// read here, and returns its directory there. A link is copied as what it
// points to, as the catalog reads it.
func pushRecipe(ctx context.Context, m testMachine, tree fs.FS, name string) (string, error) {
	dir, err := fs.Sub(tree, name)
	if err != nil {
		return "", errors.Wrap(err, "could not open recipe %s", name)
	}

	archive, err := os.CreateTemp("", "brrito-recipe-*.tar")
	if err != nil {
		return "", errors.Wrap(err, "could not pack recipe %s", name)
	}

	defer os.Remove(archive.Name())

	if err := packRecipe(archive, dir); err != nil {
		_ = archive.Close()

		return "", errors.Wrap(err, "could not pack recipe %s", name)
	}

	if err := archive.Close(); err != nil {
		return "", errors.Wrap(err, "could not pack recipe %s", name)
	}

	dst := testRecipes + "/recipes/" + name
	packed := testRecipes + "/" + name + ".tar"

	if err := m.PushFile(ctx, archive.Name(), packed, 0o600); err != nil {
		return "", err //nolint:wrapcheck // incus says what it pushed where.
	}

	if _, err := m.Exec(ctx, "sh", "-c", `rm -rf "$1" && mkdir -p "$1" && tar --extract --no-same-owner --file "$2" --directory "$1" && rm "$2"`, "sh", dst, packed); err != nil {
		return "", errors.Wrap(err, "could not unpack recipe %s on the machine", name)
	}

	return dst, nil
}

// packRecipe writes the files of a recipe's directory to w as a tar.
func packRecipe(w io.Writer, dir fs.FS) error {
	tw := tar.NewWriter(w)

	err := fs.WalkDir(dir, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}

		info, err := fs.Stat(dir, path)
		if err != nil {
			return err //nolint:wrapcheck // The walk wraps it once.
		}

		if info.IsDir() {
			if d.Type()&fs.ModeSymlink != 0 {
				return errors.New("%s links to a directory, which a recipe may not", path)
			}

			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: path + "/", Mode: 0o755})
		}

		data, err := fs.ReadFile(dir, path)
		if err != nil {
			return err //nolint:wrapcheck // The walk wraps it once.
		}

		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: path, Mode: int64(info.Mode().Perm()), Size: int64(len(data))}); err != nil {
			return err //nolint:wrapcheck // The walk wraps it once.
		}

		_, err = tw.Write(data)

		return err //nolint:wrapcheck // The walk wraps it once.
	})
	if err != nil {
		return errors.Wrap(err, "could not walk the recipe")
	}

	return errors.Wrap(tw.Close(), "could not write the archive")
}

// overlayDirs lays recipe directories over the catalog's tree, each in
// place of the recipe of its name.
func overlayDirs(base fs.FS, dirs []string) (fs.FS, error) {
	laid := make(map[string]fs.FS, len(dirs))

	for _, arg := range dirs {
		dir, err := filepath.Abs(arg)
		if err != nil {
			return nil, errors.Wrap(err, "could not find --%s %s", recipeDirFlag, arg)
		}

		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return nil, errors.Invalid("--%s %s is not a directory", recipeDirFlag, arg)
		}

		name := filepath.Base(dir)
		if !fs.ValidPath(name) || name == "." {
			return nil, errors.Invalid("--%s %s is no recipe's directory", recipeDirFlag, arg)
		}

		if _, twice := laid[name]; twice {
			return nil, errors.Invalid("--%s names recipe %s twice", recipeDirFlag, name)
		}

		laid[name] = os.DirFS(dir)
	}

	return catalog.Overlay(base, laid), nil
}

// recipeTestReporter prints each step as it ends, and gathers them for the
// JSON.
type recipeTestReporter struct {
	out *printer
	doc *recipeTestJSON
}

func (r *recipeTestReporter) StepStarted(string) {}

func (r *recipeTestReporter) StepEnded(s recipetest.StepResult) {
	r.doc.Steps = append(r.doc.Steps, recipeTestStepJSON{
		Name:    s.Name,
		Result:  string(s.Outcome),
		Detail:  s.Detail,
		Seconds: seconds(s.Elapsed),
	})

	first, rest, _ := strings.Cut(s.Detail, "\n")

	r.out.line("%-10s  %-7s  %6s  %s", s.Name, s.Outcome, shortDuration(s.Elapsed.Round(time.Second)), first)

	for line := range strings.Lines(rest) {
		r.out.line("    %s", strings.TrimRight(line, "\n"))
	}
}

// recipeTestJSON is what brrito recipe test prints as JSON, once it is done.
type recipeTestJSON struct {
	Recipe string `json:"recipe"`
	// Dir is the directory as it was named, left out for a recipe of the
	// binary.
	Dir      string `json:"dir,omitzero"`
	Source   string `json:"source"`
	Image    string `json:"image"`
	VM       bool   `json:"vm"`
	Instance string `json:"instance"`
	Kept     bool   `json:"kept"`
	// Release and Arch are the machine's, once the machine step read them.
	Release string `json:"release,omitzero"`
	Arch    string `json:"arch,omitzero"`
	// Result is passed, failed, skipped or canceled, and Reason why it
	// skipped.
	Result  string               `json:"result"`
	Reason  string               `json:"reason,omitzero"`
	Seconds float64              `json:"seconds"`
	Steps   []recipeTestStepJSON `json:"steps"`
}

type recipeTestStepJSON struct {
	Name    string  `json:"name"`
	Result  string  `json:"result"`
	Detail  string  `json:"detail,omitzero"`
	Seconds float64 `json:"seconds"`
}

// seconds is a duration in seconds, to a tenth.
func seconds(d time.Duration) float64 {
	return math.Round(d.Seconds()*10) / 10
}
