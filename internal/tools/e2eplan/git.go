package main

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"io/fs"
	"os/exec"
	"strings"
	"testing/fstest"

	"github.com/autobrr/brrito/pkg/errors"
)

// gitRepo reads the repository the plan is made for with the git command.
type gitRepo struct {
	dir string
}

func (g gitRepo) git(ctx context.Context, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.dir
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, errors.Wrap(err, "git %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
	}

	return stdout.Bytes(), nil
}

// mergeBase returns the commit a pull request's diff starts from.
func (g gitRepo) mergeBase(ctx context.Context, base, head string) (string, error) {
	out, err := g.git(ctx, "merge-base", base, head)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(out)), nil
}

// changed returns the paths that differ between two commits. A rename lists
// both its paths, so a file moved out of a directory still counts there.
func (g gitRepo) changed(ctx context.Context, base, head string) ([]string, error) {
	out, err := g.git(ctx, "diff", "--name-only", "--no-renames", "-z", base, head)
	if err != nil {
		return nil, err
	}

	var paths []string

	for path := range strings.SplitSeq(string(out), "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}

	return paths, nil
}

// tree returns the recipes and the e2e suite at a commit.
func (g gitRepo) tree(ctx context.Context, rev string) (tree, error) {
	if _, err := g.git(ctx, "rev-parse", "--verify", "--quiet", rev+"^{commit}"); err != nil {
		return tree{}, errors.Wrap(err, "could not find commit: %s", rev)
	}

	recipes, err := g.subtree(ctx, rev, "recipes")
	if err != nil {
		return tree{}, err
	}

	suite, err := g.subtree(ctx, rev, "test/e2e")
	if err != nil {
		return tree{}, err
	}

	return tree{recipes: recipes, suite: suite}, nil
}

// subtree returns a directory at a commit, rooted at it. A directory the commit
// does not have is empty.
func (g gitRepo) subtree(ctx context.Context, rev, dir string) (fs.FS, error) {
	files := fstest.MapFS{}

	if _, err := g.git(ctx, "rev-parse", "--verify", "--quiet", rev+":"+dir); err != nil {
		return files, nil //nolint:nilerr // a commit without the directory has none of its files
	}

	out, err := g.git(ctx, "archive", "--format=tar", rev, dir)
	if err != nil {
		return nil, err
	}

	r := tar.NewReader(bytes.NewReader(out))

	for {
		header, err := r.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}

		if err != nil {
			return nil, errors.Wrap(err, "could not read %s at %s", dir, rev)
		}

		name, ok := strings.CutPrefix(header.Name, dir+"/")
		if !ok || name == "" || header.Typeflag != tar.TypeReg {
			continue
		}

		content, err := io.ReadAll(r)
		if err != nil {
			return nil, errors.Wrap(err, "could not read %s at %s", header.Name, rev)
		}

		files[name] = &fstest.MapFile{Data: content, Mode: fs.FileMode(header.Mode) & fs.ModePerm}
	}
}
