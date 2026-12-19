package cli

import (
	"io/fs"
	"testing"

	"github.com/autobrr/brrito/schema"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecipeSchema(t *testing.T) {
	recipeSchema, err := fs.ReadFile(schema.FS, schema.RecipeFile)
	require.NoError(t, err)

	lockSchema, err := fs.ReadFile(schema.FS, schema.LockFile)
	require.NoError(t, err)

	a, _ := newTestApp(t)

	assert.Equal(t, string(recipeSchema), mustRun(t, a, "recipe", "schema"))
	assert.Equal(t, string(recipeSchema), mustRun(t, a, "recipe", "schema", "recipe"))
	assert.Equal(t, string(lockSchema), mustRun(t, a, "recipe", "schema", "lock"))
}

func TestRecipeSchema_Invalid(t *testing.T) {
	a, _ := newTestApp(t)

	for _, args := range [][]string{{"bogus"}, {"recipe", "lock"}} {
		_, err := run(t, a, append([]string{"recipe", "schema"}, args...)...)
		require.Error(t, err)
		assert.Equal(t, exitInvalid, exitCode(err), args)
	}
}
