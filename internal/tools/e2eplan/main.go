// Command e2eplan turns a diff into the e2e matrix of the ci workflow. It
// lists the paths a pull request changed against its merge base, reads the
// recipes and the e2e suite at both ends, and writes the jobs as JSON for
// the e2e job's fromJSON. It runs with go run, from the plan job:
//
//	go run ./internal/tools/e2eplan -base <sha> -head <sha>
//	go run ./internal/tools/e2eplan -full
//
// It writes matrix and e2e to $GITHUB_OUTPUT when the variable is set, and
// why it chose the jobs to stdout and to $GITHUB_STEP_SUMMARY.
package main

import (
	"context"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/autobrr/brrito/pkg/errors"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "e2eplan:", err)
		os.Exit(1)
	}
}

type options struct {
	repo, base, head string
	full             bool
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	var opts options

	flags := flag.NewFlagSet("e2eplan", flag.ContinueOnError)
	flags.StringVar(&opts.repo, "repo", ".", "the repository")
	flags.StringVar(&opts.base, "base", "", "the commit the pull request merges into. Empty plans the engine matrix with every build")
	flags.StringVar(&opts.head, "head", "HEAD", "the pull request's head")
	flags.BoolVar(&opts.full, "full", false, "plan the whole matrix, as the nightly runs it")

	if err := flags.Parse(args); err != nil {
		return errors.Wrap(err, "could not read the arguments")
	}

	if opts.head == "" {
		return errors.New("-head names no commit")
	}

	in, err := gather(ctx, opts)
	if err != nil {
		return err
	}

	p, err := makePlan(in)
	if err != nil {
		return err
	}

	return write(p, stdout)
}

// gather reads the diff and both ends of it.
func gather(ctx context.Context, opts options) (input, error) {
	g := gitRepo{dir: opts.repo}

	head, err := g.tree(ctx, opts.head)
	if err != nil {
		return input{}, err
	}

	in := input{full: opts.full, head: head}
	if opts.full || opts.base == "" {
		return in, nil
	}

	base, err := g.mergeBase(ctx, opts.base, opts.head)
	if err != nil {
		return input{}, err
	}

	in.changed, err = g.changed(ctx, base, opts.head)
	if err != nil {
		return input{}, err
	}

	in.base, err = g.tree(ctx, base)
	if err != nil {
		return input{}, err
	}

	in.diff = true

	return in, nil
}

// write writes the matrix to $GITHUB_OUTPUT and the summary to stdout and to
// $GITHUB_STEP_SUMMARY.
func write(p *plan, stdout io.Writer) error {
	matrix, err := json.Marshal(map[string][]job{"include": p.jobs})
	if err != nil {
		return errors.Wrap(err, "could not write the matrix")
	}

	summary := p.summary()

	if _, err := fmt.Fprint(stdout, summary); err != nil {
		return errors.Wrap(err, "could not write the summary")
	}

	if err := appendTo(os.Getenv("GITHUB_STEP_SUMMARY"), summary); err != nil {
		return err
	}

	return appendTo(os.Getenv("GITHUB_OUTPUT"), fmt.Sprintf("matrix=%s\ne2e=%t\n", matrix, len(p.jobs) > 0))
}

// appendTo appends to a file GitHub Actions named, and does nothing when it
// named none.
func appendTo(path, content string) error {
	if path == "" {
		return nil
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // the path is GitHub Actions' own
	if err != nil {
		return errors.Wrap(err, "could not open %s", path)
	}

	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()

		return errors.Wrap(err, "could not write %s", path)
	}

	if err := f.Close(); err != nil {
		return errors.Wrap(err, "could not close %s", path)
	}

	return nil
}
