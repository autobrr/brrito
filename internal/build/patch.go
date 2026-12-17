package build

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// PatchPackage is the apt package of the program that applies patches.
	// A build with a patch installs it when it is missing, before anything
	// else of the build, and leaves it installed.
	PatchPackage = "patch"

	patchProgram = "patch"
	patchSuffix  = ".patch"

	// patchMaxSize is how large a user's patch can be. brrito holds each in
	// memory, and a patch of megabytes is no patch someone wrote.
	patchMaxSize = 8 << 20

	// patchMaxLines is how many lines of patch's output an error carries
	// when none of them names a hunk. The log has them all.
	patchMaxLines = 20
)

// patchArgs are how every patch is applied. Fuzz 0 lets a hunk move to
// where its context is now, and never apply against context that changed,
// which is how a patch lands in code it was not written for. --forward
// fails one that is applied already in place of taking it out, and --batch
// asks nothing.
//
// --unified reads the file as the unified diff it was checked to hold, and
// as no ed script, which patch would run. A hunk that moved would leave the
// file from before beside the patched one, where a build that globs its
// sources finds it, without --no-backup-if-mismatch.
var patchArgs = []string{"-p1", "--forward", "--batch", "--fuzz=0", "--unified", "--no-backup-if-mismatch"}

// PatchError reports a patch that does not apply.
type PatchError struct {
	// Patch is the patch's file name, or its path in the recipe for one of
	// the recipe's own.
	Patch  string
	Source string
	// User says the patch is the user's and not the recipe's.
	User bool
	// Hunks is what patch said of the hunks that failed, or the end of its
	// output when it named none.
	Hunks []string
}

func (e *PatchError) Error() string {
	whose := "the recipe's patch"
	if e.User {
		whose = "patch"
	}

	return fmt.Sprintf("%s %s does not apply to source %s: %s", whose, e.Patch, e.Source, strings.Join(e.Hunks, ". "))
}

type patchFiles interface {
	Stat(name string) (host.FileInfo, error)
	ReadDir(name string) ([]string, error)
	ReadFile(name string) ([]byte, error)
}

// LoadPatches reads a user's patches from a directory. A patch of a source
// is in the directory named after the source, and a patch straight in dir
// is for the source named after the recipe, app. A directory that is not
// there holds no patches.
//
// Every file has to be a .patch file. An editor's copy or a note beside
// the patches would otherwise go unapplied without a word, or be applied.
// A name that starts with a dot is passed over, so that the directory can
// be a git checkout.
func LoadPatches(h patchFiles, dir, app string) ([]Patch, error) {
	names, err := h.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, errors.Wrap(err, "could not read patches")
	}

	var patches []Patch

	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			continue
		}

		full := filepath.Join(dir, name)

		info, err := h.Stat(full)
		if err != nil {
			return nil, errors.Wrap(err, "could not read patches")
		}

		if !info.IsDir() {
			patch, err := loadPatch(h, full, app, name, info)
			if err != nil {
				return nil, err
			}

			patches = append(patches, patch)

			continue
		}

		of, err := loadSourcePatches(h, full, name)
		if err != nil {
			return nil, err
		}

		patches = append(patches, of...)
	}

	slices.SortFunc(patches, func(a, b Patch) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Name, b.Name))
	})

	return patches, nil
}

func loadSourcePatches(h patchFiles, dir, source string) ([]Patch, error) {
	names, err := h.ReadDir(dir)
	if err != nil {
		return nil, errors.Wrap(err, "could not read patches")
	}

	var patches []Patch

	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			continue
		}

		full := filepath.Join(dir, name)

		info, err := h.Stat(full)
		if err != nil {
			return nil, errors.Wrap(err, "could not read patches")
		}

		patch, err := loadPatch(h, full, source, name, info)
		if err != nil {
			return nil, err
		}

		patches = append(patches, patch)
	}

	return patches, nil
}

