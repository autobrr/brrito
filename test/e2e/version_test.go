//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersion(t *testing.T) {
	instance := launch(t)

	res, err := instance.Exec(t.Context(), "brrito", "version", "--output=json")
	require.NoError(t, err)

	var got struct {
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.Stdout), &got))
	assert.NotEmpty(t, got.Version)

	// A flag brrito refuses is bad input, which exits 2.
	res, err = instance.Exec(t.Context(), "brrito", "version", "--output=yaml")
	assert.Error(t, err)
	assert.Equal(t, 2, res.ExitCode)
}
