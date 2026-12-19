package engine

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// linesRecipe is an app with several lines of versions in its lock.
const linesRecipe = `
schema      = 1
name        = "lines"
description = "An app with several lines of versions"

[variants.build]
values  = ["new", "old"]
default = "new"

[source]
default = "prebuilt"

[source.prebuilt]
format = "binary"
bins   = ["lines"]
`

// linesLock has two major lines, and an old build that the newest version
// of each minor line lacks.
func linesLock() string {
	build := func(version, variant, sha string) string {
		return "\n[[version.prebuilt]]\narch     = \"amd64\"\nvariants = { build = \"" + variant + "\" }\n" +
			"url      = \"https://example.com/" + version + "_" + variant + "/lines\"\n" +
			"sha256   = \"" + sha + "\"\n"
	}

	sha := func(digit string) string {
		return strings.Repeat(digit, 64)
	}

	return "schema = 1\n" +
		"\n[[version]]\nversion = \"5.1.2\"\n" + build("5.1.2", "new", sha("1")) +
		"\n[[version]]\nversion = \"5.1.0\"\n" + build("5.1.0", "new", sha("2")) + build("5.1.0", "old", sha("3")) +
		"\n[[version]]\nversion = \"5.0.3\"\n" + build("5.0.3", "new", sha("4")) +
		"\n[[version]]\nversion = \"5.0.3-rc1\"\n" + build("5.0.3-rc1", "new", sha("5")) +
		"\n[[version]]\nversion = \"4.9.0\"\n" + build("4.9.0", "new", sha("6")) + build("4.9.0", "old", sha("7"))
}

// lockOf is a lock of the versions, the newest first, with one build each.
func lockOf(versions ...string) string {
	var b strings.Builder

	b.WriteString("schema = 1\n")

	for n, version := range versions {
		fmt.Fprintf(&b, "\n[[version]]\nversion = %q\n\n[[version.prebuilt]]\narch     = \"amd64\"\nvariants = { build = \"new\" }\n", version)
		fmt.Fprintf(&b, "url      = \"https://example.com/%s/lines\"\nsha256   = %q\n", version, strings.Repeat(strconv.Itoa(n+1), 64))
	}

	return b.String()
}

func linesCatalog(t *testing.T, lock string) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"lines/recipe.toml":   {Data: []byte(linesRecipe)},
		"lines/versions.lock": {Data: []byte(lock)},
	})
	require.NoError(t, err)

	return c
}

func linesEngine(t *testing.T) (*Engine, *state.Repo) {
	t.Helper()

	e, _, repo := newEngine(t)
	e.recipes = linesCatalog(t, linesLock())

	return e, repo
}