func loadPatch(h patchFiles, full, source, name string, info host.FileInfo) (Patch, error) {
	switch {
	case !info.Mode.IsRegular():
		return Patch{}, errors.New("%s is not a patch: a patch is a .patch file in the directory named after its source", full)
	case !strings.HasSuffix(name, patchSuffix):
		return Patch{}, errors.New("%s is not a .patch file: every file among the patches is applied, so move it away or rename it", full)
	case info.Size > patchMaxSize:
		return Patch{}, errors.New("patch %s is larger than %d MiB", full, patchMaxSize>>20)
	}

	content, err := h.ReadFile(full)
	if err != nil {
		return Patch{}, errors.Wrap(err, "could not read patch")
	}

	return Patch{Source: source, Name: name, Content: string(content)}, nil
}

// applyPatches applies the recipe's patches and then the user's to the
// unpacked sources, and stops at the first that fails. It runs as root on
// the machine, before the builder: a patch that no longer applies then
// fails in seconds, with nothing installed and nothing compiled.
func (r *run) applyPatches(ctx context.Context) error {
	sets := []struct {
		dir     string
		user    bool
		patches []Patch
	}{
		{"recipe", false, r.spec.RecipePatches},
		{"user", true, r.spec.Patches},
	}

	for _, set := range sets {
		for _, patch := range set.patches {
			// Beside the tree and not in it, where the script could not
			// tell a patch from a source.
			file := filepath.Join(r.b.workDir, patchesDir, set.dir, patch.Source, patch.Name)

			if err := r.b.host.MkdirAll(filepath.Dir(file), dirMode); err != nil {
				return errors.Wrap(err, "could not write patch")
			}

			if err := r.b.host.WriteFile(file, []byte(patch.Content), fileMode); err != nil {
				return errors.Wrap(err, "could not write patch")
			}

			if err := r.applyPatch(ctx, patch, file, set.user); err != nil {
				return err
			}
		}
	}

	return nil
}

func (r *run) applyPatch(ctx context.Context, patch Patch, file string, user bool) error {
	name := patch.Name
	if !user {
		name = patch.path()
	}

	args := append(slices.Clone(patchArgs), "--directory="+r.sourceDir(patch.Source), "--input="+file)

	// patch's own words are what the error reads.
	res, err := r.b.host.Run(ctx, host.Command{Name: patchProgram, Args: args, Env: []string{"LC_ALL=C"}})

	output := strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
	r.note("patch %s of source %s:\n%s", name, patch.Source, output)

	if err == nil {
		return nil
	}

	// A patch that ctx ended half way has failed no hunk.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return errors.Wrap(ctxErr, "could not apply patch %s to source %s", name, patch.Source)
	}

	if _, ok := errors.AsType[*host.ExitError](err); !ok {
		return errors.Wrap(err, "could not apply patch %s to source %s", name, patch.Source)
	}

	return &PatchError{Patch: name, Source: patch.Source, User: user, Hunks: failedHunks(output)}
}

// failedHunks picks from patch's output what it said of the hunks that
// failed, such as "Hunk #1 FAILED at 133." and "1 out of 1 hunk FAILED".
// A patch that failed another way, such as one whose file is not in the
// source, gets the last lines patch printed.
func failedHunks(output string) []string {
	var lines, hunks []string

	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimRight(strings.TrimSpace(line), ".")
		if line == "" {
			continue
		}

		lines = append(lines, line)

		if strings.Contains(line, "FAILED") {
			// What follows says where patch saved the hunks, in a tree
			// that goes with the build.
			line, _, _ = strings.Cut(line, " -- saving rejects")
			hunks = append(hunks, line)
		}
	}

	if len(hunks) > 0 {
		return hunks
	}

	if len(lines) > patchMaxLines {
		lines = lines[len(lines)-patchMaxLines:]
	}

	if len(lines) == 0 {
		return []string{"patch said nothing"}
	}

	return lines
}
