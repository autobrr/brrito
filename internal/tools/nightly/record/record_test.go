package record

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/recipetest"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func started() Record {
	return Record{Schema: Schema, Test: "TestRecipe/prebuilt/sonarr", Recipe: "sonarr", Source: "prebuilt", Release: "debian-13", Arch: "amd64"}
}

func TestFromResult(t *testing.T) {
	steps := []recipetest.StepResult{
		{Name: recipetest.StepMachine, Outcome: recipetest.Passed, Detail: "ubuntu-24.04 arm64", Elapsed: 12340 * time.Millisecond},
		{Name: recipetest.StepInstall, Outcome: recipetest.Failed, Detail: "could not download: x: the server answered 404 Not Found", Elapsed: time.Second},
	}

	t.Run("failed", func(t *testing.T) {
		res := recipetest.Result{Recipe: "sonarr", Source: "prebuilt", Release: "ubuntu-24.04", Arch: "arm64", Steps: steps, Elapsed: 90 * time.Second}

		r := FromResult(started(), res, errors.New("recipe sonarr failed its install step"))
		assert.Equal(t, Fail, r.Result)
		assert.Equal(t, recipetest.StepInstall, r.Step)
		assert.Equal(t, steps[1].Detail, r.Detail)
		assert.Equal(t, "ubuntu-24.04", r.Release, "the machine's release over the image's")
		assert.Equal(t, "arm64", r.Arch)
		assert.InDelta(t, 90.0, r.Seconds, 0.01)
		require.Len(t, r.Steps, 2)
		assert.InDelta(t, 12.3, r.Steps[0].Seconds, 0.01)
		assert.Equal(t, "failed", r.Steps[1].Result)
	})

	t.Run("unsupported", func(t *testing.T) {
		res := recipetest.Result{Recipe: "sonarr", Source: "image", Skipped: "podman does not install on debian-12"}

		r := FromResult(started(), res, nil)
		assert.Equal(t, Unsupported, r.Result)
		assert.Equal(t, "podman does not install on debian-12", r.Reason)
		assert.Equal(t, "debian-13", r.Release, "a machine step that skipped before it read the release keeps the image's")
	})

	t.Run("passed", func(t *testing.T) {
		r := FromResult(started(), recipetest.Result{Recipe: "sonarr", Source: "prebuilt", Steps: steps[:1]}, nil)
		assert.Equal(t, Pass, r.Result)
		assert.Empty(t, r.Step)
	})

	t.Run("stopped between steps", func(t *testing.T) {
		r := FromResult(started(), recipetest.Result{Recipe: "sonarr", Source: "prebuilt", Steps: steps[:1]}, context.Canceled)
		assert.Equal(t, Fail, r.Result)
		assert.Empty(t, r.Step)
		assert.Equal(t, "context canceled", r.Detail)
	})
}

func TestWriteReadAll(t *testing.T) {
	dir := t.TempDir()

	a := started()
	a.Result = Pass
	b := started()
	b.VM = true
	b.Result = Fail

	require.NoError(t, Write(filepath.Join(dir, "job-1"), a))
	require.NoError(t, Write(filepath.Join(dir, "job-6"), b))

	assert.NotEqual(t, a.Name(), b.Name(), "the container's record and the VM's do not collide")

	got, err := ReadAll(dir)
	require.NoError(t, err)
	assert.Equal(t, []Record{a, b}, got)
}

func TestReadAll_OtherSchema(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "x.json"), []byte(`{"schema":2}`), 0o600))

	_, err := ReadAll(dir)
	require.ErrorContains(t, err, "schema 2")
}

func TestReadAll_Missing(t *testing.T) {
	got, err := ReadAll(filepath.Join(t.TempDir(), "none"))
	require.NoError(t, err)
	assert.Empty(t, got)
}
