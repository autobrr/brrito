package engine

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/build"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/images"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testLedger = testStateDir + "/images.json"
	testCache  = testStateDir + "/cache"
)

// withLedger gives the engine the record of the images brrito pulled.
func withLedger(e *Engine, f *host.Fake) *images.Ledger {
	ledger := images.NewLedger(f, testLedger)
	e.SetImages(ledger)

	return ledger
}

// onLedger returns the images on the ledger.
func onLedger(t *testing.T, ledger *images.Ledger) []string {
	t.Helper()

	record, err := ledger.Read()
	require.NoError(t, err)

	return record.Images
}

// removedIDs lists what a gc removed, as kind and path or image.
func removedIDs(report *GC) []string {
	out := make([]string, 0, len(report.Removed))
	for _, item := range report.Removed {
		out = append(out, item.Kind+" "+item.ID)
	}

	return out
}

// upgraded returns a machine whose demo app went from its first version to
// its second, which left the first in the store.
func upgraded(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	healthy(f)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
	require.NoError(t, err)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)

	return e, f, repo
}

// A gc removes the artifact an upgrade left, what a killed brrito left of a
// download and an unpack, and leaves what an instance runs and what brrito
// never made.
func TestGC(t *testing.T) {
	e, f, _ := upgraded(t)

	var (
		staging  = testStoreDir + "/demo/3.0.0-aaaaaaaaaaaa.partial"
		download = testCache + "/downloads/" + testSHA256
		partial  = testCache + "/downloads/" + strings.Repeat("b", 64) + ".partial"
		source   = testCache + "/sources/" + strings.Repeat("c", 64)

		notes    = testStoreDir + "/demo/notes.txt"
		theirs   = testStoreDir + "/Their Files"
		linked   = testStoreDir + "/demo/9.9.9-dddddddddddd"
		stranger = testCache + "/downloads/README"
	)

	require.NoError(t, f.MkdirAll(staging+"/files", 0o755))
	require.NoError(t, f.WriteFile(staging+"/files/demo", []byte("half"), 0o755))

	for name, size := range map[string]int{download: 100, partial: 20, source: 3000, notes: 1, stranger: 1} {
		require.NoError(t, f.MkdirAll(filepath.Dir(name), 0o755))
		require.NoError(t, f.WriteFile(name, make([]byte, size), 0o600))
	}

	require.NoError(t, f.MkdirAll(theirs, 0o755))
	// A file where an instance's directory would be names nothing.
	require.NoError(t, f.WriteFile(testStateDir+"/instances/ze0s/notes", []byte("mine"), 0o600))
	// A link with an artifact's name is none, and what it leads to is
	// someone's.
	require.NoError(t, f.Symlink(testHome, linked))

	roots := []string{testHome, testUnitDir, testStateDir, testStoreDir}
	before := picture(t, f, roots...)

	want := []string{
		"staging " + staging,
		"artifact " + storeDir("1.0.0"),
		"download " + download,
		"download " + partial,
		"source " + source,
	}

	wantLeft := []GCLeft{
		{ID: theirs, Reason: "brrito did not make it"},
		{ID: linked, Reason: "brrito did not make it"},
		{ID: notes, Reason: "brrito did not make it"},
		{ID: stranger, Reason: "brrito did not make it"},
	}

	// A dry run says what would go and touches nothing.
	report, err := e.GC(t.Context(), true)
	require.NoError(t, err)
	assert.True(t, report.DryRun)
	assert.ElementsMatch(t, want, removedIDs(report))
	assert.ElementsMatch(t, wantLeft, report.Left)
	assert.Empty(t, report.Kept)
	// The first version's one program, the half, and the three files.
	assert.Equal(t, int64(len("#!/bin/sh\n")+4+100+20+3000), report.Freed)
	assert.Equal(t, before, picture(t, f, roots...))

	reclaimable, err := e.Reclaimable(t.Context())
	require.NoError(t, err)
	assert.Equal(t, report.Freed, reclaimable)

	report, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.False(t, report.DryRun)
	assert.ElementsMatch(t, want, removedIDs(report))
	assert.ElementsMatch(t, wantLeft, report.Left)

	for _, gone := range []string{storeDir("1.0.0"), staging, download, partial, source} {
		_, err := f.Lstat(gone)
		require.ErrorIs(t, err, fs.ErrNotExist, gone)
	}

	for _, stays := range []string{storeDir("2.0.0") + "/bin/demo", notes, theirs, linked, stranger, testHome} {
		_, err := f.Lstat(stays)
		require.NoError(t, err, stays)
	}

	// The app runs on, and nothing of it needs a repair.
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

	plan, err := e.Doctor(t.Context(), demoKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))

	// A second gc finds nothing.
	report, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Zero(t, report.Freed)
}

