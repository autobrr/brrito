package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testLines() *Lock {
	lock := &Lock{}

	for _, version := range []string{"5.10.0", "5.1.2", "5.1.0", "5.0.3", "5.0.3-rc1", "nightly", "4.0.20.3014"} {
		entry := LockVersion{Version: version}

		// The newest of the 5.1 line has no arm64 build.
		for _, arch := range []string{"amd64", "arm64"} {
			if version != "5.1.2" || arch == "amd64" {
				entry.Prebuilt = append(entry.Prebuilt, Artifact{Arch: arch})
			}
		}

		lock.Versions = append(lock.Versions, entry)
	}

	return lock
}

func TestLock_Within(t *testing.T) {
	lock := testLines()

	tests := []struct {
		constraint string
		version    string
		want       bool
	}{
		{"", "5.1.2", true},
		{"latest", "5.1.2", true},
		{"latest", "nightly", true},
		{"5.1.2", "5.1.2", true},
		{"5.1.2", "5.1.0", false},
		{"5.1", "5.1.2", true},
		{"5.1", "5.1.0", true},
		// A line ends at a dot: 5.1 is not the start of 5.10.
		{"5.1", "5.10.0", false},
		{"5.1", "5.0.3", false},
		{"5", "5.10.0", true},
		{"5", "4.0.20.3014", false},
		{"4", "4.0.20.3014", true},
		{"4.0.20", "4.0.20.3014", true},
		{"5.0", "5.0.3-rc1", true},
		// A version the lock lists is itself alone, and takes in no longer
		// one that comes later.
		{"5.0.3", "5.0.3.1", false},
		{"5.0.4", "5.0.4.1", true},
		// A version that is no listed one and no line is within nothing
		// but itself, as the one an instance runs after it left the lock.
		{"5.0.3-rc0", "5.0.3-rc0", true},
		{"nightly", "nightly", true},
		{"night", "nightly", false},
		{"5.", "5.1.2", false},
		{".5", "5.1.2", false},
		{"5..1", "5.1.2", false},
		{"v5", "5.1.2", false},
		{"Latest", "5.1.2", false},
	}
	for _, tt := range tests {
		t.Run(tt.constraint+"_"+tt.version, func(t *testing.T) {
			assert.Equal(t, tt.want, lock.Within(tt.constraint, tt.version))
		})
	}
}

func TestLock_NewestWithin(t *testing.T) {
	lock := testLines()

	tests := []struct {
		constraint string
		arch       string
		want       string
	}{
		{"", "amd64", "5.10.0"},
		{"latest", "arm64", "5.10.0"},
		{"5.1", "amd64", "5.1.2"},
		// The newest that has a build, which is not the newest there is.
		{"5.1", "arm64", "5.1.0"},
		{"5.0", "amd64", "5.0.3"},
		{"4", "amd64", "4.0.20.3014"},
		{"5.1.2", "amd64", "5.1.2"},
		{"5.1.2", "arm64", ""},
		{"6", "amd64", ""},
		{"nightly", "amd64", "nightly"},
	}
	for _, tt := range tests {
		t.Run(tt.constraint+"_"+tt.arch, func(t *testing.T) {
			got, ok := lock.NewestWithin(tt.constraint, SourcePrebuilt, tt.arch, nil)
			assert.Equal(t, tt.want != "", ok)
			assert.Equal(t, tt.want, got.Version)
		})
	}

	assert.True(t, lock.Lists("5.1.2"), "a version it lists, whatever it is built for")
	assert.True(t, lock.Lists("5.1"))
	assert.False(t, lock.Lists("6"))
}

