package build

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"
)

// What a sweep removes, by kind.
const (
	// KindWork is what a build that was killed left of its work directory.
	KindWork = "build"
	// KindLog is the log of a build.
	KindLog = "log"
)

const (
	logSuffix = ".log"

	notOurs = "brrito did not make it"
)

// Sweep removes what builds left behind: the work directory of a build that
// was killed, and the log of every build but those kept reports, by the app
// and the name of the build's directory in the store. A log stays as long
// as its build does, and the log of a build that failed has none. With
// dryRun it removes nothing and returns what it would.
//
// The unit or the container of a killed build may still compile into the
// work directory, so both are ended first, as a build does before it starts.
// The list of packages such a build left to hand back to apt stays: the
// next build acts on it.
//
// An entry builds give no name to is left and listed. It returns what it
// got done beside an error. The caller holds the apply lock, so no build
// runs meanwhile.
func (b *Builder) Sweep(ctx context.Context, kept func(app, id string) bool, dryRun bool) (store.Sweep, error) {
	w := store.NewSweeper(b.host, dryRun)

	err := b.sweepWork(ctx, w, dryRun)
	if err == nil {
		err = b.sweepLogs(ctx, w, kept)
	}

	return w.Sweep, err
}

func (b *Builder) sweepWork(ctx context.Context, w *store.Sweeper, dryRun bool) error {
	names, err := w.Entries(b.workDir)
	if err != nil {
		return err //nolint:wrapcheck // The sweeper names the entry and says what failed.
	}

	ended := dryRun

	for _, name := range names {
		entry := filepath.Join(b.workDir, name)

		switch name {
		case treeDir, patchesDir:
		case packagesFile:
			continue
		default:
			w.Leave(entry, notOurs)

			continue
		}

		if !ended {
			if err := b.end(ctx); err != nil {
				return err
			}

			ended = true
		}

		if err := w.Remove(KindWork, entry); err != nil {
			return err //nolint:wrapcheck // As above.
		}
	}

	return nil
}

// end stops what a killed brrito left running of a build.
func (b *Builder) end(ctx context.Context) error {
	if err := b.host.EndIsolated(ctx, unitName); err != nil {
		return errors.Wrap(err, "could not stop a build that was left running")
	}

	// A machine without Podman has no container to remove.
	if err := b.host.EndContainer(ctx, containerName); err != nil && !errors.Is(err, host.ErrNoPodman) {
		return errors.Wrap(err, "could not stop a build that was left running")
	}

	return nil
}

func (b *Builder) sweepLogs(ctx context.Context, w *store.Sweeper, kept func(app, id string) bool) error {
	apps, err := w.Entries(b.logDir)
	if err != nil {
		return err //nolint:wrapcheck // As above.
	}

	for _, app := range apps {
		dir := filepath.Join(b.logDir, app)

		mode, err := w.Info(dir)
		if err != nil {
			return err //nolint:wrapcheck // As above.
		}

		if !mode.IsDir() || !store.IsApp(app) {
			w.Leave(dir, notOurs)

			continue
		}

		if err := b.sweepAppLogs(ctx, w, app, kept); err != nil {
			return err
		}
	}

	return nil
}

func (b *Builder) sweepAppLogs(ctx context.Context, w *store.Sweeper, app string, kept func(app, id string) bool) error {
	dir := filepath.Join(b.logDir, app)

	names, err := w.Entries(dir)
	if err != nil {
		return err //nolint:wrapcheck // As above.
	}

	removed := false

	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return errors.Wrap(err, "could not sweep build logs")
		}

		entry := filepath.Join(dir, name)

		mode, err := w.Info(entry)
		if err != nil {
			return err //nolint:wrapcheck // As above.
		}

		id, isLog := strings.CutSuffix(name, logSuffix)

		if !isLog || !mode.IsRegular() || !store.IsID(id) {
			w.Leave(entry, notOurs)

			continue
		}

		if kept(app, id) {
			continue
		}

		if err := w.Remove(KindLog, entry); err != nil {
			return err //nolint:wrapcheck // As above.
		}

		removed = true
	}

	if !removed {
		return nil
	}

	return w.Prune(dir) //nolint:wrapcheck // As above.
}