func TestPlan_Constraint(t *testing.T) {
	tests := []struct {
		name string
		// running is the version installed first, none for a new instance.
		running string
		req     Request
		want    string
		// wantHeld is the newer version the constraint keeps the instance
		// from.
		wantHeld string
		wantErr  string
	}{
		{name: "new_takes_newest", want: "5.1.2"},
		{name: "new_latest", req: Request{Version: "latest"}, want: "5.1.2"},
		{name: "new_exact", req: Request{Version: "5.0.3"}, want: "5.0.3", wantHeld: "5.1.2"},
		{name: "new_major_line", req: Request{Version: "4"}, want: "4.9.0", wantHeld: "5.1.2"},
		{name: "new_minor_line", req: Request{Version: "5.0"}, want: "5.0.3", wantHeld: "5.1.2"},
		{name: "new_line_of_the_newest", req: Request{Version: "5"}, want: "5.1.2"},
		// The newest of the line has no old build, so the one before it is
		// the newest there is.
		{name: "new_line_by_variant", req: Request{Version: "5.1", Set: map[string]string{"build": "old"}}, want: "5.1.0"},
		{name: "new_latest_by_variant", req: Request{Set: map[string]string{"build": "old"}}, want: "5.1.0"},
		{name: "line_is_no_prefix_of_digits", req: Request{Version: "5.1.1"}, wantErr: "recipe lines has no version 5.1.1"},
		{name: "line_not_listed", req: Request{Version: "6"}, wantErr: "recipe lines has no version 6"},
		{name: "half_a_number", req: Request{Version: "5."}, wantErr: "recipe lines has no version 5."},
		{
			name:    "line_without_build",
			req:     Request{Version: "5.0", Set: map[string]string{"build": "old"}},
			wantErr: "recipe lines has no amd64 download of a version within 5.0 with build=old",
		},
		{
			name:    "version_without_build",
			req:     Request{Version: "5.1.2", Set: map[string]string{"build": "old"}},
			wantErr: "recipe lines has no amd64 download of version 5.1.2 with build=old: version 5.1.2 has build=new, and the newest version with build=old is 5.1.0",
		},

		// An instance keeps what it runs while the constraint allows it.
		{name: "keeps_running", running: "5.0.3", want: "5.0.3"},
		{name: "keeps_running_latest", running: "5.0.3", req: Request{Version: "latest"}, want: "5.0.3"},
		{name: "keeps_running_in_line", running: "5.1.0", req: Request{Version: "5.1"}, want: "5.1.0", wantHeld: "5.1.2"},
		{name: "keeps_running_in_major_line", running: "5.0.3", req: Request{Version: "5"}, want: "5.0.3", wantHeld: "5.1.2"},
		{name: "moves_into_line", running: "5.0.3", req: Request{Version: "5.1"}, want: "5.1.2"},
		{name: "moves_down_into_line", running: "5.1.2", req: Request{Version: "4"}, want: "4.9.0", wantHeld: "5.1.2"},
		{name: "moves_to_exact", running: "5.1.2", req: Request{Version: "5.0.3"}, want: "5.0.3", wantHeld: "5.1.2"},

		// An upgrade takes the newest within the constraint.
		{name: "upgrade", running: "4.9.0", req: Request{Upgrade: true}, want: "5.1.2"},
		{name: "upgrade_latest", running: "4.9.0", req: Request{Upgrade: true, Version: "latest"}, want: "5.1.2"},
		{name: "upgrade_exact_stays", running: "5.0.3", req: Request{Upgrade: true, Version: "5.0.3"}, want: "5.0.3", wantHeld: "5.1.2"},
		{name: "upgrade_in_line", running: "5.1.0", req: Request{Upgrade: true, Version: "5.1"}, want: "5.1.2"},
		{name: "upgrade_in_major_line", running: "5.0.3", req: Request{Upgrade: true, Version: "5"}, want: "5.1.2"},
		{name: "upgrade_line_at_its_newest", running: "5.0.3", req: Request{Upgrade: true, Version: "5.0"}, want: "5.0.3", wantHeld: "5.1.2"},
		{name: "upgrade_at_the_newest", running: "5.1.2", req: Request{Upgrade: true}, want: "5.1.2"},
		{name: "upgrade_into_a_newer_line", running: "5.0.3", req: Request{Upgrade: true, Version: "5.1"}, want: "5.1.2"},
		// An upgrade moves no app down. The entry that asks for it is
		// refused, and an install with the version is what does it.
		{
			name:    "upgrade_never_down_to_exact",
			running: "5.1.2",
			req:     Request{Upgrade: true, Version: "5.0.3"},
			wantErr: "instance ze0s/lines runs 5.1.2, and its version 5.0.3 allows 5.0.3 at most: an upgrade moves no app to an older version, which brrito install --version does",
		},
		{
			name:    "upgrade_never_down_to_major_line",
			running: "5.1.2",
			req:     Request{Upgrade: true, Version: "4"},
			wantErr: "instance ze0s/lines runs 5.1.2, and its version 4 allows 4.9.0 at most: an upgrade moves no app to an older version, which brrito install --version does",
		},
		{
			name:    "upgrade_never_down_to_minor_line",
			running: "5.1.2",
			req:     Request{Upgrade: true, Version: "5.0"},
			wantErr: "instance ze0s/lines runs 5.1.2, and its version 5.0 allows 5.0.3 at most: an upgrade moves no app to an older version, which brrito install --version does",
		},
		// A version that is more than numbers goes by its place in the lock.
		{name: "upgrade_from_a_name", running: "5.0.3-rc1", req: Request{Upgrade: true, Version: "5.0"}, want: "5.0.3", wantHeld: "5.1.2"},
		// The new instance of an upgrade is an install.
		{name: "upgrade_new", req: Request{Upgrade: true, Version: "5.0"}, want: "5.0.3", wantHeld: "5.1.2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := linesEngine(t)

			tt.req.Recipe, tt.req.Owner = "lines", "ze0s"

			if tt.running != "" {
				_, err := e.Install(t.Context(), Request{Recipe: "lines", Owner: "ze0s", Version: tt.running})
				require.NoError(t, err)
			}

			plan, err := e.Plan(t.Context(), tt.req)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.True(t, errors.IsInvalid(err))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, plan.Instance.Version)
			assert.Equal(t, tt.running, plan.Running)
			assert.Equal(t, tt.wantHeld, plan.HeldFrom)
			assert.Equal(t, tt.want != tt.running, plan.Changes())
		})
	}
}

