package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testUnsupported = `
[unsupported]
debian-12      = "it ships Podman 4.3, and brrito needs 4.4"
"ubuntu-22.04" = "it ships Podman 3.4, and brrito needs 4.4"
`

// withUnsupported returns the recipe of an app from a package that two
// releases cannot run.
func withUnsupported(t *testing.T) map[string]string {
	t.Helper()

	files := newPackageFS()

	const before = "\n[source]\n"
	require.Contains(t, files["recipe.toml"], before)

	files["recipe.toml"] = strings.Replace(files["recipe.toml"], before, testUnsupported+before, 1)

	return files
}

func TestParse_Unsupported(t *testing.T) {
	got, err := Parse(toFS(withUnsupported(t)))
	require.NoError(t, err)

	assert.Equal(t, map[string]string{
		"debian-12":    "it ships Podman 4.3, and brrito needs 4.4",
		"ubuntu-22.04": "it ships Podman 3.4, and brrito needs 4.4",
	}, got.Unsupported)

	got, err = Parse(toFS(newPackageFS()))
	require.NoError(t, err)
	assert.Empty(t, got.Unsupported)
}

// The limit counts characters, and a reason is printed as it is written.
func TestParse_Unsupported_Reason(t *testing.T) {
	for _, reason := range []string{strings.Repeat("é", 200), "it ships 100% of Podman 4.3 %s %d"} {
		files := withUnsupported(t)
		files["recipe.toml"] = strings.Replace(files["recipe.toml"], "it ships Podman 4.3, and brrito needs 4.4", reason, 1)

		got, err := Parse(toFS(files))
		require.NoError(t, err)
		assert.Equal(t, reason, got.Unsupported["debian-12"])
	}
}

// An app that runs as a user can name a release as well as one of the
// machine can.
func TestParse_Unsupported_OwnedApp(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "\n[source]\n", testUnsupported+"\n[source]\n", 1)

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Len(t, got.Unsupported, 2)
}

func TestParse_Unsupported_Errors(t *testing.T) {
	var everyRelease strings.Builder

	everyRelease.WriteString("\n[unsupported]\n")

	for _, release := range Releases {
		everyRelease.WriteString(`"` + release + `" = "it is too old"` + "\n")
	}

	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{
			name:    "unknown_release",
			from:    `debian-12      = `,
			to:      `debian-11      = `,
			wantErr: "unsupported names 'debian-11', which is not a release brrito supports: debian-12, debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04",
		},
		{
			// TOML reads the dot as a table, and the key has no reason.
			name:    "release_with_a_dot_and_no_quotes",
			from:    `"ubuntu-22.04" = `,
			to:      `ubuntu-22.04 = `,
			wantErr: "could not parse recipe.toml",
		},
		{
			name:    "no_reason",
			from:    `"it ships Podman 4.3, and brrito needs 4.4"`,
			to:      `""`,
			wantErr: "unsupported debian-12: the reason is empty",
		},
		{
			name:    "blank_reason",
			from:    `"it ships Podman 4.3, and brrito needs 4.4"`,
			to:      `"  "`,
			wantErr: "unsupported debian-12: the reason has a space around it",
		},
		{
			name:    "reason_that_ends_in_a_space",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `"it ships Podman 3.4 "`,
			wantErr: "unsupported ubuntu-22.04: the reason has a space around it",
		},
		{
			name:    "reason_of_two_lines",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `"it ships Podman 3.4,\nand brrito needs 4.4"`,
			wantErr: "unsupported ubuntu-22.04: the reason has a character that does not print, such as a line break or a tab",
		},
		{
			// It reaches the terminal as it is.
			name:    "reason_with_an_escape",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `"it ships \u001b[2JPodman 3.4"`,
			wantErr: "unsupported ubuntu-22.04: the reason has a character that does not print",
		},
		{
			name:    "reason_with_a_tab",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `"it ships\tPodman 3.4"`,
			wantErr: "unsupported ubuntu-22.04: the reason has a character that does not print",
		},
		{
			// Unicode's own line break, which is no control character.
			name:    "reason_with_a_line_separator",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `"it ships Podman 3.4\u2028recipe nginx is installed"`,
			wantErr: "unsupported ubuntu-22.04: the reason has a character that does not print",
		},
		{
			// It turns the text after it around on a terminal.
			name:    "reason_with_a_right_to_left_override",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `"it ships \u202ePodman 3.4"`,
			wantErr: "unsupported ubuntu-22.04: the reason has a character that does not print",
		},
		{
			// An empty reason to the eye.
			name:    "reason_of_a_space_with_no_width",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `"\u200b"`,
			wantErr: "unsupported ubuntu-22.04: the reason has a character that does not print",
		},
		{
			name:    "reason_too_long",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `"` + strings.Repeat("a", 201) + `"`,
			wantErr: "unsupported ubuntu-22.04: the reason is longer than 200 characters",
		},
		{
			name:    "reason_that_is_no_text",
			from:    `"it ships Podman 3.4, and brrito needs 4.4"`,
			to:      `true`,
			wantErr: "could not parse recipe.toml",
		},
		{
			name:    "every_release",
			from:    testUnsupported,
			to:      everyRelease.String(),
			wantErr: "unsupported names every release brrito supports, which leaves the recipe nowhere to install",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := withUnsupported(t)
			require.Contains(t, files["recipe.toml"], tt.from, "the test recipe changed and this case no longer breaks it")

			files["recipe.toml"] = strings.Replace(files["recipe.toml"], tt.from, tt.to, 1)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