// The last artifact of an app takes the app's directory with it, and a
// machine with no store at all is no error.
func TestGC_EmptiesTheStore(t *testing.T) {
	e, f, _ := newEngine(t)
	healthy(f)

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)

	_, err = e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	report, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"artifact " + storeDir("2.0.0")}, removedIDs(report))
	assert.Empty(t, picture(t, f, testStoreDir+"/demo"))
}

// The undo of an apply that was cut off goes back to the old artifact, so a
// gc keeps what the journal names and says whose it is.
func TestGC_KeepsWhatAJournalNames(t *testing.T) {
	e, f, _ := dataEngine(t)

	roots := []string{testHome, testUnitDir, testStateDir}
	before := picture(t, f, roots...)

	e.host = &dyingLink{Fake: f, path: demoLink}

	assert.PanicsWithValue(t, "killed", func() {
		_, _ = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	})

	e, _, _ = withEngine(t, f)
	e.recipes = demoCatalog(t, dataRecipe)

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Equal(t, []GCKept{{Kind: "artifact", ID: storeDir("1.0.0"), Instances: []state.Key{demoKey}}}, report.Kept)

	for _, stays := range []string{storeDir("1.0.0"), storeDir("2.0.0")} {
		_, err := f.Stat(stays + "/bin/demo")
		require.NoError(t, err, stays)
	}

	// The next apply fails and goes back to the first version, which is
	// still there to run.
	unhealthy(e, f)

	_, err = e.Repair(t.Context(), demoKey)
	require.Error(t, err)
	assert.Equal(t, before, picture(t, f, roots...))

	_, err = f.Stat(demoLink + "/bin/demo")
	require.NoError(t, err)

	// With the journal gone, the second version is nobody's.
	report, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"artifact " + storeDir("2.0.0")}, removedIDs(report))
	assert.Empty(t, report.Kept)
}

// An apply starts its journal before it records a new instance, so a kill
// in between leaves a journal that no listed instance has.
func TestGC_JournalWithoutState(t *testing.T) {
	e, f, _ := upgraded(t)

	orphan := testStateDir + "/instances/ze0s/ghost/journal.json"
	journal := `{"schema":1,"before":null,"steps":[{"kind":"artifact","id":"` + testStateDir + `/instances/ze0s/ghost/current","attrs":{"app":"demo","version":"1.0.0","dir":"` + storeDir("1.0.0") + `"},"snapshot":{"exists":false}}]}`

	require.NoError(t, f.MkdirAll(filepath.Dir(orphan), 0o755))
	require.NoError(t, f.WriteFile(orphan, []byte(journal), 0o600))

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Equal(t, []GCKept{{Kind: "artifact", ID: storeDir("1.0.0"), Instances: []state.Key{{Owner: "ze0s", Name: "ghost"}}}}, report.Kept)
}

// The unit runs through the link, so what the link points at stays even
// when state names another directory.
func TestGC_KeepsWhatTheLinkPointsAt(t *testing.T) {
	e, f, _ := upgraded(t)

	require.NoError(t, f.Remove(demoLink))
	require.NoError(t, f.Symlink(storeDir("1.0.0"), demoLink))

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Empty(t, report.Kept)
}

