package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testApt = `[apt]
packages = ["libsqlite3-0", "ca-certificates"]

[apt.release]
debian-12      = ["libicu72"]
debian-13      = ["libicu76"]
"ubuntu-22.04" = ["libicu70"]
"ubuntu-24.04" = ["libicu74"]
"ubuntu-26.04" = ["libicu78", "libstdc++6"]

`

// withApt returns the test recipe with apt packages, the ones every release
// has and the ones that differ.
func withApt() map[string]string {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", testApt+"[source]\n", 1)

	return files
}

func TestParse_Apt(t *testing.T) {
	got, err := Parse(toFS(withApt()))
	require.NoError(t, err)

	assert.Equal(t, &Apt{
		Packages: []string{"libsqlite3-0", "ca-certificates"},
		Release: map[string][]string{
			"debian-12":    {"libicu72"},
			"debian-13":    {"libicu76"},
			"ubuntu-22.04": {"libicu70"},
			"ubuntu-24.04": {"libicu74"},
			"ubuntu-26.04": {"libicu78", "libstdc++6"},
		},
	}, got.Apt)

	// The recipe used throughout has none.
	got, err = Parse(toFS(newTestFS()))
	require.NoError(t, err)
	assert.Nil(t, got.Apt)
}

func TestParse_Apt_SameOnEveryRelease(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", "[apt]\npackages = [\"sqlite3\", \"g++\"]\n\n[source]\n", 1)

	// g++ ends in a plus, which apt reads as part of the name when a
	// package has it.
	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, &Apt{Packages: []string{"sqlite3", "g++"}}, got.Apt)
}

// An app that needs nothing but a library named after its version lists it
// per release alone.
func TestParse_Apt_ReleaseOnly(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", strings.Replace(testApt, `packages = ["libsqlite3-0", "ca-certificates"]`+"\n\n", "", 1)+"[source]\n", 1)

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Empty(t, got.Apt.Packages)

	names, err := got.Apt.For("debian-12")
	require.NoError(t, err)
	assert.Equal(t, []string{"libicu72"}, names)
}

