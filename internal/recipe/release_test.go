package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRelease = `[release]
debian-12      = { php = "8.2", libicu = "72" }
debian-13      = { php = "8.4", libicu = "76" }
"ubuntu-22.04" = { php = "8.1", libicu = "70" }
"ubuntu-24.04" = { php = "8.3", libicu = "74" }
"ubuntu-26.04" = { php = "8.5", libicu = "78" }

`

// withRelease returns the test recipe with values per release, and edits
// made to its recipe.toml after that.
func withRelease(t *testing.T, edits ...string) map[string]string {
	t.Helper()

	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", testRelease+"[source]\n", 1)

	for n := 0; n+1 < len(edits); n += 2 {
		require.Contains(t, files["recipe.toml"], edits[n], "the test recipe changed and this case no longer breaks it")

		files["recipe.toml"] = strings.Replace(files["recipe.toml"], edits[n], edits[n+1], 1)
	}

	return files
}

func TestParse_Release(t *testing.T) {
	got, err := Parse(toFS(withRelease(t)))
	require.NoError(t, err)

	assert.Equal(t, map[string]string{"php": "8.4", "libicu": "76"}, got.Release["debian-13"])
	assert.Len(t, got.Release, len(Releases))

	// Every release sets the same names, so the variables are the same on
	// each, and follow the recipe's others.
	assert.Equal(t, []string{
		"instance", "owner", "home", "config_dir", "bin", "files", "version",
		"inputs.api_key", "inputs.host", "inputs.port",
		"release.libicu", "release.php",
	}, got.Variables())

	values, err := got.ReleaseValues("ubuntu-24.04")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"php": "8.3", "libicu": "74"}, values)

	// A machine on a release brrito does not know yet.
	_, err = got.ReleaseValues("debian-14")
	require.EqualError(t, err, "release values are set for debian-12, debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, and not for this machine's release debian-14")

	// The recipe used throughout sets none, and has none on any release.
	got, err = Parse(toFS(newTestFS()))
	require.NoError(t, err)
	assert.Empty(t, got.Release)

	values, err = got.ReleaseValues("debian-14")
	require.NoError(t, err)
	assert.Empty(t, values)
}

// A value goes where any other variable does: the service, its environment,
// a path and a file, where it needs no quotes.
func TestParse_Release_Used(t *testing.T) {
	files := withRelease(t,
		`exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "/usr/sbin/php-fpm{{release.php}} --nodaemonize --fpm-config {{config_dir}}/fpm.conf"`,
		`AUTOBRR__HOST = "{{inputs.host}}"`, `AUTOBRR__HOST = "{{inputs.host}}"`+"\n"+`PHP_VERSION   = "{{ release.php }}"`,
		`path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/php{{release.php}}"`,
	)
	files["templates/config.toml"] += "icu = {{release.libicu}}\n"

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, "/usr/sbin/php-fpm{{release.php}} --nodaemonize --fpm-config {{config_dir}}/fpm.conf", got.Service.Exec)

	rendered, err := Render(got.Service.Exec, map[string]string{VarConfigDir: "/home/ze0s/.config/autobrr", VarRelease("php"): "8.4"})
	require.NoError(t, err)
	assert.Equal(t, "/usr/sbin/php-fpm8.4 --nodaemonize --fpm-config /home/ze0s/.config/autobrr/fpm.conf", rendered)
}

func TestParse_Release_Errors(t *testing.T) {
	tests := []struct {
		name    string
		edits   []string
		wantErr string
	}{
		{
			name:    "a_release_left_out",
			edits:   []string{`"ubuntu-26.04" = { php = "8.5", libicu = "78" }` + "\n", ""},
			wantErr: "release does not name ubuntu-26.04, and has to name every release brrito supports: debian-12, debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04",
		},
		{
			name:    "a_release_brrito_does_not_support",
			edits:   []string{"[source]\n", "[release.debian-11]\nphp = \"7.4\"\nlibicu = \"67\"\n\n[source]\n"},
			wantErr: "release names 'debian-11', which is not a release brrito supports",
		},
		{
			name:    "a_key_read_as_two_tables",
			edits:   []string{`"ubuntu-24.04" =`, `ubuntu-24.04 =`},
			wantErr: "could not parse recipe.toml",
		},
		{
			name:    "a_value_one_release_lacks",
			edits:   []string{`{ php = "8.3", libicu = "74" }`, `{ php = "8.3" }`},
			wantErr: "release ubuntu-24.04 does not set 'libicu', which debian-12 does: every release sets the same values",
		},
		{
			name:    "a_value_one_release_adds",
			edits:   []string{`{ php = "8.3", libicu = "74" }`, `{ php = "8.3", libicu = "74", python = "3.12" }`},
			wantErr: "release ubuntu-24.04 sets 'python', which debian-12 does not: every release sets the same values",
		},
		{
			name:    "no_value_at_all",
			edits:   []string{testRelease, "[release]\ndebian-12 = {}\ndebian-13 = {}\n\"ubuntu-22.04\" = {}\n\"ubuntu-24.04\" = {}\n\"ubuntu-26.04\" = {}\n\n"},
			wantErr: "release debian-12 sets no value",
		},
		{
			name:    "a_name_no_template_can_use",
			edits:   []string{testRelease, strings.ReplaceAll(testRelease, "php =", "PHP-Version =")},
			wantErr: "release debian-12 sets 'PHP-Version', which is no name a template can use",
		},
		{
			name:    "an_empty_value",
			edits:   []string{`{ php = "8.4", libicu = "76" }`, `{ php = "", libicu = "76" }`},
			wantErr: "release debian-13 sets php to '': a value is a version or a part of a name",
		},
		{
			name:    "a_value_with_a_space",
			edits:   []string{`{ php = "8.4", libicu = "76" }`, `{ php = "8.4 --daemonize", libicu = "76" }`},
			wantErr: "release debian-13 sets php to '8.4 --daemonize': a value is a version or a part of a name",
		},
		{
			name:    "a_value_that_reads_as_an_option",
			edits:   []string{`{ php = "8.4", libicu = "76" }`, `{ php = "-8.4", libicu = "76" }`},
			wantErr: "release debian-13 sets php to '-8.4': a value is a version or a part of a name",
		},
		{
			name:    "a_value_that_is_a_way_up",
			edits:   []string{`{ php = "8.4", libicu = "76" }`, `{ php = "8..4", libicu = "76" }`},
			wantErr: "release debian-13 sets php to '8..4'",
		},
		{
			name:    "a_value_with_a_path",
			edits:   []string{`{ php = "8.4", libicu = "76" }`, `{ php = "../../bin/sh", libicu = "76" }`},
			wantErr: "release debian-13 sets php to '../../bin/sh'",
		},
		{
			name:    "a_value_with_a_variable",
			edits:   []string{`{ php = "8.4", libicu = "76" }`, `{ php = "{{inputs.host}}", libicu = "76" }`},
			wantErr: "release debian-13 sets php to '{{inputs.host}}'",
		},
		{
			name:    "a_value_the_recipe_does_not_set",
			edits:   []string{`exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr{{release.python}}"`},
			wantErr: "service exec: unknown variable 'release.python'",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(toFS(withRelease(t, tt.edits...)))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}

	// A recipe that sets no value has no such variable.
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr{{release.php}}"`, 1)

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "service exec: unknown variable 'release.php'")
}