// A gc that cannot read what an instance uses removes nothing at all.
func TestGC_Refuses(t *testing.T) {
	tests := []struct {
		name    string
		spoil   func(t *testing.T, f *host.Fake)
		wantErr string
	}{
		{
			name: "state_does_not_parse",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()
				require.NoError(t, f.WriteFile(demoDir+"/state.json", []byte("{"), 0o600))
			},
			wantErr: "could not tell what instance ze0s/demo uses, and so what is safe to remove: could not parse state of instance: ze0s/demo",
		},
		{
			name: "state_of_a_newer_brrito",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()
				require.NoError(t, f.WriteFile(demoDir+"/state.json", []byte(`{"schema":99}`), 0o600))
			},
			wantErr: "schema 99 is newer than this brrito",
		},
		{
			name: "journal_does_not_parse",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()
				require.NoError(t, f.WriteFile(demoJournal, []byte("{"), 0o600))
			},
			wantErr: "could not tell what instance ze0s/demo uses, and so what is safe to remove: could not read journal: " + demoJournal,
		},
		{
			name: "journal_of_a_newer_brrito",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()
				require.NoError(t, f.WriteFile(demoJournal, []byte(`{"schema":2,"steps":[]}`), 0o600))
			},
			wantErr: "it has schema 2, and this brrito reads 1",
		},
		{
			name: "artifact_does_not_parse",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()
				require.NoError(t, f.WriteFile(demoJournal, []byte(`{"schema":1,"steps":[{"kind":"artifact","id":"x","attrs":{"dir":7}}]}`), 0o600))
			},
			wantErr: "could not read artifact from state: x",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := upgraded(t)
			tt.spoil(t, f)

			before := picture(t, f, testStoreDir)

			for _, dryRun := range []bool{true, false} {
				report, err := e.GC(t.Context(), dryRun)
				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, report)
			}

			assert.Equal(t, before, picture(t, f, testStoreDir))
		})
	}
}

// One apply or gc runs at a time, and a gc does not wait for the other.
func TestGC_Locked(t *testing.T) {
	e, f, repo := upgraded(t)

	unlock, err := repo.Lock()
	require.NoError(t, err)

	before := picture(t, f, testStoreDir)

	_, err = e.GC(t.Context(), false)
	require.ErrorIs(t, err, host.ErrLocked)
	require.ErrorContains(t, err, "could not start gc")

	_, err = e.GC(t.Context(), true)
	require.ErrorIs(t, err, host.ErrLocked)
	assert.Equal(t, before, picture(t, f, testStoreDir))

	require.NoError(t, unlock())

	_, err = e.GC(t.Context(), false)
	require.NoError(t, err)
}

// A gc that ctx ended stops, and says what it removed until then.
func TestGC_Canceled(t *testing.T) {
	e, f, _ := upgraded(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	before := picture(t, f, testStoreDir)

	report, err := e.GC(ctx, false)
	require.ErrorIs(t, err, context.Canceled)
	require.NotNil(t, report)
	assert.Empty(t, report.Removed)
	assert.Equal(t, before, picture(t, f, testStoreDir))
}

// boxLedger is boxInstalled with the record of what brrito pulled.
func boxLedger(t *testing.T, version string) (*Engine, *host.Fake, *images.Ledger) {
	t.Helper()

	e, f, _ := boxEngine(t)
	ledger := withLedger(e, f)

	req := boxRequest
	req.Version = version

	_, err := e.Install(t.Context(), req)
	require.NoError(t, err)

	return e, f, ledger
}

// brrito records each image it pulls, and a gc removes the ones no instance
// runs, and never one it did not pull.
func TestGC_Images(t *testing.T) {
	const theirs = "registry.example.com/their/image@sha256:" + testSHA256

	e, f, ledger := boxLedger(t, "2.0.0")
	f.PutImage(theirs)

	assert.Equal(t, []string{boxPinned2}, onLedger(t, ledger))

	// The image an instance runs stays.
	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Empty(t, report.Left)

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, []string{boxPinned2, boxPinned3}, onLedger(t, ledger))

	f.SetImageSize(boxPinned2, 5_000_000)

	report, err = e.GC(t.Context(), true)
	require.NoError(t, err)
	assert.Equal(t, []GCItem{{Kind: "image", ID: boxPinned2, Bytes: 5_000_000}}, report.Removed)
	assert.Equal(t, int64(5_000_000), report.Freed)
	assert.Equal(t, []string{boxPinned2, boxPinned3}, onLedger(t, ledger))
	assert.Empty(t, f.Removals())

	report, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Equal(t, []GCItem{{Kind: "image", ID: boxPinned2, Bytes: 5_000_000}}, report.Removed)
	assert.Equal(t, []string{boxPinned2}, f.Removals())
	assert.Equal(t, []string{boxPinned3}, onLedger(t, ledger))
	assert.Equal(t, []string{boxPinned3, theirs}, f.Images())
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

	// A remove leaves the image, as it leaves an artifact, and the next gc
	// takes it.
	require.NoError(t, e.Remove(t.Context(), demoKey, false))
	assert.Equal(t, []string{boxPinned3}, onLedger(t, ledger))

	report, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"image " + boxPinned3}, removedIDs(report))
	assert.Empty(t, onLedger(t, ledger))
	assert.Equal(t, []string{theirs}, f.Images())
}