// An upgrade keeps the variant, and so takes the newest version built for
// it, which is not the newest there is.
func TestPlan_Upgrade_KeepsVariant(t *testing.T) {
	e, _ := linesEngine(t)

	req := Request{Recipe: "lines", Owner: "ze0s", Version: "4.9.0", Set: map[string]string{"build": "old"}}

	_, err := e.Install(t.Context(), req)
	require.NoError(t, err)

	plan, err := e.Plan(t.Context(), Request{Recipe: "lines", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, "5.1.0", plan.Instance.Version)
	assert.Equal(t, map[string]string{"build": "old"}, plan.Instance.Variants)
}

// An upgrade never moves an instance to an older version: one whose version
// left the lock is newer than all the lock has when its numbers say so.
func TestPlan_Upgrade_NeverDown(t *testing.T) {
	e, repo := linesEngine(t)

	_, err := e.Install(t.Context(), Request{Recipe: "lines", Owner: "ze0s"})
	require.NoError(t, err)

	instance, err := repo.FindByKey(state.Key{Owner: "ze0s", Name: "lines"})
	require.NoError(t, err)

	for _, version := range []string{"5.2.0", "6.0.0-beta"} {
		// A newer brrito installed it, and this one does not list it.
		instance.Version = version
		require.NoError(t, repo.Store(instance))

		// The artifact state recorded is of another version, so the engine
		// has no build to keep the instance on, and says so. It does not
		// move it down.
		_, err = e.Plan(t.Context(), Request{Recipe: "lines", Owner: "ze0s", Upgrade: true})
		require.ErrorContains(t, err, "runs lines "+version+", which the recipe no longer lists")
	}
}

// A later brrito has another lock, and the instance runs a version it no
// longer lists.
func TestPlan_Upgrade_LockMoved(t *testing.T) {
	tests := []struct {
		name string
		// first is the lock the instance was installed from, on its newest
		// version, and later the lock of the brrito that upgrades it.
		first    []string
		later    []string
		req      Request
		want     string
		wantHeld string
	}{
		{
			// The version the entry names is that version, and no line of
			// versions that start with it.
			name:     "exact_stays",
			first:    []string{"4.4.3"},
			later:    []string{"4.5.0", "4.4.3.1"},
			req:      Request{Upgrade: true, Version: "4.4.3"},
			want:     "4.4.3",
			wantHeld: "4.5.0",
		},
		{
			name:     "exact_stays_without_upgrade",
			first:    []string{"4.4.3"},
			later:    []string{"4.5.0", "4.4.3.1"},
			req:      Request{Version: "4.4.3"},
			want:     "4.4.3",
			wantHeld: "4.5.0",
		},
		{
			name:     "line_moves_on",
			first:    []string{"4.4.3"},
			later:    []string{"4.5.0", "4.4.3.1"},
			req:      Request{Upgrade: true, Version: "4.4"},
			want:     "4.4.3.1",
			wantHeld: "4.5.0",
		},
		{
			name:  "left_the_lock",
			first: []string{"4.4.3"},
			later: []string{"4.5.0", "4.4.3.1"},
			req:   Request{Upgrade: true},
			want:  "4.5.0",
		},
		{
			// The numbers it starts with say the release candidate is older.
			name:  "named_version_left_the_lock",
			first: []string{"5.0.3-rc1"},
			later: []string{"5.1.0", "5.0.3"},
			req:   Request{Upgrade: true},
			want:  "5.1.0",
		},
		{
			// Nothing says whether 5.0.3 came after its release candidate
			// once the lock lists only one of the two, so the app stays.
			name:     "named_version_next_to_its_release",
			first:    []string{"5.0.3-rc1"},
			later:    []string{"5.1.0", "5.0.3"},
			req:      Request{Upgrade: true, Version: "5.0"},
			want:     "5.0.3-rc1",
			wantHeld: "5.1.0",
		},
		{
			// The entry names the release, and nothing says the app runs
			// a newer one.
			name:     "named_version_to_its_release",
			first:    []string{"5.0.3-rc1"},
			later:    []string{"5.1.0", "5.0.3"},
			req:      Request{Upgrade: true, Version: "5.0.3"},
			want:     "5.0.3",
			wantHeld: "5.1.0",
		},
		{
			name:  "with_a_letter_in_front",
			first: []string{"v5.0.3"},
			later: []string{"v5.1.0"},
			req:   Request{Upgrade: true},
			want:  "v5.1.0",
		},
		{
			name:  "newer_than_the_lock",
			first: []string{"5.2.0"},
			later: []string{"5.1.0", "5.0.3"},
			req:   Request{Upgrade: true},
			want:  "5.2.0",
		},
		{
			name:  "without_numbers",
			first: []string{"nightly"},
			later: []string{"5.1.0"},
			req:   Request{Upgrade: true},
			want:  "nightly",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _ := newEngine(t)
			e.recipes = linesCatalog(t, lockOf(tt.first...))

			_, err := e.Install(t.Context(), Request{Recipe: "lines", Owner: "ze0s"})
			require.NoError(t, err)

			e.recipes = linesCatalog(t, lockOf(tt.later...))

			tt.req.Recipe, tt.req.Owner = "lines", "ze0s"

			plan, err := e.Plan(t.Context(), tt.req)
			require.NoError(t, err)
			assert.Equal(t, tt.want, plan.Instance.Version)
			assert.Equal(t, tt.wantHeld, plan.HeldFrom)
			assert.Equal(t, tt.want != tt.first[0], plan.Changes())
		})
	}
}

// A custom build is left alone by an upgrade, and takes no name that stands
// for a version of the lock.
func TestPlan_Upgrade_Custom(t *testing.T) {
	e, repo := linesEngine(t)

	custom := Request{Recipe: "lines", Owner: "ze0s", URL: "https://example.com/own/lines", SHA256: testSHA256, Version: "4.0.0-own"}

	_, err := e.Install(t.Context(), custom)
	require.NoError(t, err)

	custom.Upgrade = true

	plan, err := e.Plan(t.Context(), custom)
	require.NoError(t, err)
	assert.Equal(t, "4.0.0-own", plan.Instance.Version)
	assert.False(t, plan.Changes())
	assert.Empty(t, plan.HeldFrom)

	// And with what state has alone, as a repair asks.
	plan, err = e.Plan(t.Context(), Request{Recipe: "lines", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, "4.0.0-own", plan.Instance.Version)
	assert.False(t, plan.Changes())

	// The version of the entry is the name of the build, and an upgrade
	// takes it for no version of the lock. An install with it does.
	for _, version := range []string{"5", "5.1.2", "latest"} {
		plan, err = e.Plan(t.Context(), Request{Recipe: "lines", Owner: "ze0s", Upgrade: true, Version: version})
		require.NoError(t, err)
		assert.Equal(t, "4.0.0-own", plan.Instance.Version, version)
		assert.False(t, plan.Changes(), version)
	}

	plan, err = e.Plan(t.Context(), Request{Recipe: "lines", Owner: "ze0s", Version: "5"})
	require.NoError(t, err)
	assert.Equal(t, "5.1.2", plan.Instance.Version)

	custom.Version = "latest"

	_, err = e.Plan(t.Context(), custom)
	require.EqualError(t, err, "the build at https://example.com/own/lines cannot be named latest, which stands for the newest version the recipe pins")
	assert.True(t, errors.IsInvalid(err))

	// A build that got the name from a brrito to which it meant nothing keeps
	// it, or no apply of its entry would pass.
	instance, err := repo.FindByKey(state.Key{Owner: "ze0s", Name: "lines"})
	require.NoError(t, err)

	instance.Version = "latest"
	require.NoError(t, repo.Store(instance))

	plan, err = e.Plan(t.Context(), custom)
	require.NoError(t, err)
	assert.Equal(t, "latest", plan.Instance.Version)
}

const (
	demoDB    = demoConfig + "/demo.db"
	demoWAL   = demoConfig + "/demo.db-wal"
	demoNotes = demoConfig + "/notes/notes.db"
	demoData  = demoDir + "/data"
)

// dataRecipe is the demo recipe with data files.
const dataRecipe = demoRecipe + `
[data]
files = ["{{config_dir}}/demo.db", "{{config_dir}}/demo.db-wal", "{{config_dir}}/notes/notes.db"]
`

// dataEngine returns an engine whose demo recipe names data files, with the
// demo app installed on its first version and a database of its own.
func dataEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	e.recipes = demoCatalog(t, dataRecipe)
	healthy(f)

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
	require.NoError(t, err)

	// The app made its database, with a mode of its own choosing.
	require.NoError(t, f.WriteFile(demoDB, []byte("schema 1"), 0o640))
	require.NoError(t, f.Chown(demoDB, 1000, 1000))

	return e, f, repo
}

