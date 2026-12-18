package engine

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plannedArtifact returns the artifact a plan installs.
func plannedArtifact(t *testing.T, plan *Plan) *resource.Artifact {
	t.Helper()

	for _, step := range plan.Steps {
		if artifact, ok := step.resource.(*resource.Artifact); ok {
			return artifact
		}
	}

	require.FailNow(t, "the plan has no artifact")

	return nil
}

func TestPlan_Variants(t *testing.T) {
	tests := []struct {
		name         string
		version      string
		set          map[string]string
		wantVersion  string
		wantVariants map[string]string
		wantURL      string
	}{
		{
			name:         "default",
			wantVersion:  "5.3.1",
			wantVariants: map[string]string{"libtorrent": "2.1"},
			wantURL:      "https://example.com/5.3.1_v2.1/torrent",
		},
		{
			// 5.3.1 has no 1.2 build, so the newest is the one before.
			name:         "older_line",
			set:          map[string]string{"libtorrent": "1.2"},
			wantVersion:  "5.3.0",
			wantVariants: map[string]string{"libtorrent": "1.2"},
			wantURL:      "https://example.com/5.3.0_v1.2/torrent",
		},
		{
			name:         "version_and_variant",
			version:      "5.3.0",
			set:          map[string]string{"libtorrent": "2.1", "port": "8090"},
			wantVersion:  "5.3.0",
			wantVariants: map[string]string{"libtorrent": "2.1"},
			wantURL:      "https://example.com/5.3.0_v2.1/torrent",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _ := newEngine(t)

			plan, err := e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: tt.version, Set: tt.set})
			require.NoError(t, err)

			assert.Equal(t, tt.wantVersion, plan.Instance.Version)
			assert.Equal(t, tt.wantVariants, plan.Instance.Variants)
			assert.Equal(t, tt.wantURL, plannedArtifact(t, plan).URL)

			build, ok := plan.Steps[2].resource.(*resource.File)
			require.True(t, ok)
			assert.Equal(t, sum("libtorrent="+tt.wantVariants["libtorrent"]+"\n"), build.SHA256, "the variant reaches templates")
		})
	}
}

// An installed instance keeps its variant when the request leaves it out,
// as it keeps its version and its inputs.
func TestInstall_Variants_Recorded(t *testing.T) {
	e, _, repo := newEngine(t)

	_, err := e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.2"}})
	require.NoError(t, err)

	recorded, err := repo.FindByKey(state.Key{Owner: "ze0s", Name: "torrent"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"libtorrent": "1.2"}, recorded.Variants)

	plan, err := e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s"})
	require.NoError(t, err)
	assert.False(t, plan.Changes(), "nothing changed: %v", summary(plan))
	assert.Equal(t, map[string]string{"libtorrent": "1.2"}, plan.Instance.Variants)

	// Another variant is another artifact of the same version.
	plan, err = e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "2.1"}})
	require.NoError(t, err)
	assert.Equal(t, "5.3.0", plan.Instance.Version)
	assert.Equal(t, "https://example.com/5.3.0_v2.1/torrent", plannedArtifact(t, plan).URL)
	assert.Equal(t, []string{
		"none package ca-certificates",
		"update artifact /var/lib/brrito/instances/ze0s/torrent/current",
		"update file /home/ze0s/.config/torrent/build.conf",
		"none unit brrito-torrent.service",
	}, summary(plan))

	// Both store directories are 5.3.0, so the variant says what changes.
	require.Len(t, plan.Steps[1].Differences, 2)
	assert.Equal(t, resource.Difference{Field: "variants.libtorrent", Have: "1.2", Want: "2.1"}, plan.Steps[1].Differences[0])
	assert.Equal(t, "artifact", plan.Steps[1].Differences[1].Field)

	recorded, err = repo.FindByKey(state.Key{Owner: "ze0s", Name: "torrent"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"libtorrent": "2.1"}, recorded.Variants)
}