// An image that was in the storage before brrito wanted it is someone
// else's, and stays so after the instance that ran it is gone.
func TestGC_Images_ThereBefore(t *testing.T) {
	e, f, _ := boxEngine(t)
	ledger := withLedger(e, f)

	f.PutImage(boxImage3)

	_, err := e.Install(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.Empty(t, f.Pulls())
	assert.Empty(t, onLedger(t, ledger))

	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Equal(t, []string{boxPinned3}, f.Images())
}

// What Podman keeps, a gc leaves and lists: an image a container was made
// of, and one that has another name.
func TestGC_Images_Left(t *testing.T) {
	tests := []struct {
		name string
		// arrange changes the machine once the instance left the image.
		arrange    func(f *host.Fake)
		wantLeft   []GCLeft
		wantLedger []string
		wantImages []string
	}{
		{
			name:       "a_container_uses_it",
			arrange:    func(f *host.Fake) { f.HoldImage(boxImage2) },
			wantLeft:   []GCLeft{{Kind: "image", ID: boxPinned2, Reason: "a container uses it"}},
			wantLedger: []string{boxPinned2, boxPinned3},
			wantImages: []string{boxPinned2, boxPinned3},
		},
		{
			// brrito pulls by digest, so a tag is someone else's. The image
			// is brrito's to remove again once they take it off.
			name:       "it_is_tagged",
			arrange:    func(f *host.Fake) { f.TagImage(boxImage2) },
			wantLeft:   []GCLeft{{Kind: "image", ID: boxPinned2, Reason: "it is tagged localhost/tagged:latest, and brrito tags no image"}},
			wantLedger: []string{boxPinned2, boxPinned3},
			wantImages: []string{boxPinned2, boxPinned3},
		},
		{
			name:       "someone_removed_it",
			arrange:    func(f *host.Fake) { f.DropImage(boxImage2) },
			wantLedger: []string{boxPinned3},
			wantImages: []string{boxPinned3},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, ledger := boxLedger(t, "2.0.0")

			_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
			require.NoError(t, err)

			tt.arrange(f)

			// A dry run, and with it a status, counts none of them.
			dry, err := e.GC(t.Context(), true)
			require.NoError(t, err)
			assert.Empty(t, dry.Removed)
			assert.Equal(t, tt.wantLeft, dry.Left)

			reclaimable, err := e.Reclaimable(t.Context())
			require.NoError(t, err)
			assert.Zero(t, reclaimable)

			report, err := e.GC(t.Context(), false)
			require.NoError(t, err)
			assert.Empty(t, report.Removed)
			assert.Equal(t, tt.wantLeft, report.Left)
			assert.Equal(t, tt.wantLedger, onLedger(t, ledger))
			assert.Equal(t, tt.wantImages, f.Images())
		})
	}
}

// unseeing is a machine that sees no tag on an image and no container of
// it, as one does that gets either between the check and the remove.
type unseeing struct {
	*host.Fake
}