func TestParse_Apt_Errors(t *testing.T) {
	tests := []struct {
		name    string
		apt     string
		wantErr string
	}{
		{
			name:    "nothing",
			apt:     "[apt]\n",
			wantErr: "apt lists no packages",
		},
		{
			name:    "upper_case",
			apt:     `[apt]` + "\n" + `packages = ["libICU72"]`,
			wantErr: "apt.packages: invalid package name 'libICU72': must be two or more lowercase letters, digits and + . -, start with a letter or digit, and not end in -",
		},
		{
			// apt would read it as an option.
			name:    "option",
			apt:     `[apt]` + "\n" + `packages = ["--force-yes"]`,
			wantErr: "invalid package name '--force-yes'",
		},
		{
			// A version or an architecture is not part of the name.
			name:    "version",
			apt:     `[apt]` + "\n" + `packages = ["sqlite3=3.40.1-2"]`,
			wantErr: "invalid package name 'sqlite3=3.40.1-2'",
		},
		{
			name:    "architecture",
			apt:     `[apt]` + "\n" + `packages = ["sqlite3:amd64"]`,
			wantErr: "invalid package name 'sqlite3:amd64'",
		},
		{
			name:    "one_character",
			apt:     `[apt]` + "\n" + `packages = ["a"]`,
			wantErr: "invalid package name 'a'",
		},
		{
			// apt would read it as "remove sqlite3".
			name:    "last_dash",
			apt:     `[apt]` + "\n" + `packages = ["sqlite3-"]`,
			wantErr: "invalid package name 'sqlite3-'",
		},
		{
			name:    "release_all_empty",
			apt:     "[apt.release]\ndebian-12 = []\ndebian-13 = []\n\"ubuntu-22.04\" = []\n\"ubuntu-24.04\" = []\n\"ubuntu-26.04\" = []\n",
			wantErr: "apt lists no packages",
		},
		{
			// TOML reads the key as a table ubuntu-24 that holds 04.
			name:    "release_unquoted",
			apt:     strings.Replace(testApt, `"ubuntu-24.04" = ["libicu74"]`, `ubuntu-24.04 = ["libicu74"]`, 1),
			wantErr: "cannot decode TOML table into string",
		},
		{
			name:    "twice",
			apt:     `[apt]` + "\n" + `packages = ["sqlite3", "curl", "sqlite3"]`,
			wantErr: "apt.packages: package 'sqlite3' is listed twice",
		},
		{
			name:    "release_missing",
			apt:     strings.Replace(testApt, `"ubuntu-22.04" = ["libicu70"]`, "", 1),
			wantErr: "apt.release does not name ubuntu-22.04, and has to name every release brrito supports: debian-12, debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04",
		},
		{
			name:    "release_unknown",
			apt:     strings.Replace(testApt, `debian-12      = ["libicu72"]`, "debian-12 = [\"libicu72\"]\ndebian-11 = [\"libicu67\"]", 1),
			wantErr: "apt.release names 'debian-11', which is not a release brrito supports",
		},
		{
			name:    "release_invalid_name",
			apt:     strings.Replace(testApt, `["libicu76"]`, `["libicu_76"]`, 1),
			wantErr: "apt.release debian-13: invalid package name 'libicu_76'",
		},
		{
			name:    "release_repeats_packages",
			apt:     strings.Replace(testApt, `["libicu76"]`, `["libicu76", "libsqlite3-0"]`, 1),
			wantErr: "apt.release debian-13: package 'libsqlite3-0' is listed twice",
		},
		{
			name:    "unknown_key",
			apt:     "[apt]\npackages = [\"sqlite3\"]\nrecommends = true\n",
			wantErr: "unknown key",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newTestFS()
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", tt.apt+"\n[source]\n", 1)

			got, err := Parse(toFS(files))
			assert.Nil(t, got)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestApt_For(t *testing.T) {
	a := &Apt{
		Packages: []string{"libsqlite3-0"},
		Release: map[string][]string{
			"debian-12":    {"libicu72"},
			"ubuntu-24.04": {},
		},
	}

	got, err := a.For("debian-12")
	require.NoError(t, err)
	assert.Equal(t, []string{"libsqlite3-0", "libicu72"}, got)

	got, err = a.For("ubuntu-24.04")
	require.NoError(t, err)
	assert.Equal(t, []string{"libsqlite3-0"}, got)

	_, err = a.For("linuxmint-22")
	assert.EqualError(t, err, "apt packages are listed for debian-12, ubuntu-24.04, and not for this machine's release linuxmint-22")

	// Without names per release, every release gets the same.
	got, err = (&Apt{Packages: []string{"sqlite3"}}).For("linuxmint-22")
	require.NoError(t, err)
	assert.Equal(t, []string{"sqlite3"}, got)
}

// A package that starts a service of its own can name it, for brrito to
// stop where it installs the package.
func TestParse_Apt_Stop(t *testing.T) {
	files := withApt()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", "[apt.stop]\nlibsqlite3-0 = \"sqlite.service\"\nlibicu76 = \"icu7.6.service\"\n\n[source]\n", 1)

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"libsqlite3-0": "sqlite.service", "libicu76": "icu7.6.service"}, got.Apt.Stop)
}

func TestParse_Apt_Stop_Errors(t *testing.T) {
	tests := []struct {
		name    string
		stop    string
		wantErr string
	}{
		{name: "a_package_the_recipe_does_not_list", stop: `nginx = "nginx.service"`, wantErr: "apt.stop names 'nginx', which is no package apt lists"},
		{name: "no_unit", stop: `libicu76 = ""`, wantErr: "apt.stop libicu76: invalid unit ''"},
		{name: "a_timer", stop: `libicu76 = "icu.timer"`, wantErr: "apt.stop libicu76: invalid unit 'icu.timer': must be a .service unit"},
		{name: "a_path", stop: `libicu76 = "../icu.service"`, wantErr: "apt.stop libicu76: invalid unit '../icu.service'"},
		{name: "an_option", stop: `libicu76 = "--all.service"`, wantErr: "apt.stop libicu76: invalid unit '--all.service'"},
		{name: "a_unit_of_brritos", stop: `libicu76 = "brrito-qui.service"`, wantErr: "apt.stop libicu76: unit 'brrito-qui.service' starts with brrito-, which names the units brrito writes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := withApt()
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", "[apt.stop]\n"+tt.stop+"\n\n[source]\n", 1)

			_, err := Parse(toFS(files))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