func TestLock_Newer(t *testing.T) {
	lock := testLines()

	tests := []struct {
		a, b string
		want bool
	}{
		{"5.1.2", "5.1.0", true},
		{"5.1.0", "5.1.2", false},
		{"5.1.2", "5.1.2", false},
		// By the numbers and not by the letters.
		{"5.10.0", "5.9.0", true},
		{"5.1", "5.1.0", false},
		{"5.1.0", "5.1", true},
		// Numbers the lock does not list still compare.
		{"6.0.0", "5.10.0", true},
		{"5.10.0", "6.0.0", false},
		// A version that is more than numbers goes by its place in the lock.
		{"5.0.3", "5.0.3-rc1", true},
		{"5.0.3-rc1", "5.0.3", false},
		{"5.10.0", "nightly", true},
		{"nightly", "4.0.20.3014", true},
		// The numbers a version starts with say enough when they differ,
		// listed or not.
		{"5.10.0", "6.0.0-beta", false},
		{"v6.0.0", "v5.10.0", true},
		{"v5.10.0", "6.0.0", false},
		{"6.0.0-beta", "5.10.0", true},
		{"5.1.0-rc1", "5.0.3", true},
		{"5.0.3", "5.1.0-rc1", false},
		{"5.0.3", "5.0.2-rc1", true},
		// With the same numbers, a version the lock does not list is not
		// known to be newer or older.
		{"5.0.3", "5.0.3-rc0", false},
		{"5.0.3-rc0", "5.0.3", false},
		{"nightly", "weekly", false},
		{"5.10.0", "weekly", false},
	}
	for _, tt := range tests {
		t.Run(tt.a+"_"+tt.b, func(t *testing.T) {
			assert.Equal(t, tt.want, lock.Newer(tt.a, tt.b))
		})
	}
}

func TestParse_Data(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] += `
[data]
files = ["{{config_dir}}/autobrr.db", "{{config_dir}}/autobrr.db-wal"]
`

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, []string{"{{config_dir}}/autobrr.db", "{{config_dir}}/autobrr.db-wal"}, got.Data.Files)

	got, err = Parse(toFS(newTestFS()))
	require.NoError(t, err)
	assert.Nil(t, got.Data)
}

func TestParse_Data_Errors(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr string
	}{
		{
			name:    "no_files",
			data:    "[data]\n",
			wantErr: "invalid recipe autobrr: data names no files",
		},
		{
			name:    "outside_the_config_directory",
			data:    "[data]\nfiles = [\"/etc/passwd\"]\n",
			wantErr: "data file '/etc/passwd': path must start with {{config_dir}}",
		},
		{
			name:    "leaves_the_config_directory",
			data:    "[data]\nfiles = [\"{{config_dir}}/../x.db\"]\n",
			wantErr: "data file '{{config_dir}}/../x.db': path must be a plain path below {{config_dir}}",
		},
		{
			name:    "the_config_directory",
			data:    "[data]\nfiles = [\"{{config_dir}}\"]\n",
			wantErr: "data file '{{config_dir}}' is the config directory itself",
		},
		{
			name:    "twice",
			data:    "[data]\nfiles = [\"{{config_dir}}/a.db\", \"{{config_dir}}/a.db\"]\n",
			wantErr: "data file '{{config_dir}}/a.db' is named twice",
		},
		{
			name:    "a_dir_of_the_recipe",
			data:    "[data]\nfiles = [\"{{config_dir}}/logs\"]\n",
			wantErr: "data file '{{config_dir}}/logs' is a dir of the recipe",
		},
		{
			name:    "unknown_key",
			data:    "[data]\ndirs = [\"{{config_dir}}/logs\"]\n",
			wantErr: "dirs",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newTestFS()
			files["recipe.toml"] += "\n" + tt.data

			_, err := Parse(toFS(files))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}

	// A version that is the word for the newest could never be asked for.
	files := newTestFS()
	files["versions.lock"] = strings.Replace(files["versions.lock"], `version = "1.91.0"`, `version = "latest"`, 1)

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "invalid version 'latest': the word stands for the newest version")
}

// An app from a package has its version changed by apt, with no brrito around
// to copy anything first.
func TestParse_Data_Package(t *testing.T) {
	files := newPackageFS()
	files["recipe.toml"] += "\n[data]\nfiles = [\"{{config_dir}}/nginx.db\"]\n"

	_, err := Parse(toFS(files))
	require.ErrorContains(t, err, "data is for an app brrito changes the version of, and apt changes this one's")
}