func (h *unseeing) ImageTags(context.Context, string) ([]string, error) { return nil, nil }

func (h *unseeing) ImageInUse(context.Context, string) (bool, error) { return false, nil }

// Podman has the last word: it removes nothing by force, and an image with
// another name loses only the name brrito pulled it by.
func TestGC_Images_LeftByPodman(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(f *host.Fake)
		wantReason string
		wantLedger []string
		wantImages []string
	}{
		{
			name:       "a_container_uses_it",
			arrange:    func(f *host.Fake) { f.HoldImage(boxImage2) },
			wantReason: "a container uses it",
			wantLedger: []string{boxPinned2, boxPinned3},
			wantImages: []string{boxPinned2, boxPinned3},
		},
		{
			name:       "it_has_another_name",
			arrange:    func(f *host.Fake) { f.TagImage(boxImage2) },
			wantReason: "it has another name, which keeps it",
			wantLedger: []string{boxPinned3},
			wantImages: []string{boxPinned3},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, ledger := boxLedger(t, "2.0.0")

			_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
			require.NoError(t, err)

			tt.arrange(f)
			e.host = &unseeing{Fake: f}

			report, err := e.GC(t.Context(), false)
			require.NoError(t, err)
			assert.Empty(t, report.Removed)
			assert.Equal(t, []GCLeft{{Kind: "image", ID: boxPinned2, Reason: tt.wantReason}}, report.Left)
			assert.Equal(t, tt.wantLedger, onLedger(t, ledger))
			assert.Equal(t, tt.wantImages, f.Images())
		})
	}
}

// An image the admin pulled and tagged is theirs, also when a ledger that
// was lost is seeded again with it, as the image of an instance.
func TestGC_Images_SeededWithTheirs(t *testing.T) {
	e, f, _ := boxEngine(t)
	ledger := withLedger(e, f)

	f.PutImage(boxImage3)
	f.TagImage(boxImage3)

	_, err := e.Install(t.Context(), boxRequest)
	require.NoError(t, err)
	assert.Empty(t, f.Pulls())
	assert.Empty(t, onLedger(t, ledger))

	require.NoError(t, f.Remove(testLedger))
	require.NoError(t, e.Remove(t.Context(), demoKey, false))
	assert.Equal(t, []string{boxPinned3}, onLedger(t, ledger))

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Empty(t, f.Removals())
	assert.Equal(t, []string{boxPinned3}, f.Images())
}

// A ledger that does not read stops a gc and a pull, and no other change
// to an app.
func TestGC_Images_UnreadableLedger(t *testing.T) {
	e, f, _ := upgraded(t)
	withLedger(e, f)

	require.NoError(t, f.WriteFile(testLedger, nil, 0o644))

	_, err := e.GC(t.Context(), false)
	require.ErrorContains(t, err, "could not parse image ledger")

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s"})
	require.NoError(t, err)

	_, err = e.Repair(t.Context(), demoKey)
	require.NoError(t, err)

	require.NoError(t, e.Remove(t.Context(), demoKey, false))
}

// A ledger is seeded once, so not while the state of an instance does not
// read: its image would stay off the record for good.
func TestGC_Images_SeedWaitsForState(t *testing.T) {
	e, f, _ := boxInstalled(t, "2.0.0")
	recipes := e.recipes
	e, _, _ = withEngine(t, f)
	e.recipes = recipes
	ledger := withLedger(e, f)

	path := testStateDir + "/instances/ze0s/demo/state.json"

	good, err := f.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, f.WriteFile(path, []byte("{"), 0o600))

	_, err = e.GC(t.Context(), false)
	require.Error(t, err)

	_, err = f.Stat(testLedger)
	require.ErrorIs(t, err, fs.ErrNotExist)

	require.NoError(t, f.WriteFile(path, good, 0o600))
	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"image " + boxPinned2}, removedIDs(report))
	assert.Empty(t, onLedger(t, ledger))
}

