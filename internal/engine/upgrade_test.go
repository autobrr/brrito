package engine

import (
	"io"
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/bale/internal/catalog"
	"github.com/autobrr/bale/internal/host"
	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/pkg/errors"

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

func linesEngine(t *testing.T) (*Engine, *state.Repo) {
	t.Helper()

	c, err := catalog.NewCatalog(fstest.MapFS{
		"lines/recipe.toml":   {Data: []byte(linesRecipe)},
		"lines/versions.lock": {Data: []byte(linesLock())},
	})
	require.NoError(t, err)

	e, _, repo := newEngine(t)
	e.recipes = c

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
			wantErr: "recipe lines has no amd64 build of a version within 5.0 with build=old",
		},
		{
			name:    "version_without_build",
			req:     Request{Version: "5.1.2", Set: map[string]string{"build": "old"}},
			wantErr: "recipe lines has no amd64 build of version 5.1.2 with build=old: version 5.1.2 has build=new, and the newest version with build=old is 5.1.0",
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
		// A newer bale installed it, and this one does not list it.
		instance.Version = version
		require.NoError(t, repo.Store(instance))

		// The artifact state recorded is of another version, so the engine
		// has no build to keep the instance on, and says so. It does not
		// move it down.
		_, err = e.Plan(t.Context(), Request{Recipe: "lines", Owner: "ze0s", Upgrade: true})
		require.ErrorContains(t, err, "runs lines "+version+", which the recipe no longer lists")
	}
}

// A custom build is left alone by an upgrade, and takes no name that stands
// for a version of the lock.
func TestPlan_Upgrade_Custom(t *testing.T) {
	e, _ := linesEngine(t)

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

	custom.Version = "latest"

	_, err = e.Plan(t.Context(), custom)
	require.EqualError(t, err, "the build at https://example.com/own/lines cannot be named latest, which stands for the newest version the recipe pins")
	assert.True(t, errors.IsInvalid(err))
}

const (
	demoDB    = demoConfig + "/demo.db"
	demoWAL   = demoConfig + "/demo.db-wal"
	demoNotes = demoConfig + "/notes/notes.db"
	demoData  = demoDir + "/data"
)

// dataEngine returns an engine whose demo recipe names data files, with the
// demo app installed on its first version and a database of its own.
func dataEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo) {
	t.Helper()

	e, f, repo := newEngine(t)
	e.recipes = demoCatalog(t, demoRecipe+`
[data]
files = ["{{config_dir}}/demo.db", "{{config_dir}}/demo.db-wal", "{{config_dir}}/notes/notes.db"]
`)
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
	// new version left next to it is gone, and so are the copy and bale's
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

// dyingLink is a machine on which bale dies right after it moved a link.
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