// migrating makes the demo app move its database on when it runs the second
// version, as an app does at its first start on a new one, and then answer
// or not.
func migrating(f *host.Fake, answers bool) {
	f.OnHTTP(func(string) (int, error) {
		if f.Unit(demoUnit).Active != host.UnitActive {
			return 0, syscall.ECONNREFUSED
		}

		if target, err := f.Readlink(demoLink); err == nil && target == storeDir("2.0.0") {
			_ = f.WriteFile(demoDB, []byte("schema 2"), 0o600)
			_ = f.WriteFile(demoWAL, []byte("pages"), 0o600)
		}

		if !answers {
			return 500, nil
		}

		return 200, nil
	})
}

// copyWatch notes whether the app runs each time the engine copies a file.
type copyWatch struct {
	*host.Fake

	running []bool
}

func (h *copyWatch) CreateFile(name string, r io.Reader, perm fs.FileMode) error {
	h.running = append(h.running, h.Unit(demoUnit).Active == host.UnitActive)

	return h.Fake.CreateFile(name, r, perm)
}

func TestUpgrade_KeepsData(t *testing.T) {
	e, f, repo := dataEngine(t)
	migrating(f, true)

	watch := &copyWatch{Fake: f}
	e.host = watch

	events := listen(e)
	started := f.Unit(demoUnit).Starts

	plan, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", plan.Running)
	assert.Equal(t, "2.0.0", plan.Instance.Version)

	// The app was down for the copy, and started once on the new version.
	assert.Equal(t, []bool{false}, watch.running)
	assert.Equal(t, started+1, f.Unit(demoUnit).Starts)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

	assert.Equal(t, []string{
		"step keep data " + demoData,
		"step_done keep data " + demoData,
		"step update artifact " + demoLink,
		"step_done update artifact " + demoLink,
	}, (*events)[:4])

	// The upgrade stands, with the database as the new version left it,
	// and neither the copy nor the journal stays.
	data, err := f.ReadFile(demoDB)
	require.NoError(t, err)
	assert.Equal(t, "schema 2", string(data))

	for _, gone := range []string{demoData, demoJournal} {
		_, err = f.Stat(gone)
		require.ErrorIs(t, err, syscall.ENOENT)
	}

	// The copy is no part of the instance.
	assert.NotContains(t, recorded(t, repo), "data "+demoData)

	// At the newest version an upgrade stops nothing.
	plan, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.False(t, plan.Changes())
	assert.Equal(t, started+1, f.Unit(demoUnit).Starts)
	assert.Len(t, watch.running, 1)
}

// addWatch notes whether the app runs each time the engine asks the store
// for a build.
type addWatch struct {
	artifactStore

	files   *host.Fake
	running []bool
}

func (s *addWatch) Add(ctx context.Context, a store.Artifact) (string, error) {
	s.running = append(s.running, s.files.Unit(demoUnit).Active == host.UnitActive)

	return s.artifactStore.Add(ctx, a)
}

// The download comes before the app stops, and a download that fails leaves
// the app running.
func TestUpgrade_DownloadsBeforeTheStop(t *testing.T) {
	e, f, _ := dataEngine(t)
	migrating(f, true)

	watch := &addWatch{artifactStore: e.store, files: f}
	e.store = watch

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	require.NotEmpty(t, watch.running)
	assert.True(t, watch.running[0], "the app was down for the download")

	e, f, _ = dataEngine(t)
	e.store.(*fakeStore).err = errors.New("connection reset")

	started := f.Unit(demoUnit).Starts

	_, err = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorContains(t, err, "connection reset")
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
	assert.Equal(t, started, f.Unit(demoUnit).Starts)

	for _, gone := range []string{demoData, demoJournal} {
		_, err = f.Stat(gone)
		require.ErrorIs(t, err, syscall.ENOENT)
	}
}

// An app that was down before the upgrade is started once, by its own step.
// A restart on top would end it in the middle of its first start on the new
// version, where it migrates its data.
func TestUpgrade_StoppedApp(t *testing.T) {
	e, f, _ := dataEngine(t)
	migrating(f, true)

	require.NoError(t, f.StopUnit(t.Context(), demoUnit))

	started := f.Unit(demoUnit).Starts

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.NoError(t, err)
	assert.Equal(t, started+1, f.Unit(demoUnit).Starts)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
}