// The container of a running instance holds its image whatever state says,
// since a gc never forces a remove.
func TestGC_Images_RunningContainer(t *testing.T) {
	e, f, ledger := boxLedger(t, "2.0.0")

	// State loses the image, as nothing brrito does would make it.
	instance, err := e.state.FindByKey(demoKey)
	require.NoError(t, err)

	for n, r := range instance.Resources {
		if r.Kind == "image" {
			instance.Resources = append(instance.Resources[:n], instance.Resources[n+1:]...)

			break
		}
	}

	require.NoError(t, e.state.Store(instance))

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Equal(t, []GCLeft{{Kind: "image", ID: boxPinned2, Reason: "a container uses it"}}, report.Left)
	assert.Equal(t, []string{boxPinned2}, onLedger(t, ledger))
	assert.Equal(t, []string{boxPinned2}, f.Images())
}

// A machine that lost Podman keeps its record: the storage may still hold
// the images, and nothing can ask.
func TestGC_Images_NoPodman(t *testing.T) {
	e, f, ledger := boxLedger(t, "2.0.0")

	require.NoError(t, e.Remove(t.Context(), demoKey, false))
	require.NoError(t, e.Remove(t.Context(), podKey, false))
	f.RemovePackage("podman")

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Equal(t, []GCLeft{{Kind: "image", ID: boxPinned2, Reason: "podman is not installed, so nothing can remove it"}}, report.Left)
	assert.Equal(t, []string{boxPinned2}, onLedger(t, ledger))
}

// An upgrade that was killed runs the old image again once it is undone, so
// a gc keeps the image a journal names.
func TestGC_Images_KeepsWhatAJournalNames(t *testing.T) {
	e, f, _ := boxDataEngine(t)
	recipes := e.recipes
	ledger := withLedger(e, f)

	// The engine had no ledger when it pulled the first image.
	require.NoError(t, ledger.Add(boxImage2))

	e.host = &dyingUnit{Fake: f, path: boxUnitPath}

	assert.PanicsWithValue(t, "killed", func() {
		_, _ = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	})

	e, _, _ = withEngine(t, f)
	e.recipes = recipes
	withLedger(e, f)

	assert.Equal(t, []string{boxPinned2, boxPinned3}, onLedger(t, ledger))

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Equal(t, []string{boxPinned2, boxPinned3}, f.Images())
	assert.Equal(t, []string{boxPinned2, boxPinned3}, onLedger(t, ledger))

	// State holds both until the apply ends, so neither is worth a line.
	assert.Empty(t, report.Kept)
}

// An image only a journal names stays too, and the gc says whose it is.
func TestGC_Images_OnlyAJournalNames(t *testing.T) {
	e, f, ledger := boxLedger(t, "2.0.0")

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)

	// The undo of this apply would put the old image's unit back.
	journal := `{"schema":1,"before":{"schema":1,"owner":"ze0s","name":"demo","recipe":"demo","resources":[{"kind":"image","id":"` + boxPinned2 + `","attrs":{"image":"` + boxRepository + `:2.0.0","version":"2.0.0"}}]},"steps":[]}`
	require.NoError(t, f.WriteFile(demoJournal, []byte(journal), 0o600))

	report, err := e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)
	assert.Equal(t, []GCKept{{Kind: "image", ID: boxPinned2, Instances: []state.Key{demoKey}}}, report.Kept)
	assert.Equal(t, []string{boxPinned2, boxPinned3}, f.Images())
	assert.Equal(t, []string{boxPinned2, boxPinned3}, onLedger(t, ledger))
}

// A pull that fails leaves no image, and no record that would make brrito's
// an image someone else pulls later.
func TestGC_Images_FailedPull(t *testing.T) {
	e, f, _ := boxEngine(t)
	ledger := withLedger(e, f)

	f.FailPulls(errors.New("registry is down"))

	_, err := e.Install(t.Context(), boxRequest)
	require.ErrorContains(t, err, "registry is down")
	assert.Empty(t, onLedger(t, ledger))
}