// A variant switch keeps the version, and a version switch keeps the
// variants. When the version has no build of the variants, the error names
// what the version has and the newest version with the variants, a way out
// on each side.
func TestPlan_Variants_SwitchWithoutBuild(t *testing.T) {
	e, _, _ := newEngine(t)

	plan, err := e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s"})
	require.NoError(t, err)
	require.Equal(t, "5.3.1", plan.Instance.Version)

	_, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.2"}})
	require.EqualError(t, err, "recipe torrent has no amd64 download of version 5.3.1 with libtorrent=1.2: version 5.3.1 has libtorrent=2.1, and the newest version with libtorrent=1.2 is 5.3.0")

	_, err = e.Install(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.0", Set: map[string]string{"libtorrent": "1.2"}})
	require.NoError(t, err)

	// The newest version with the variants is the one the instance runs, and
	// the way to the version asked for is another variant.
	_, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.1"})
	require.EqualError(t, err, "recipe torrent has no amd64 download of version 5.3.1 with libtorrent=1.2: version 5.3.1 has libtorrent=2.1, and the newest version with libtorrent=1.2 is 5.3.0")

	plan, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.1", Set: map[string]string{"libtorrent": "2.1"}})
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/5.3.1_v2.1/torrent", plannedArtifact(t, plan).URL)
}

func TestVariantChanges(t *testing.T) {
	tests := []struct {
		name     string
		recorded *state.Instance
		variants map[string]string
		want     []resource.Difference
	}{
		{
			name:     "new_instance",
			variants: map[string]string{"libtorrent": "2.1"},
		},
		{
			name:     "same",
			recorded: &state.Instance{Variants: map[string]string{"libtorrent": "2.1"}},
			variants: map[string]string{"libtorrent": "2.1"},
		},
		{
			name:     "changed",
			recorded: &state.Instance{Variants: map[string]string{"libtorrent": "1.2", "crypto": "openssl"}},
			variants: map[string]string{"libtorrent": "2.1", "crypto": "wolfssl"},
			want: []resource.Difference{
				{Field: "variants.crypto", Have: "openssl", Want: "wolfssl"},
				{Field: "variants.libtorrent", Have: "1.2", Want: "2.1"},
			},
		},
		{
			// The instance ran what is now the default.
			name:     "added_to_the_recipe",
			recorded: &state.Instance{},
			variants: map[string]string{"libtorrent": "2.1"},
		},
		{
			name:     "dropped_from_the_recipe",
			recorded: &state.Instance{Variants: map[string]string{"libtorrent": "1.2"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, variantChanges(&instance{recorded: tt.recorded, variants: tt.variants}))
		})
	}
}

// runningUnlistedTorrent is a torrent instance on a build its lock no
// longer lists, with the artifact as an earlier apply recorded it.
func runningUnlistedTorrent() *state.Instance {
	return &state.Instance{
		Owner:    "ze0s",
		Name:     "torrent",
		Recipe:   "torrent",
		Source:   "prebuilt",
		Version:  "5.2.0",
		Inputs:   map[string]string{"port": "8080"},
		Variants: map[string]string{"libtorrent": "1.2"},
		Resources: []state.Resource{{
			Kind: "artifact",
			ID:   "/var/lib/brrito/instances/ze0s/torrent/current",
			Attrs: jsontext.Value(`{"app":"torrent","version":"5.2.0","url":"https://example.com/5.2.0_v1.2/torrent",` +
				`"sha256":"` + testSHA256 + `","bins":["torrent"],"dir":"/opt/brrito/store/torrent/5.2.0"}`),
		}},
	}
}

// A build the lock no longer lists still runs from what state recorded, but
// only as that build: another variant is another download.
func TestPlan_Variants_BuildLeftTheLock(t *testing.T) {
	e, _, repo := newEngine(t)
	require.NoError(t, repo.Store(runningUnlistedTorrent()))

	plan, err := e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s"})
	require.NoError(t, err)
	assert.Equal(t, "5.2.0", plan.Instance.Version)
	assert.Equal(t, "https://example.com/5.2.0_v1.2/torrent", plannedArtifact(t, plan).URL)

	_, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "2.1"}})
	require.EqualError(t, err, "instance ze0s/torrent runs torrent 5.2.0, which the recipe no longer lists: install a version it lists, such as 5.3.1")

	// A recorded value the recipe dropped is kept while the build runs.
	recorded := runningUnlistedTorrent()
	recorded.Variants = map[string]string{"libtorrent": "1.1"}
	require.NoError(t, repo.Store(recorded))

	plan, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"libtorrent": "1.1"}, plan.Instance.Variants)

	// It can be named, as the version can.
	plan, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.1"}})
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/5.2.0_v1.2/torrent", plannedArtifact(t, plan).URL)

	// With nothing in the lock to move to, the error says so.
	e.arch = "arm64"

	_, err = e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "2.1"}})
	require.EqualError(t, err, "instance ze0s/torrent runs torrent 5.2.0, which the recipe no longer lists, and the recipe has no arm64 download with libtorrent=2.1")
}