// A change that keeps the build the instance runs copies nothing and never
// stops the app.
func TestInstall_Change_KeepsNoData(t *testing.T) {
	e, f, _ := dataEngine(t)

	watch := &copyWatch{Fake: f}
	e.host = watch

	started := f.Unit(demoUnit).Starts

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"peer_port": "51413"}})
	require.NoError(t, err)

	// One restart, on the new config, and no copy.
	assert.Empty(t, watch.running)
	assert.Equal(t, started+1, f.Unit(demoUnit).Starts)
}

// An upgrade that migrates the database and then fails goes back to the
// version before on the database as it was.
func TestUpgrade_RolledBack_RestoresData(t *testing.T) {
	e, f, _ := dataEngine(t)

	before := picture(t, f, testHome, testUnitDir, testStateDir)

	migrating(f, false)
	e.healthTimeout = 20 * time.Millisecond

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorContains(t, err, "did not become healthy")

	// The database is the old one, with its mode and owner, the journal the
	// new version left next to it is gone, and so are the copy and brrito's
	// journal.
	assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
	assert.Equal(t, "file 0640 1000:1000 schema 1", before[demoDB])
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

	target, err := f.Readlink(demoLink)
	require.NoError(t, err)
	assert.Equal(t, storeDir("1.0.0"), target)
}

// The same goes for a move to a version the user names, up or down.
func TestInstall_Version_RolledBack_RestoresData(t *testing.T) {
	e, f, _ := dataEngine(t)

	before := picture(t, f, testHome, testUnitDir, testStateDir)

	migrating(f, false)
	e.healthTimeout = 20 * time.Millisecond

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "2.0.0"})
	require.Error(t, err)
	assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
}

// A data file that cannot be copied fails the upgrade before anything of the
// app changed, and the app runs again.
func TestUpgrade_DataNotCopied(t *testing.T) {
	tests := []struct {
		name    string
		spoil   func(t *testing.T, f *host.Fake)
		wantErr string
	}{
		{
			// Read through the link, the copy would hold a file of root's,
			// and a restore would hand it to the owner.
			name: "symlink",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()

				require.NoError(t, f.WriteFile("/etc/shadow", []byte("root:hash"), 0o600))
				require.NoError(t, f.Remove(demoDB))
				require.NoError(t, f.Symlink("/etc/shadow", demoDB))
			},
			wantErr: "could not keep a copy of " + demoDB + ": it is no file",
		},
		{
			name: "directory",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()

				require.NoError(t, f.Remove(demoDB))
				require.NoError(t, f.Mkdir(demoDB, 0o755))
			},
			wantErr: "could not keep a copy of " + demoDB + ": it is no file",
		},
		{
			name: "link_on_the_way",
			spoil: func(t *testing.T, f *host.Fake) {
				t.Helper()

				require.NoError(t, f.Symlink("/etc", demoConfig+"/notes"))
			},
			wantErr: "the symlink " + demoConfig + "/notes leads out of what user 1000 owns",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, _ := dataEngine(t)

			tt.spoil(t, f)

			before := picture(t, f, testHome, testUnitDir, testStateDir)

			_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
			require.ErrorContains(t, err, tt.wantErr)

			assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
			assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
		})
	}
}

// dyingLink is a machine on which brrito dies right after it moved a link.
type dyingLink struct {
	*host.Fake

	path string
}

func (h *dyingLink) Rename(oldname, newname string) error {
	err := h.Fake.Rename(oldname, newname)

	if newname == h.path {
		panic("killed")
	}

	return err
}

// An upgrade that was killed after the link moved left the copy and the
// journal. The next apply keeps that copy, which is from before the app ever
// ran the new version, and puts it back when it fails.
func TestUpgrade_Killed(t *testing.T) {
	killed := func(t *testing.T) (*host.Fake, map[string]string) {
		t.Helper()

		e, f, _ := dataEngine(t)

		before := picture(t, f, testHome, testUnitDir, testStateDir)

		e.host = &dyingLink{Fake: f, path: demoLink}

		assert.PanicsWithValue(t, "killed", func() {
			_, _ = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
		})

		// The app is down, on the new version, and its database is still
		// the old one. Someone starts it, and it migrates.
		assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)
		require.NoError(t, f.WriteFile(demoDB, []byte("schema 2"), 0o600))
		require.NoError(t, f.Chown(demoDB, 1000, 1000))

		return f, before
	}

	t.Run("next_apply_fails", func(t *testing.T) {
		f, before := killed(t)

		e, _, _ := withEngine(t, f)
		e.recipes = demoCatalog(t, demoRecipe+"\n[data]\nfiles = [\"{{config_dir}}/demo.db\"]\n")
		unhealthy(e, f)

		_, err := e.Repair(t.Context(), demoKey)
		require.Error(t, err)

		assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
	})

	// Another build still returns to the copy from before the first.
	t.Run("next_apply_is_another_build", func(t *testing.T) {
		f, before := killed(t)

		e, _, _ := withEngine(t, f)
		e.recipes = demoCatalog(t, demoRecipe+"\n[data]\nfiles = [\"{{config_dir}}/demo.db\"]\n")
		unhealthy(e, f)

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", URL: "https://example.com/own/demo.tar.gz", SHA256: testSHA256})
		require.Error(t, err)

		assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
	})

	// An install of the version before is the undo by another name, and
	// starts that version on the files it left.
	t.Run("next_apply_goes_back", func(t *testing.T) {
		f, before := killed(t)

		e, _, _ := withEngine(t, f)
		e.recipes = demoCatalog(t, demoRecipe+"\n[data]\nfiles = [\"{{config_dir}}/demo.db\"]\n")
		healthy(f)

		started := f.Unit(demoUnit).Starts

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
		require.NoError(t, err)

		// State names the recipe of this apply, which has fewer data files
		// than the one the instance was installed with.
		before[demoDir+"/state.json"] = strings.Replace(before[demoDir+"/state.json"], digestOf(t, demoCatalog(t, dataRecipe), "demo"), digestOf(t, e.recipes, "demo"), 1)

		assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
		assert.Equal(t, started+1, f.Unit(demoUnit).Starts)
		assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
	})

	t.Run("next_apply_finishes", func(t *testing.T) {
		f, _ := killed(t)

		e, _, repo := withEngine(t, f)
		e.recipes = demoCatalog(t, demoRecipe+"\n[data]\nfiles = [\"{{config_dir}}/demo.db\"]\n")
		healthy(f)

		_, err := e.Repair(t.Context(), demoKey)
		require.NoError(t, err)

		instance, err := repo.FindByKey(demoKey)
		require.NoError(t, err)
		assert.Equal(t, "2.0.0", instance.Version)
		assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

		data, err := f.ReadFile(demoDB)
		require.NoError(t, err)
		assert.Equal(t, "schema 2", string(data))

		for _, gone := range []string{demoData, demoJournal} {
			_, err = f.Stat(gone)
			require.ErrorIs(t, err, syscall.ENOENT)
		}
	})
}