// The images instances run when brrito first keeps a record go on it, once.
// They were pulled before there was one, and what an instance leaves after
// that is then a gc's to take.
func TestGC_Images_Seed(t *testing.T) {
	// The engine keeps no record, as a brrito from before the ledger.
	e, f, _ := boxInstalled(t, "2.0.0")
	recipes := e.recipes

	_, err := f.Stat(testLedger)
	require.ErrorIs(t, err, fs.ErrNotExist)

	e, _, _ = withEngine(t, f)
	e.recipes = recipes
	ledger := withLedger(e, f)

	// A dry run writes nothing.
	report, err := e.GC(t.Context(), true)
	require.NoError(t, err)
	assert.Empty(t, report.Removed)

	_, err = f.Stat(testLedger)
	require.ErrorIs(t, err, fs.ErrNotExist)

	// The upgrade moves the instance off the image, and seeds first.
	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, []string{boxPinned2, boxPinned3}, onLedger(t, ledger))

	report, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"image " + boxPinned2}, removedIDs(report))

	// A seeded ledger takes no other seed: an image that was there before
	// brrito wanted it stays someone else's.
	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	_, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, f.Images())

	f.PutImage(boxImage2)

	req := boxRequest
	req.Version = "2.0.0"

	_, err = e.Install(t.Context(), req)
	require.NoError(t, err)
	require.NoError(t, e.Remove(t.Context(), demoKey, false))

	_, err = e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.Equal(t, []string{boxPinned2}, f.Images())
}

// A remove and a gc seed too, each before it takes anything.
func TestGC_Images_SeededByRemoveAndGC(t *testing.T) {
	for _, first := range []string{"remove", "gc"} {
		t.Run(first, func(t *testing.T) {
			e, f, _ := boxInstalled(t, "2.0.0")
			recipes := e.recipes

			e, _, _ = withEngine(t, f)
			e.recipes = recipes
			ledger := withLedger(e, f)

			if first == "gc" {
				_, err := e.GC(t.Context(), false)
				require.NoError(t, err)
				assert.Equal(t, []string{boxPinned2}, onLedger(t, ledger))
				assert.Equal(t, []string{boxPinned2}, f.Images())
			}

			require.NoError(t, e.Remove(t.Context(), demoKey, false))
			assert.Equal(t, []string{boxPinned2}, onLedger(t, ledger))

			report, err := e.GC(t.Context(), false)
			require.NoError(t, err)
			assert.Equal(t, []string{"image " + boxPinned2}, removedIDs(report))
		})
	}
}

// ledgerForge is a forge whose builder records the builder image it pulls.
func ledgerForge(t *testing.T) (*forge, *images.Ledger) {
	t.Helper()

	m := newForge(t, debian13)
	ledger := withLedger(m.e, m.f)

	b := build.NewBuilder(m.f, store.NewStore(m.f, m, testStoreDir, testCache), testCache+"/build", testStateDir+"/builds")
	b.SetImages(images.NewPuller(m.f, ledger))
	m.e.SetBuilder(b, testPatchesDir)

	return m, ledger
}

