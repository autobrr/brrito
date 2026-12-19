package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The plain questions number the options. From ten on a number is wider,
// and the names still start in one column.
func TestPrompter_PlainNumbersLineUp(t *testing.T) {
	names := []string{"autobrr", "b", "c", "d", "e", "f", "g", "h", "i", "transmission"}

	options := make([]option, 0, len(names))
	for _, name := range names {
		options = append(options, option{label: name, value: name})
	}

	t.Run("picks", func(t *testing.T) {
		picks := []string{"b"}

		var out bytes.Buffer

		p := newPrompter(strings.NewReader("1\n0\n"), &out, []string{accessibleEnv + "=1"})
		require.NoError(t, p.ask(t.Context(), question{title: "Which apps?", picks: &picks, options: options}))

		// The values are the names, without the padding.
		assert.Equal(t, []string{"autobrr", "b"}, picks)
		assert.Contains(t, out.String(), "1.    autobrr\n2. ✓  b\n3.    c\n")
		assert.Contains(t, out.String(), "9.    i\n10.   transmission\n0.   Confirm selection\n")
	})

	t.Run("choice", func(t *testing.T) {
		choice := "autobrr"

		var out bytes.Buffer

		p := newPrompter(strings.NewReader("10\n"), &out, []string{accessibleEnv + "=1"})
		require.NoError(t, p.ask(t.Context(), question{title: "Which app?", choice: &choice, options: options}))

		assert.Equal(t, "transmission", choice)
		assert.Contains(t, out.String(), "1.  autobrr\n")
		assert.Contains(t, out.String(), "9.  i\n10. transmission\n")
	})

	// Nine options or fewer get no padding.
	t.Run("short", func(t *testing.T) {
		choice := "autobrr"

		var out bytes.Buffer

		p := newPrompter(strings.NewReader("\n"), &out, []string{accessibleEnv + "=1"})
		require.NoError(t, p.ask(t.Context(), question{title: "Which app?", choice: &choice, options: options[:9]}))

		assert.Contains(t, out.String(), "1. autobrr\n")
	})
}