// dyingSymlink is a machine on which brrito dies as it makes a link under a
// directory.
type dyingSymlink struct {
	*host.Fake

	dir string
}

func (h *dyingSymlink) Symlink(target, name string) error {
	if strings.HasPrefix(name, h.dir+"/") {
		panic("killed")
	}

	return h.Fake.Symlink(target, name)
}

// An upgrade that was killed before the link moved left a copy too, and the
// app on the old version. It may run that for weeks. The copy is then no
// longer what to return to: the next apply drops it, and one that changes
// the version takes a new one.
func TestUpgrade_Killed_BeforeTheLink(t *testing.T) {
	killed := func(t *testing.T) (*Engine, *host.Fake, map[string]string) {
		t.Helper()

		e, f, _ := dataEngine(t)

		e.host = &dyingSymlink{Fake: f, dir: demoDir}

		assert.PanicsWithValue(t, "killed", func() {
			_, _ = e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
		})

		// The copy is there, and so is the journal that names it.
		kept, err := f.ReadFile(demoData + "/0")
		require.NoError(t, err)
		assert.Equal(t, "schema 1", string(kept))

		_, err = f.Stat(demoJournal)
		require.NoError(t, err)

		// Someone starts the app, on the old version, and it writes.
		require.NoError(t, f.StartUnit(t.Context(), demoUnit))
		require.NoError(t, f.WriteFile(demoDB, []byte("schema 1, and a week of work"), 0o640))
		require.NoError(t, f.Chown(demoDB, 1000, 1000))

		e, _, _ = withEngine(t, f)
		e.recipes = demoCatalog(t, dataRecipe)

		return e, f, picture(t, f, testHome)
	}

	t.Run("next_upgrade_fails", func(t *testing.T) {
		e, f, before := killed(t)

		migrating(f, false)
		e.healthTimeout = 20 * time.Millisecond

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
		require.ErrorContains(t, err, "did not become healthy")
		assert.Equal(t, before, picture(t, f, testHome))
	})

	t.Run("next_apply_stays_on_the_version", func(t *testing.T) {
		e, f, before := killed(t)
		unhealthy(e, f)

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
		require.ErrorContains(t, err, "did not become healthy")
		assert.Equal(t, before, picture(t, f, testHome))

		_, err = f.Stat(demoData)
		require.ErrorIs(t, err, syscall.ENOENT)
	})
}

// failingHost is a machine on which, while fail is set, one path cannot be
// written or another not removed, or with neither no unit starts.
type failingHost struct {
	*host.Fake

	fail bool
	// path cannot be written, and stuck cannot be removed.
	path  string
	stuck string
}

func (h *failingHost) StartUnit(ctx context.Context, name string) error {
	if h.fail && h.path == "" && h.stuck == "" {
		return errors.New("could not start unit: %s", name)
	}

	return h.Fake.StartUnit(ctx, name)
}

func (h *failingHost) RestartUnit(ctx context.Context, name string) error {
	if h.fail && h.path == "" && h.stuck == "" {
		return errors.New("could not restart unit: %s", name)
	}

	return h.Fake.RestartUnit(ctx, name)
}

func (h *failingHost) CreateFile(name string, r io.Reader, perm fs.FileMode) error {
	if h.fail && name == h.path {
		return errors.Wrap(syscall.ENOSPC, "could not write: %s", name)
	}

	return h.Fake.CreateFile(name, r, perm)
}

func (h *failingHost) Remove(name string) error {
	if h.fail && name == h.stuck {
		return errors.Wrap(syscall.EBUSY, "could not remove: %s", name)
	}

	return h.Fake.Remove(name)
}