// A gc takes the build an upgrade left with its log, the sources, and the
// log of a build that failed. It keeps the build an instance runs, its log
// and the builder image the next build of it runs in.
func TestGC_Builds(t *testing.T) {
	m, ledger := ledgerForge(t)

	_, err := m.e.Install(t.Context(), Request{Recipe: "podman"})
	require.NoError(t, err)

	req := forgeRequest
	req.Version = "1.0.0"

	_, err = m.e.Install(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{forgeImage}, onLedger(t, ledger))

	old := m.built(t, forgeKey)

	_, err = m.e.Install(t.Context(), Request{Recipe: "forge", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)

	running := m.built(t, forgeKey)
	require.NotEqual(t, old.Dir, running.Dir)

	logOf := func(dir string) string {
		return testStateDir + "/builds/forge/" + filepath.Base(dir) + ".log"
	}

	// A build of another instance failed on a patch, which left its log.
	m.writePatch(t, testPatchesDir+"/other/010-mine.patch", "stale since 1.1.0\n"+forgeDiff)

	other := forgeRequest
	other.Name = "other"

	_, err = m.e.Install(t.Context(), other)
	require.Error(t, err)

	logs, err := m.f.ReadDir(testStateDir + "/builds/forge")
	require.NoError(t, err)
	require.Len(t, logs, 3)

	sources, err := m.f.ReadDir(testCache + "/sources")
	require.NoError(t, err)
	require.NotEmpty(t, sources)

	// And something in the logs that is no log of a build.
	notes := testStateDir + "/builds/forge/notes.txt"
	require.NoError(t, m.f.WriteFile(notes, []byte("mine"), 0o644))

	report, err := m.e.GC(t.Context(), false)
	require.NoError(t, err)

	removed := removedIDs(report)
	assert.Contains(t, removed, "artifact "+old.Dir)
	assert.Contains(t, removed, "log "+logOf(old.Dir))
	assert.NotContains(t, removed, "log "+logOf(running.Dir))

	for _, name := range sources {
		assert.Contains(t, removed, "source "+testCache+"/sources/"+name)
	}

	// The two builds' logs and the sources, and the old build.
	assert.Len(t, removed, 3+len(sources))
	assert.Equal(t, []GCLeft{{ID: notes, Reason: "brrito did not make it"}}, report.Left)

	logs, err = m.f.ReadDir(testStateDir + "/builds/forge")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{filepath.Base(logOf(running.Dir)), "notes.txt"}, logs)

	// The builder image stays while an instance was built in it.
	assert.Equal(t, []string{forgeImage}, onLedger(t, ledger))
	assert.Equal(t, []string{forgeImage}, m.f.Images())
	assert.Equal(t, "forge 1.1.0 container\n", m.program(t, forgeLink))

	plan, err := m.e.Doctor(t.Context(), forgeKey)
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))

	// Once the instance is gone, so are its build, its log and the image.
	require.NoError(t, m.e.Remove(t.Context(), forgeKey, false))

	report, err = m.e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"artifact " + running.Dir, "log " + logOf(running.Dir), "image " + forgeImage}, removedIDs(report))
	assert.Empty(t, m.f.Images())
}

// A build that was killed left its work directory, and may have left its
// unit or its container running. A gc ends both before it removes the tree
// they compile into, and leaves the list of packages the next build hands
// back to apt.
func TestGC_Builds_WorkDirectory(t *testing.T) {
	m, _ := ledgerForge(t)

	var (
		work     = testCache + "/build"
		packages = work + "/packages"
		stranger = work + "/core.1234"
	)

	require.NoError(t, m.f.MkdirAll(forgeTree+"/src/forge", 0o755))
	require.NoError(t, m.f.WriteFile(forgeTree+"/src/forge/main.c", make([]byte, 500), 0o644))
	require.NoError(t, m.f.MkdirAll(work+"/patches", 0o755))
	require.NoError(t, m.f.WriteFile(packages, []byte("installed\nbuild-essential\n"), 0o644))
	require.NoError(t, m.f.WriteFile(stranger, []byte("x"), 0o644))

	report, err := m.e.GC(t.Context(), true)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"build " + forgeTree, "build " + work + "/patches"}, removedIDs(report))
	assert.Equal(t, int64(500), report.Freed)
	assert.Empty(t, m.f.Ended())

	_, err = m.f.Stat(forgeTree)
	require.NoError(t, err)

	report, err = m.e.GC(t.Context(), false)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"build " + forgeTree, "build " + work + "/patches"}, removedIDs(report))
	assert.Equal(t, []GCLeft{{ID: stranger, Reason: "brrito did not make it"}}, report.Left)

	// No Podman on this machine, so only the unit could be asked for.
	assert.Equal(t, []string{"brrito-build.service"}, m.f.Ended())

	names, err := m.f.ReadDir(work)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"packages", "core.1234"}, names)

	// The next build still works.
	_, err = m.e.Install(t.Context(), forgeRequest)
	require.NoError(t, err)
	assert.Equal(t, "forge 1.1.0 host\n", m.program(t, forgeLink))
	assert.Equal(t, recipe.BuilderHost, m.built(t, forgeKey).Build.Builder)
}