// A recipe that added or dropped a variant since the instance was installed
// still plans, repairs and checks it on a build the lock no longer lists. The
// instance runs the build it ran.
func TestPlan_Variants_RecipeChanged(t *testing.T) {
	// runningUnlistedDemo is a demo instance from when demo had a
	// libtorrent variant, on a version its lock no longer lists.
	runningUnlistedDemo := func() *state.Instance {
		return &state.Instance{
			Owner:    "ze0s",
			Name:     "demo",
			Recipe:   "demo",
			Source:   "prebuilt",
			Version:  "0.9.0",
			Inputs:   map[string]string{"host": "127.0.0.1", "port": "7474", "peer_port": "51413"},
			Variants: map[string]string{"libtorrent": "1.2"},
			Resources: []state.Resource{{
				Kind: "artifact",
				ID:   "/var/lib/brrito/instances/ze0s/demo/current",
				Attrs: jsontext.Value(`{"app":"demo","version":"0.9.0","url":"https://example.com/demo_0.9.0_v1.2.tar.gz",` +
					`"sha256":"` + testSHA256 + `","bins":["demo"],"dir":"/opt/brrito/store/demo/0.9.0"}`),
			}},
		}
	}

	// From before torrent had the libtorrent variant.
	addedVariant := runningUnlistedTorrent()
	addedVariant.Variants = nil

	tests := []struct {
		name         string
		recorded     *state.Instance
		wantURL      string
		wantVariants map[string]string
	}{
		{
			// It runs the default, which names the build of before.
			name:         "variant_added",
			recorded:     addedVariant,
			wantURL:      "https://example.com/5.2.0_v1.2/torrent",
			wantVariants: map[string]string{"libtorrent": "2.1"},
		},
		{
			name:     "variant_dropped",
			recorded: runningUnlistedDemo(),
			wantURL:  "https://example.com/demo_0.9.0_v1.2.tar.gz",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, repo := newEngine(t)
			require.NoError(t, repo.Store(tt.recorded))

			key := state.Key{Owner: "ze0s", Name: tt.recorded.Name}

			plan, err := e.Doctor(t.Context(), key)
			require.NoError(t, err)
			assert.Equal(t, tt.recorded.Version, plan.Instance.Version)
			assert.Equal(t, tt.wantVariants, plan.Instance.Variants)
			assert.Equal(t, tt.wantURL, plannedArtifact(t, plan).URL)

			_, err = e.Status(t.Context(), key)
			require.NoError(t, err)
		})
	}

	// Another value than the one it is taken to run is another download.
	e, _, repo := newEngine(t)
	require.NoError(t, repo.Store(addedVariant))

	_, err := e.Plan(t.Context(), Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.2"}})
	require.EqualError(t, err, "instance ze0s/torrent runs torrent 5.2.0, which the recipe no longer lists: install a version it lists, such as 5.3.0")
}

func TestPlan_Variants_Errors(t *testing.T) {
	tests := []struct {
		name    string
		arch    string
		request Request
		wantErr string
	}{
		{
			name:    "value_not_listed",
			request: Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "2.0"}},
			wantErr: "variant 'libtorrent' is '2.0' and has to be one of 1.2, 2.1",
		},
		{
			name:    "unknown_name",
			request: Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"openssl": "3"}},
			wantErr: "recipe torrent has no input or variant 'openssl'",
		},
		{
			// Of two unknown names, the same one is reported each time.
			name:    "two_unknown_names",
			request: Request{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"zlib": "1", "openssl": "3"}},
			wantErr: "recipe torrent has no input or variant 'openssl'",
		},
		{
			name:    "no_build_of_the_version_for_the_variant",
			request: Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.1", Set: map[string]string{"libtorrent": "1.2"}},
			wantErr: "recipe torrent has no amd64 download of version 5.3.1 with libtorrent=1.2: version 5.3.1 has libtorrent=2.1, and the newest version with libtorrent=1.2 is 5.3.0",
		},
		{
			name:    "no_build_of_the_version_for_the_arch",
			arch:    "arm64",
			request: Request{Recipe: "torrent", Owner: "ze0s", Version: "5.3.1"},
			wantErr: "recipe torrent has no arm64 download of version 5.3.1 with libtorrent=2.1",
		},
		{
			// A version with no build for the machine names no builds it has.
			name:    "no_build_of_the_version_for_the_arch_without_variants",
			arch:    "arm64",
			request: Request{Recipe: "demo", Owner: "ze0s", Version: "1.0.0"},
			wantErr: "recipe demo has no arm64 download of version 1.0.0: the newest version with one is 2.0.0",
		},
		{
			name:    "no_build_for_the_arch",
			arch:    "arm64",
			request: Request{Recipe: "torrent", Owner: "ze0s"},
			wantErr: "recipe torrent has no arm64 download with libtorrent=2.1",
		},
		{
			name:    "no_build_for_the_arch_without_variants",
			arch:    "riscv64",
			request: Request{Recipe: "demo", Owner: "ze0s"},
			wantErr: "recipe demo has no riscv64 download",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _ := newEngine(t)
			if tt.arch != "" {
				e.arch = tt.arch
			}

			for range 20 {
				_, err := e.Plan(t.Context(), tt.request)
				require.EqualError(t, err, tt.wantErr)
			}
		})
	}
}