// An undo that put the data back and then could not start the app leaves
// the journal and the copy, for the next apply to finish with.
func TestUpgrade_UndoFails(t *testing.T) {
	e, f, _ := dataEngine(t)
	migrating(f, true)

	failing := &failingHost{Fake: f, fail: true}
	e.host = failing

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorContains(t, err, "could not undo the failed apply of instance: ze0s/demo")
	assert.NotContains(t, err.Error(), "left instance")

	// The files and the link are those of the version before.
	data, err := f.ReadFile(demoDB)
	require.NoError(t, err)
	assert.Equal(t, "schema 1", string(data))

	target, err := f.Readlink(demoLink)
	require.NoError(t, err)
	assert.Equal(t, storeDir("1.0.0"), target)

	for _, kept := range []string{demoData + "/0", demoJournal} {
		_, err = f.Stat(kept)
		require.NoError(t, err, kept)
	}

	failing.fail = false

	_, err = e.Repair(t.Context(), demoKey)
	require.NoError(t, err)
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

	for _, gone := range []string{demoData, demoJournal} {
		_, err = f.Stat(gone)
		require.ErrorIs(t, err, syscall.ENOENT, gone)
	}
}

// An undo that cannot put the data back leaves the app stopped on the new
// version, and never starts the old one on files the new one changed. The
// copy stays, and the next apply that fails puts it back.
func TestUpgrade_DataNotRestored(t *testing.T) {
	e, f, _ := dataEngine(t)

	before := picture(t, f, testHome, testUnitDir, testStateDir)

	migrating(f, false)
	e.healthTimeout = 20 * time.Millisecond

	// The second of the two files has no room, after the first was staged.
	failing := &failingHost{Fake: f, fail: true, path: demoWAL + ".brrito-restore"}
	require.NoError(t, f.WriteFile(demoWAL, []byte("old pages"), 0o600))
	require.NoError(t, f.Chown(demoWAL, 1000, 1000))

	before[demoWAL] = "file 0600 1000:1000 old pages"
	e.host = failing

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorContains(t, err, "did not become healthy")
	require.ErrorIs(t, err, syscall.ENOSPC, err)
	require.ErrorContains(t, err, "left instance ze0s/demo stopped: its data could not be put back, and the version before would run on what the newer one made of it")

	assert.Equal(t, host.UnitInactive, f.Unit(demoUnit).Active)

	target, err := f.Readlink(demoLink)
	require.NoError(t, err)
	assert.Equal(t, storeDir("2.0.0"), target)

	// No file is half of the old and half of the new.
	for name, want := range map[string]string{demoDB: "schema 2", demoWAL: "pages", demoData + "/0": "schema 1", demoData + "/1": "old pages"} {
		data, err := f.ReadFile(name)
		require.NoError(t, err, name)
		assert.Equal(t, want, string(data), name)
	}

	_, err = f.Stat(demoDB + ".brrito-restore")
	require.ErrorIs(t, err, syscall.ENOENT)

	// With room again, a repair that fails ends on the version before.
	failing.fail = false

	_, err = e.Repair(t.Context(), demoKey)
	require.ErrorContains(t, err, "did not become healthy")
	assert.Equal(t, before, picture(t, f, testHome, testUnitDir, testStateDir))
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
}

// After an undo that could not put the data back, whatever starts the app
// next starts it on the files from before: a repair starts the new version
// on them again, and an install of the version before starts that.
func TestUpgrade_DataNotRestored_NextStart(t *testing.T) {
	// found is what the new version found in the database at each start.
	left := func(t *testing.T) (e *Engine, f *host.Fake, found *[]string) {
		t.Helper()

		e, f, _ = dataEngine(t)
		found = new([]string)

		answers := false

		f.OnHTTP(func(string) (int, error) {
			if f.Unit(demoUnit).Active != host.UnitActive {
				return 0, syscall.ECONNREFUSED
			}

			target, err := f.Readlink(demoLink)
			if err != nil || target != storeDir("2.0.0") {
				return 200, nil
			}

			if data, _ := f.ReadFile(demoDB); string(data) != "schema 2" {
				*found = append(*found, string(data))
				_ = f.WriteFile(demoDB, []byte("schema 2"), 0o600)
			}

			if !answers {
				return 500, nil
			}

			return 200, nil
		})

		e.healthTimeout = 20 * time.Millisecond

		failing := &failingHost{Fake: f, fail: true, path: demoDB + ".brrito-restore"}
		e.host = failing

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
		require.ErrorContains(t, err, "left instance ze0s/demo stopped")

		journal, err := f.ReadFile(demoJournal)
		require.NoError(t, err)
		assert.Contains(t, string(journal), `"data_pending": true`)

		failing.fail, answers = false, true

		return e, f, found
	}

	t.Run("repair", func(t *testing.T) {
		e, f, found := left(t)

		_, err := e.Repair(t.Context(), demoKey)
		require.NoError(t, err)

		assert.Equal(t, []string{"schema 1", "schema 1"}, *found)
		assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

		target, err := f.Readlink(demoLink)
		require.NoError(t, err)
		assert.Equal(t, storeDir("2.0.0"), target)

		for _, gone := range []string{demoData, demoJournal} {
			_, err = f.Stat(gone)
			require.ErrorIs(t, err, syscall.ENOENT, gone)
		}
	})

	t.Run("version_before", func(t *testing.T) {
		e, f, found := left(t)

		_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
		require.NoError(t, err)

		assert.Equal(t, []string{"schema 1"}, *found)
		assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

		data, err := f.ReadFile(demoDB)
		require.NoError(t, err)
		assert.Equal(t, "schema 1", string(data))

		target, err := f.Readlink(demoLink)
		require.NoError(t, err)
		assert.Equal(t, storeDir("1.0.0"), target)

		for _, gone := range []string{demoData, demoJournal} {
			_, err = f.Stat(gone)
			require.ErrorIs(t, err, syscall.ENOENT, gone)
		}
	})
}

// An upgrade that fails after someone deleted the unit file under the app
// goes back to the version before, and the app runs on without its file, as
// it did. The undo stops the app before it puts the link back, so it is the
// unit's undo that starts it again.
func TestUpgrade_UnitFileDeleted_RolledBack(t *testing.T) {
	tests := []struct {
		name   string
		engine func(t *testing.T) (*Engine, *host.Fake, *state.Repo)
	}{
		{name: "no_data", engine: func(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
			t.Helper()

			e, f, repo := newEngine(t)
			healthy(f)

			_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"})
			require.NoError(t, err)

			return e, f, repo
		}},
		// The app stops ahead of the steps, for the copy of its data.
		{name: "data", engine: dataEngine},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := tt.engine(t)

			require.NoError(t, f.Remove(demoUnitPath))
			require.NoError(t, f.ReloadUnits(t.Context()))

			unhealthy(e, f)

			_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
			require.ErrorContains(t, err, "did not become healthy")
			assert.NotContains(t, err.Error(), "could not undo")

			assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)

			_, err = f.Stat(demoUnitPath)
			require.ErrorIs(t, err, syscall.ENOENT)

			target, err := f.Readlink(demoLink)
			require.NoError(t, err)
			assert.Equal(t, storeDir("1.0.0"), target)

			instance, err := repo.FindByKey(demoKey)
			require.NoError(t, err)
			assert.Equal(t, "1.0.0", instance.Version)

			_, err = f.Stat(demoJournal)
			require.ErrorIs(t, err, syscall.ENOENT)
		})
	}
}

// The copy outlives a journal that cannot be removed: an undo that follows
// the journal still needs it.
func TestUpgrade_JournalStays(t *testing.T) {
	e, f, _ := dataEngine(t)
	migrating(f, true)

	failing := &failingHost{Fake: f, fail: true, stuck: demoJournal}
	e.host = failing

	_, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", Upgrade: true})
	require.ErrorIs(t, err, syscall.EBUSY)

	kept, err := f.ReadFile(demoData + "/0")
	require.NoError(t, err)
	assert.Equal(t, "schema 1", string(kept))

	failing.fail = false

	_, err = e.Repair(t.Context(), demoKey)
	require.NoError(t, err)

	for _, gone := range []string{demoData, demoJournal} {
		_, err = f.Stat(gone)
		require.ErrorIs(t, err, syscall.ENOENT, gone)
	}
}

// A hook that fails on an upgrade leaves the upgrade in place, and with it
// goes the copy: nothing is undone that would need it.
func TestUpgrade_HookFails_DropsTheCopy(t *testing.T) {
	const data = "\n[data]\nfiles = [\"{{config_dir}}/keeper.db\"]\n"

	e, f, _ := newHookedEngine(t, unhookedRecipe+data)

	_, err := e.Install(t.Context(), Request{Recipe: "keeper", Owner: "ze0s", Version: "1.0.0"})
	require.NoError(t, err)

	db := testHome + "/.config/keeper/keeper.db"
	require.NoError(t, f.WriteFile(db, []byte("schema 1"), 0o600))
	require.NoError(t, f.Chown(db, 1000, 1000))

	e.recipes = hookedCatalog(t, hookedRecipe+data)

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name == "/bin/bash" {
			return host.Result{Stderr: "curl: (7) Failed to connect\n", ExitCode: 7}, nil
		}

		return host.Result{}, nil
	})

	events := listen(e)
	keeperData := testStateDir + "/instances/ze0s/keeper/data"

	_, err = e.Install(t.Context(), Request{Recipe: "keeper", Owner: "ze0s", Upgrade: true})

	var hookErr *HookError
	require.ErrorAs(t, err, &hookErr)
	assert.Contains(t, *events, "step_done keep data "+keeperData)

	for _, gone := range []string{keeperData, e.journalPath(keeperKey)} {
		_, err = f.Stat(gone)
		require.ErrorIs(t, err, syscall.ENOENT, gone)
	}
}

// deadlineWatch is a resource that notes whether its restore has a deadline.
type deadlineWatch struct {
	managed

	kind     string
	deadline bool
}

func (r *deadlineWatch) Kind() string {
	return r.kind
}

func (r *deadlineWatch) Restore(ctx context.Context, _ jsontext.Value) error {
	_, r.deadline = ctx.Deadline()

	return nil
}

// A large database takes longer to put back than any limit that suits a
// unit, and an undo that gave up on it would leave half of it.
func TestRestore_Deadline(t *testing.T) {
	for kind, want := range map[string]bool{resource.KindData: false, resource.KindUnit: true, resource.KindFile: true} {
		watch := &deadlineWatch{kind: kind}

		require.NoError(t, restore(t.Context(), undoStep{resource: watch}))
		assert.Equal(t, want, watch.deadline, kind)
	}
}

// An upgrade that was killed while it downloaded left state on the new
// version and the link on the old. The next apply still copies the data
// before it moves the link.
func TestUpgrade_Killed_BeforeCopy(t *testing.T) {
	e, f, repo := dataEngine(t)

	instance, err := repo.FindByKey(demoKey)
	require.NoError(t, err)

	// What run stores first: the new version with the resources of the old.
	instance.Version = "2.0.0"
	require.NoError(t, repo.Store(instance))

	before := picture(t, f, testHome)

	migrating(f, false)
	e.healthTimeout = 20 * time.Millisecond

	_, err = e.Repair(t.Context(), demoKey)
	require.Error(t, err)
	assert.Equal(t, before, picture(t, f, testHome))
}
