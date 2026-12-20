package recipe

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/secret"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRecipe = `schema      = 1
name        = "autobrr"
description = "Download automation for torrents and usenet"
homepage    = "https://autobrr.com"

[inputs.host]
type        = "string"
description = "Address the web UI listens on"
default     = "127.0.0.1"

[inputs.port]
type        = "port"
description = "Port the web UI listens on"
default     = 7474

[inputs.api_key]
type = "string"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["autobrr", "autobrrctl"]

[[dir]]
path = "{{config_dir}}"
perm = "0700"

[[dir]]
path = "{{config_dir}}/logs"

[[file]]
path     = "{{config_dir}}/config.toml"
template = "templates/config.toml"
mode     = "seed"
perm     = "0600"

[service]
exec = "{{bin}}/autobrr --config={{config_dir}}"

[service.env]
AUTOBRR__HOST = "{{inputs.host}}"
AUTOBRR__PORT = "{{inputs.port}}"

[health]
` + testHealth

// testHealth is how the test recipe asks its app.
const testHealth = `http = "/api/healthz/liveness"
port = "{{inputs.port}}"
`

const testLock = `schema = 1

[[version]]
version = "1.92.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/autobrr_1.92.0_linux_x86_64.tar.gz"
sha256 = "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420"

[[version.prebuilt]]
arch   = "arm64"
url    = "https://example.com/autobrr_1.92.0_linux_arm64.tar.gz"
sha256 = "fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481"

[[version]]
version = "1.91.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/autobrr_1.91.0_linux_x86_64.tar.gz"
sha256 = "0000000000000000000000000000000000000000000000000000000000000000"
`

const testTemplate = `host = "{{inputs.host}}"
port = {{inputs.port}}
`

// newTestFS returns a valid recipe directory. A test breaks one thing in it.
func newTestFS() map[string]string {
	return map[string]string{
		"recipe.toml":           testRecipe,
		"versions.lock":         testLock,
		"templates/config.toml": testTemplate,
	}
}

func toFS(files map[string]string) fs.FS {
	fsys := make(fstest.MapFS, len(files))
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}

	return fsys
}

// A recipe whose first version is yet to be pinned is read as Parse reads
// one, with an empty lock, and its recipe.toml is held to the same rules.
func TestParseUnlocked(t *testing.T) {
	files := newTestFS()
	delete(files, "versions.lock")

	_, err := Parse(toFS(files))
	require.Error(t, err)

	got, err := ParseUnlocked(toFS(files))
	require.NoError(t, err)
	assert.Equal(t, "autobrr", got.Name)
	assert.Equal(t, &Lock{Schema: LockSchemaVersion}, got.Lock)

	files["recipe.toml"] += "\nunknown = 1\n"
	_, err = ParseUnlocked(toFS(files))
	require.Error(t, err)
}

func TestParse(t *testing.T) {
	got, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)

	assert.Equal(t, "autobrr", got.Name)
	assert.Equal(t, "Download automation for torrents and usenet", got.Description)
	assert.Equal(t, "https://autobrr.com", got.Homepage)

	assert.Equal(t, map[string]Input{
		"host":    {Type: InputTypeString, Description: "Address the web UI listens on", Default: "127.0.0.1"},
		"port":    {Type: InputTypePort, Description: "Port the web UI listens on", Default: int64(7474)},
		"api_key": {Type: InputTypeString},
	}, got.Inputs)

	// A recipe that names no format has a tar.gz.
	assert.Equal(t, Source{Default: "prebuilt", Prebuilt: &Prebuilt{Format: FormatTarGz, Bins: []string{"autobrr", "autobrrctl"}}}, got.Source)
	assert.Equal(t, []Dir{{Path: "{{config_dir}}", Perm: Perm{mode: 0o700, set: true}}, {Path: "{{config_dir}}/logs"}}, got.Dirs)
	assert.Equal(t, []File{{Path: "{{config_dir}}/config.toml", Template: "templates/config.toml", Format: FileFormatTOML, Mode: FileModeSeed, Perm: Perm{mode: 0o600, set: true}}}, got.Files)
	assert.Equal(t, &Service{
		Exec: "{{bin}}/autobrr --config={{config_dir}}",
		Env:  map[string]string{"AUTOBRR__HOST": "{{inputs.host}}", "AUTOBRR__PORT": "{{inputs.port}}"},
	}, got.Service)
	assert.Equal(t, &Health{HTTP: "/api/healthz/liveness", Port: "{{inputs.port}}"}, got.Health)
	assert.Equal(t, map[string]string{"templates/config.toml": testTemplate}, got.Templates)

	require.Len(t, got.Lock.Versions, 2)
	assert.Equal(t, "1.92.0", got.Lock.Versions[0].Version)
	assert.Equal(t, []Artifact{
		{
			Arch:   "amd64",
			URL:    "https://example.com/autobrr_1.92.0_linux_x86_64.tar.gz",
			SHA256: "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420",
		},
		{
			Arch:   "arm64",
			URL:    "https://example.com/autobrr_1.92.0_linux_arm64.tar.gz",
			SHA256: "fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481",
		},
	}, got.Lock.Versions[0].Prebuilt)

	assert.Equal(t, []string{
		"instance", "owner", "home", "config_dir", "bin", "files", "version",
		"inputs.api_key", "inputs.host", "inputs.port",
	}, got.Variables())
}

func TestParse_Minimal(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = `schema      = 1
name        = "tool"
description = "A program with no service and no config"

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["bin/tool"]
`
	delete(files, "templates/config.toml")

	got, err := Parse(toFS(files))
	require.NoError(t, err)
	assert.Nil(t, got.Service)
	assert.Nil(t, got.Health)
	assert.Empty(t, got.Files)
}

// secondFile returns a [[file]] table for path, to put in front of [service].
func secondFile(path string) string {
	return "[[file]]\npath = \"" + path + "\"\ntemplate = \"templates/config.toml\"\nmode = \"managed\"\n\n"
}

func TestParse_Errors(t *testing.T) {
	// replace swaps one piece of text in one file of the valid recipe.
	replace := func(file, from, to string) func(t *testing.T, files map[string]string) {
		return func(t *testing.T, files map[string]string) {
			t.Helper()

			require.Contains(t, files[file], from, "the test recipe changed and this case no longer breaks it")

			files[file] = strings.Replace(files[file], from, to, 1)
		}
	}

	tests := []struct {
		name    string
		edit    func(t *testing.T, files map[string]string)
		wantErr string
	}{
		{
			name:    "no_recipe_file",
			edit:    func(_ *testing.T, files map[string]string) { delete(files, "recipe.toml") },
			wantErr: "could not read recipe.toml",
		},
		{
			name:    "no_lock_file",
			edit:    func(_ *testing.T, files map[string]string) { delete(files, "versions.lock") },
			wantErr: "invalid recipe autobrr: could not read versions.lock",
		},
		{
			name:    "not_toml",
			edit:    replace("recipe.toml", `name        = "autobrr"`, `name = `),
			wantErr: "could not parse recipe.toml",
		},
		{
			name:    "unknown_key",
			edit:    replace("recipe.toml", `homepage    =`, `homepge =`),
			wantErr: "could not parse recipe.toml: unknown key",
		},
		{
			name:    "unknown_key_in_table",
			edit:    replace("recipe.toml", `exec = "{{bin}}/autobrr --config={{config_dir}}"`, "exec = \"{{bin}}/autobrr\"\nuser = \"root\""),
			wantErr: "unknown key",
		},
		{
			name:    "wrong_schema",
			edit:    replace("recipe.toml", `schema      = 1`, `schema = 2`),
			wantErr: "recipe.toml has schema 2, and this brrito reads 1",
		},
		{
			// A newer schema has keys this brrito does not know. The schema is
			// what the error has to name, and not the first of those keys.
			name:    "newer_schema_with_a_new_key",
			edit:    replace("recipe.toml", `schema      = 1`, "schema = 2\nlicense = \"GPL-2.0\""),
			wantErr: "recipe.toml has schema 2, and this brrito reads 1",
		},
		{
			name:    "no_schema",
			edit:    replace("recipe.toml", `schema      = 1`, ``),
			wantErr: "recipe.toml has schema 0, and this brrito reads 1",
		},
		{
			name:    "schema_is_not_a_number",
			edit:    replace("recipe.toml", `schema      = 1`, `schema = "1"`),
			wantErr: "could not parse recipe.toml",
		},
		{
			name:    "invalid_name",
			edit:    replace("recipe.toml", `name        = "autobrr"`, `name = "Auto Brr"`),
			wantErr: "invalid name 'Auto Brr'",
		},
		{
			name:    "no_description",
			edit:    replace("recipe.toml", `description = "Download automation for torrents and usenet"`, ``),
			wantErr: "description must be one line and not empty",
		},
		{
			name:    "description_of_spaces",
			edit:    replace("recipe.toml", `description = "Download automation for torrents and usenet"`, `description = "   "`),
			wantErr: "description must be one line and not empty",
		},
		{
			name:    "description_of_two_lines",
			edit:    replace("recipe.toml", `description = "Download automation for torrents and usenet"`, `description = "Download automation\nfor torrents"`),
			wantErr: "description must be one line and not empty",
		},
		{
			name:    "homepage_is_not_a_web_page",
			edit:    replace("recipe.toml", `homepage    = "https://autobrr.com"`, `homepage = "javascript:alert(1)"`),
			wantErr: "homepage 'javascript:alert(1)' is not an http or https url",
		},
		{
			name:    "homepage_is_not_http",
			edit:    replace("recipe.toml", `homepage    = "https://autobrr.com"`, `homepage = "ftp://autobrr.com/"`),
			wantErr: "homepage 'ftp://autobrr.com/' is not an http or https url",
		},
		{
			name:    "homepage_without_host",
			edit:    replace("recipe.toml", `homepage    = "https://autobrr.com"`, `homepage = "https:///docs"`),
			wantErr: "homepage 'https:///docs' is not an http or https url",
		},
		{
			name:    "invalid_input_name",
			edit:    replace("recipe.toml", `[inputs.api_key]`, `[inputs.API-key]`),
			wantErr: "invalid input name 'API-key'",
		},
		{
			name:    "unknown_input_type",
			edit:    replace("recipe.toml", "[inputs.api_key]\ntype = \"string\"", "[inputs.api_key]\ntype = \"password\""),
			wantErr: "input api_key: unknown type 'password': must be string, port or instance",
		},
		{
			name:    "port_default_out_of_range",
			edit:    replace("recipe.toml", `default     = 7474`, `default = 70000`),
			wantErr: "input port: default '70000' is not a port between 1024 and 65535",
		},
		{
			name:    "port_default_is_zero",
			edit:    replace("recipe.toml", `default     = 7474`, `default = 0`),
			wantErr: "input port: default '0' is not a port between 1024 and 65535",
		},
		{
			name:    "port_default_needs_root",
			edit:    replace("recipe.toml", `default     = 7474`, `default = 80`),
			wantErr: "input port: default '80' is not a port between 1024 and 65535",
		},
		{
			name:    "port_default_not_a_number",
			edit:    replace("recipe.toml", `default     = 7474`, `default = "auto"`),
			wantErr: "input port: default 'auto' is not a port",
		},
		{
			name:    "string_default_with_a_line_break",
			edit:    replace("recipe.toml", `default     = "127.0.0.1"`, `default = "127.0.0.1\nx"`),
			wantErr: "input host: invalid default: value has a control character, such as a line break or a tab, at byte 9",
		},
		{
			name:    "string_default_is_a_number",
			edit:    replace("recipe.toml", `default     = "127.0.0.1"`, `default = 1`),
			wantErr: "input host: default of a string input must be a string",
		},
		{
			name:    "default_is_a_bool",
			edit:    replace("recipe.toml", `default     = "127.0.0.1"`, `default = true`),
			wantErr: "input host: default must be a string or a whole number",
		},
		{
			name:    "no_source",
			edit:    replace("recipe.toml", "[source.prebuilt]\nbins = [\"autobrr\", \"autobrrctl\"]", ``),
			wantErr: "source has no kind",
		},
		{
			name:    "unknown_source_default",
			edit:    replace("recipe.toml", `default = "prebuilt"`, `default = "build"`),
			wantErr: "source default 'build' is not a kind this recipe declares",
		},
		{
			name:    "no_bins",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = []`),
			wantErr: "source.prebuilt lists no bins",
		},
		{
			name:    "bin_escapes_the_download",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = ["../autobrr"]`),
			wantErr: "source.prebuilt bin '../autobrr' must be a plain path relative to the download",
		},
		{
			name:    "bin_is_absolute",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = ["/usr/bin/autobrr"]`),
			wantErr: "must be a plain path relative to the download",
		},
		{
			name:    "bin_is_not_clean",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = ["bin/../autobrr"]`),
			wantErr: "source.prebuilt bin 'bin/../autobrr' must be a plain path relative to the download",
		},
		{
			name:    "bin_starts_with_a_dot",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = ["./autobrr"]`),
			wantErr: "source.prebuilt bin './autobrr' must be a plain path relative to the download",
		},
		{
			name:    "bin_is_the_download_itself",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = ["."]`),
			wantErr: "source.prebuilt bin '.' must be a plain path relative to the download",
		},
		{
			name:    "bin_is_empty",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = [""]`),
			wantErr: "source.prebuilt bin '' must be a plain path relative to the download",
		},
		{
			name:    "bin_listed_twice",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = ["autobrr", "autobrr"]`),
			wantErr: "source.prebuilt bins 'autobrr' and 'autobrr' have the same file name",
		},
		{
			name:    "bins_with_the_same_file_name",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = ["autobrr", "tools/autobrr"]`),
			wantErr: "source.prebuilt bins 'autobrr' and 'tools/autobrr' have the same file name",
		},
		{
			name:    "dir_hardcodes_a_path",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "/var/log/autobrr"`),
			wantErr: "dir '/var/log/autobrr': path must start with {{config_dir}}",
		},
		{
			name:    "dir_escapes_the_config_dir",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/../logs"`),
			wantErr: "path must be a plain path below {{config_dir}}",
		},
		{
			name:    "dir_runs_into_the_variable",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}logs"`),
			wantErr: "path must be a plain path below {{config_dir}}",
		},
		{
			name:    "dir_with_a_trailing_slash",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/"`),
			wantErr: "dir '{{config_dir}}/': path must be a plain path below {{config_dir}}",
		},
		{
			name:    "dir_with_two_slashes",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}//logs"`),
			wantErr: "path must be a plain path below {{config_dir}}",
		},
		{
			name:    "dir_with_a_dot",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/./logs"`),
			wantErr: "path must be a plain path below {{config_dir}}",
		},
		{
			name:    "dir_below_a_file",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/config.toml/logs"`),
			wantErr: "'{{config_dir}}/config.toml/logs' is below '{{config_dir}}/config.toml', which is a file",
		},
		{
			name:    "dir_declared_twice",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}"`),
			wantErr: "dir '{{config_dir}}' is declared twice",
		},
		{
			name:    "invalid_perm",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = "700"`),
			wantErr: `invalid permission '700': must be four octal digits in quotes, such as "0640"`,
		},
		{
			name:    "perm_of_three_digits",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = "070"`),
			wantErr: "invalid permission '070'",
		},
		{
			name:    "perm_of_five_digits",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = "00700"`),
			wantErr: "invalid permission '00700'",
		},
		{
			name:    "perm_is_not_octal",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = "0780"`),
			wantErr: "invalid permission '0780'",
		},
		{
			// Read as a number, 700 would be mode 1274.
			name:    "perm_without_quotes",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = 700`),
			wantErr: "invalid permission '700'",
		},
		{
			name:    "perm_as_an_octal_number",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = 0o700`),
			wantErr: "invalid permission '0o700'",
		},
		{
			// 2541 is 4755 in octal: setuid, if a number were taken as it is.
			name:    "perm_as_a_number_with_setuid",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = 2541`),
			wantErr: "invalid permission '2541'",
		},
		{
			name:    "perm_with_setuid",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = "4755"`),
			wantErr: "invalid permission '4755'",
		},
		{
			name:    "file_hardcodes_a_path",
			edit:    replace("recipe.toml", `path     = "{{config_dir}}/config.toml"`, `path = "/etc/autobrr/config.toml"`),
			wantErr: "file '/etc/autobrr/config.toml': path must start with {{config_dir}}",
		},
		{
			name:    "file_uses_unknown_variable",
			edit:    replace("recipe.toml", `path     = "{{config_dir}}/config.toml"`, `path = "{{config_dir}}/{{app}}.toml"`),
			wantErr: "unknown variable 'app'",
		},
		{
			name:    "file_is_the_config_dir",
			edit:    replace("recipe.toml", `path     = "{{config_dir}}/config.toml"`, `path = "{{config_dir}}"`),
			wantErr: "file '{{config_dir}}' is the config directory itself",
		},
		{
			name:    "file_where_a_dir_is",
			edit:    replace("recipe.toml", `path     = "{{config_dir}}/config.toml"`, "path = \"{{config_dir}}/logs\"\nformat = \"toml\""),
			wantErr: "'{{config_dir}}/logs' is declared as a dir and as a file",
		},
		{
			name:    "file_declared_twice",
			edit:    replace("recipe.toml", "[service]\n", secondFile("{{config_dir}}/config.toml")+"[service]\n"),
			wantErr: "file '{{config_dir}}/config.toml' is declared twice",
		},
		{
			name:    "file_below_a_file",
			edit:    replace("recipe.toml", "[service]\n", secondFile("{{config_dir}}/config.toml/extra.toml")+"[service]\n"),
			wantErr: "'{{config_dir}}/config.toml/extra.toml' is below '{{config_dir}}/config.toml', which is a file",
		},
		{
			name:    "file_mode_missing",
			edit:    replace("recipe.toml", `mode     = "seed"`, ``),
			wantErr: "has mode '': must be seed or managed",
		},
		{
			name:    "file_mode_unknown",
			edit:    replace("recipe.toml", `mode     = "seed"`, `mode = "once"`),
			wantErr: "has mode 'once': must be seed or managed",
		},
		{
			name:    "file_without_template",
			edit:    replace("recipe.toml", `template = "templates/config.toml"`, ``),
			wantErr: "file '{{config_dir}}/config.toml' has no template",
		},
		{
			name:    "template_missing",
			edit:    func(_ *testing.T, files map[string]string) { delete(files, "templates/config.toml") },
			wantErr: "could not read template of file '{{config_dir}}/config.toml'",
		},
		{
			name:    "template_outside_the_recipe",
			edit:    replace("recipe.toml", `template = "templates/config.toml"`, `template = "../autobrr/templates/config.toml"`),
			wantErr: "could not read template of file",
		},
		{
			name:    "template_uses_unknown_variable",
			edit:    replace("templates/config.toml", `{{inputs.host}}`, `{{inputs.hostname}}`),
			wantErr: "template templates/config.toml: unknown variable 'inputs.hostname'",
		},
		{
			name:    "template_uses_a_condition",
			edit:    replace("templates/config.toml", `{{inputs.host}}`, `{{ if inputs.host }}`),
			wantErr: "template templates/config.toml: unsupported template expression",
		},
		{
			name: "file_without_a_format",
			edit: func(t *testing.T, files map[string]string) {
				t.Helper()
				replace("recipe.toml", `path     = "{{config_dir}}/config.toml"`, `path = "{{config_dir}}/app.conf"`)(t, files)
			},
			wantErr: "file '{{config_dir}}/app.conf' needs a format, since brrito takes one only from .toml, .xml and .json: toml, xml, qt-ini, json or text",
		},
		{
			name:    "file_with_an_unknown_format",
			edit:    replace("recipe.toml", `mode     = "seed"`, "format = \"yaml\"\nmode = \"seed\""),
			wantErr: "file '{{config_dir}}/config.toml' has format 'yaml': must be toml, xml, qt-ini, json or text",
		},
		{
			// brrito has no escape for a syntax it does not know.
			name:    "file_of_text_with_a_value",
			edit:    replace("recipe.toml", `mode     = "seed"`, "format = \"text\"\nmode = \"seed\""),
			wantErr: "file '{{config_dir}}/config.toml' has format text, which takes no value, and its template uses {{inputs.host}}",
		},
		{
			name:    "template_value_outside_quotes",
			edit:    replace("templates/config.toml", `"{{inputs.host}}"`, `{{inputs.host}}`),
			wantErr: "template templates/config.toml: line 1: {{inputs.host}} can hold any text, so it has to stand between double quotes",
		},
		{
			// A format the recipe names wins over the extension. A line that
			// starts with # is a comment in TOML and not in QSettings.
			name: "format_named_over_the_extension",
			edit: func(t *testing.T, files map[string]string) {
				t.Helper()
				replace("recipe.toml", `mode     = "seed"`, "format = \"qt-ini\"\nmode = \"seed\"")(t, files)
				replace("templates/config.toml", `host = "{{inputs.host}}"`, `# {{inputs.host}}`)(t, files)
			},
			wantErr: "template templates/config.toml: line 1: {{inputs.host}} can hold any text",
		},
		{
			name:    "service_without_exec",
			edit:    replace("recipe.toml", `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = " "`),
			wantErr: "service has no exec",
		},
		{
			name:    "service_uses_unknown_variable",
			edit:    replace("recipe.toml", `{{bin}}/autobrr`, `{{bindir}}/autobrr`),
			wantErr: "service exec: unknown variable 'bindir'",
		},
		{
			name:    "service_exec_of_two_lines",
			edit:    replace("recipe.toml", `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr\n--config={{config_dir}}"`),
			wantErr: "service exec must be one line",
		},
		{
			name:    "env_name_invalid",
			edit:    replace("recipe.toml", `AUTOBRR__HOST = `, `AUTOBRR-HOST = `),
			wantErr: "invalid service env name 'AUTOBRR-HOST': must be letters, digits and underscores",
		},
		{
			name:    "env_of_two_lines",
			edit:    replace("recipe.toml", `AUTOBRR__HOST = "{{inputs.host}}"`, `AUTOBRR__HOST = "{{inputs.host}}\nLD_PRELOAD=/tmp/x.so"`),
			wantErr: "service env AUTOBRR__HOST must be one line",
		},
		{
			name:    "env_uses_unknown_variable",
			edit:    replace("recipe.toml", `AUTOBRR__PORT = "{{inputs.port}}"`, `AUTOBRR__PORT = "{{inputs.webui_port}}"`),
			wantErr: "service env AUTOBRR__PORT: unknown variable 'inputs.webui_port'",
		},
		{
			name: "health_without_service",
			edit: func(_ *testing.T, files map[string]string) {
				service := files["recipe.toml"][strings.Index(files["recipe.toml"], "[service]"):strings.Index(files["recipe.toml"], "[health]")]
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], service, ``, 1)
			},
			wantErr: "health needs a service to check",
		},
		{
			name:    "health_http_is_a_url",
			edit:    replace("recipe.toml", `http = "/api/healthz/liveness"`, `http = "http://localhost/health"`),
			wantErr: "health http 'http://localhost/health' must be a path that starts with /",
		},
		{
			// The engine does not render the path, so the braces would go
			// into the URL as they are.
			name:    "health_http_uses_a_variable",
			edit:    replace("recipe.toml", `http = "/api/healthz/liveness"`, `http = "/{{instance}}/healthz"`),
			wantErr: "health http '/{{instance}}/healthz' must be a plain path: no variables and no spaces",
		},
		{
			name:    "health_http_with_a_space",
			edit:    replace("recipe.toml", `http = "/api/healthz/liveness"`, `http = "/api/healthz liveness"`),
			wantErr: "must be a plain path: no variables and no spaces",
		},
		{
			name:    "health_without_port",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, ``),
			wantErr: "health has no port",
		},
		{
			name:    "health_port_uses_unknown_input",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "{{inputs.webui_port}}"`),
			wantErr: "health port: unknown variable 'inputs.webui_port'",
		},
		{
			name:    "health_port_is_not_a_number",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "web"`),
			wantErr: "health port 'web' must be a port between 1024 and 65535, or one port input such as {{inputs.port}}",
		},
		{
			name:    "health_port_needs_root",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "80"`),
			wantErr: "health port '80' must be a port between 1024 and 65535",
		},
		{
			name:    "health_port_with_a_sign",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "+7474"`),
			wantErr: "health port '+7474' must be a port between 1024 and 65535",
		},
		{
			name:    "health_port_is_a_string_input",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "{{inputs.host}}"`),
			wantErr: "health port uses input 'host', which is a string and not a port",
		},
		{
			name:    "health_port_is_two_inputs",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "{{inputs.port}}{{inputs.port}}"`),
			wantErr: "health port '{{inputs.port}}{{inputs.port}}' must be a port between",
		},
		{
			name:    "health_port_with_text_around_the_input",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "1{{inputs.port}}"`),
			wantErr: "health port '1{{inputs.port}}' must be a port between",
		},
		{
			name:    "health_port_is_not_an_input",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "{{version}}"`),
			wantErr: "health port '{{version}}' must be a port between",
		},
		{
			name:    "health_socket_beside_http",
			edit:    replace("recipe.toml", `http = "/api/healthz/liveness"`, `socket = "{{config_dir}}/rpc.socket"`),
			wantErr: "health has a socket, and so no http and no port",
		},
		{
			name:    "health_socket_beside_login",
			edit:    replace("recipe.toml", testHealth, "socket = \"{{config_dir}}/rpc.socket\"\nlogin = true\n"),
			wantErr: "health has a socket, and so no login: a 401 is an answer over http",
		},
		{
			name:    "health_socket_outside_the_config_directory",
			edit:    replace("recipe.toml", testHealth, "socket = \"/run/autobrr.socket\"\n"),
			wantErr: "health socket '/run/autobrr.socket': path must start with {{config_dir}}",
		},
		{
			name:    "health_socket_leaves_the_config_directory",
			edit:    replace("recipe.toml", testHealth, "socket = \"{{config_dir}}/../rpc.socket\"\n"),
			wantErr: "health socket '{{config_dir}}/../rpc.socket': path must be a plain path below {{config_dir}}",
		},
		{
			name:    "health_socket_is_the_config_directory",
			edit:    replace("recipe.toml", testHealth, "socket = \"{{config_dir}}\"\n"),
			wantErr: "health socket '{{config_dir}}' is the config directory itself",
		},
		{
			name:    "health_socket_is_a_dir",
			edit:    replace("recipe.toml", testHealth, "socket = \"{{config_dir}}/logs\"\n"),
			wantErr: "health socket '{{config_dir}}/logs' is declared as a dir",
		},
		{
			name:    "health_socket_below_a_file",
			edit:    replace("recipe.toml", testHealth, "socket = \"{{config_dir}}/config.toml/rpc.socket\"\n"),
			wantErr: "health socket '{{config_dir}}/config.toml/rpc.socket' is at or below '{{config_dir}}/config.toml', which is a file",
		},
		{
			name:    "health_socket_above_a_dir",
			edit:    replace("recipe.toml", testHealth, "socket = \"{{config_dir}}/run\"\n\n[[dir]]\npath = \"{{config_dir}}/run/inner\"\n"),
			wantErr: "health socket '{{config_dir}}/run' is above '{{config_dir}}/run/inner', which is a dir",
		},
		{
			name:    "health_socket_timeout_too_short",
			edit:    replace("recipe.toml", testHealth, "socket = \"{{config_dir}}/rpc.socket\"\ntimeout = \"9s\"\n"),
			wantErr: "health timeout '9s' must be between 10s and 1h",
		},
		{
			name:    "health_timeout_too_short",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = \"9s\""),
			wantErr: "health timeout '9s' must be between 10s and 1h",
		},
		{
			name:    "health_timeout_too_long",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = \"61m\""),
			wantErr: "health timeout '61m' must be between 10s and 1h",
		},
		{
			name:    "health_timeout_zero",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = \"0s\""),
			wantErr: "health timeout '0s' must be between 10s and 1h",
		},
		{
			name:    "health_timeout_negative",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = \"-5m\""),
			wantErr: "health timeout '-5m' must be between 10s and 1h",
		},
		{
			name:    "health_timeout_without_a_unit",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = \"300\""),
			wantErr: "invalid duration '300'",
		},
		{
			// Into a time.Duration the decoder would take this as 300ns.
			name:    "health_timeout_as_a_number",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = 300"),
			wantErr: `invalid duration '300': must be a number and a unit in quotes, such as "5m"`,
		},
		{
			name:    "lock_unknown_key",
			edit:    replace("versions.lock", `version = "1.91.0"`, "version = \"1.91.0\"\nchannel = \"stable\""),
			wantErr: "could not parse versions.lock: unknown key",
		},
		{
			name:    "lock_wrong_schema",
			edit:    replace("versions.lock", `schema = 1`, `schema = 3`),
			wantErr: "invalid recipe autobrr: versions.lock has schema 3, and this brrito reads 1",
		},
		{
			name:    "lock_newer_schema_with_a_new_key",
			edit:    replace("versions.lock", `schema = 1`, "schema = 2\nchannel = \"stable\""),
			wantErr: "versions.lock has schema 2, and this brrito reads 1",
		},
		{
			name:    "lock_without_versions",
			edit:    func(_ *testing.T, files map[string]string) { files["versions.lock"] = "schema = 1\n" },
			wantErr: "versions.lock: no versions",
		},
		{
			name:    "lock_version_twice",
			edit:    replace("versions.lock", `version = "1.91.0"`, `version = "1.92.0"`),
			wantErr: "version 1.92.0 is listed twice",
		},
		{
			name:    "lock_version_empty",
			edit:    replace("versions.lock", `version = "1.91.0"`, `version = ""`),
			wantErr: "a version has no version number",
		},
		{
			// The store names a directory after the version.
			name:    "lock_version_is_a_path",
			edit:    replace("versions.lock", `version = "1.91.0"`, `version = "../../etc"`),
			wantErr: "invalid version '../../etc': must be letters, digits and any of . _ + ~ -",
		},
		{
			name:    "lock_version_with_a_space",
			edit:    replace("versions.lock", `version = "1.91.0"`, `version = "1.91.0 beta"`),
			wantErr: "invalid version '1.91.0 beta'",
		},
		{
			// Latest is the first entry, so this lock would install 1.92.0
			// while it has 1.93.0.
			name:    "lock_newest_is_not_first",
			edit:    replace("versions.lock", `version = "1.91.0"`, `version = "1.93.0"`),
			wantErr: "versions.lock: version 1.93.0 is listed below 1.92.0: the newest version goes first",
		},
		{
			name:    "lock_newest_is_not_first_by_number",
			edit:    replace("versions.lock", `version = "1.91.0"`, `version = "1.100.0"`),
			wantErr: "version 1.100.0 is listed below 1.92.0",
		},
		{
			name:    "lock_unknown_arch",
			edit:    replace("versions.lock", `arch   = "arm64"`, `arch   = "riscv64"`),
			wantErr: "version 1.92.0: unknown architecture 'riscv64'",
		},
		{
			name:    "lock_no_arch",
			edit:    replace("versions.lock", `arch   = "arm64"`, ``),
			wantErr: "version 1.92.0: unknown architecture '': must be amd64 or arm64",
		},
		{
			// The engine takes the first match, so the second would never
			// be installed.
			name:    "lock_artifact_twice",
			edit:    replace("versions.lock", `arch   = "arm64"`, `arch   = "amd64"`),
			wantErr: "version 1.92.0: the amd64 artifact is listed twice",
		},
		{
			name:    "format_unknown",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, "format = \"zip\"\nbins = [\"autobrr\", \"autobrrctl\"]"),
			wantErr: "source.prebuilt format 'zip' is not tar.gz, tar.xz or binary",
		},
		{
			// The download becomes the bin, so there is one.
			name:    "format_binary_with_two_bins",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, "format = \"binary\"\nbins = [\"autobrr\", \"autobrrctl\"]"),
			wantErr: "source.prebuilt format binary takes one bin, the file name the download gets",
		},
		{
			name:    "format_binary_with_a_bin_in_a_directory",
			edit:    replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, "format = \"binary\"\nbins = [\"bin/autobrr\"]"),
			wantErr: "source.prebuilt format binary takes one bin",
		},
		{
			// A bare binary with no format in the recipe would fail to
			// unpack at install.
			name:    "lock_url_not_a_tar_gz",
			edit:    replace("versions.lock", `https://example.com/autobrr_1.92.0_linux_arm64.tar.gz`, `https://example.com/arm64-autobrr`),
			wantErr: "version 1.92.0: arm64 url 'https://example.com/arm64-autobrr' is not a .tar.gz or .tgz: set format = \"binary\" in source.prebuilt",
		},
		{
			name:    "lock_variant_the_recipe_lacks",
			edit:    replace("versions.lock", `arch   = "arm64"`, "arch     = \"arm64\"\nvariants = { libtorrent = \"2.1\" }"),
			wantErr: "version 1.92.0: arm64 libtorrent=2.1 artifact: names variant 'libtorrent', which the recipe does not declare",
		},
		{
			name:    "lock_http_url",
			edit:    replace("versions.lock", `https://example.com/autobrr_1.92.0_linux_arm64.tar.gz`, `http://example.com/autobrr.tar.gz`),
			wantErr: "version 1.92.0: arm64 url 'http://example.com/autobrr.tar.gz' is not an https url",
		},
		{
			name:    "lock_url_without_host",
			edit:    replace("versions.lock", `https://example.com/autobrr_1.92.0_linux_arm64.tar.gz`, `https:///autobrr.tar.gz`),
			wantErr: "version 1.92.0: arm64 url 'https:///autobrr.tar.gz' is not an https url",
		},
		{
			name:    "lock_url_without_file",
			edit:    replace("versions.lock", `https://example.com/autobrr_1.92.0_linux_arm64.tar.gz`, `https://example.com/`),
			wantErr: "version 1.92.0: arm64 url 'https://example.com/' names no file",
		},
		{
			name:    "lock_url_with_a_password",
			edit:    replace("versions.lock", `https://example.com/autobrr_1.92.0_linux_arm64.tar.gz`, `https://bot:hunter2@example.com/autobrr.tar.gz`),
			wantErr: "version 1.92.0: arm64 url must not hold a user or a password",
		},
		{
			name:    "lock_short_sha256",
			edit:    replace("versions.lock", `fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481`, `fed99e4d`),
			wantErr: "version 1.92.0: arm64 sha256 must be 64 lowercase hex characters",
		},
		{
			name:    "lock_uppercase_sha256",
			edit:    replace("versions.lock", `fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481`, `FED99E4D4C6D6F9C8F20EFA25C6249C666FA7A9567E06366F15E2F3D47D3A481`),
			wantErr: "arm64 sha256 must be 64 lowercase hex characters",
		},
		{
			name: "lock_version_without_artifact",
			edit: func(_ *testing.T, files map[string]string) {
				files["versions.lock"] = "schema = 1\n\n[[version]]\nversion = \"1.92.0\"\n"
			},
			wantErr: "version 1.92.0 has no prebuilt artifact",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newTestFS()
			tt.edit(t, files)

			got, err := Parse(toFS(files))
			assert.Nil(t, got)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// What a recipe may still do, next to the cases above that it may not.
func TestParse_Accepts(t *testing.T) {
	replace := func(file, from, to string) func(files map[string]string) {
		return func(files map[string]string) {
			files[file] = strings.Replace(files[file], from, to, 1)
		}
	}

	tests := []struct {
		name string
		edit func(files map[string]string)
	}{
		{
			name: "health_port_as_a_number",
			edit: replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "7474"`),
		},
		{
			name: "health_http_with_a_query",
			edit: replace("recipe.toml", `http = "/api/healthz/liveness"`, `http = "/ping/?format=json"`),
		},
		{
			name: "health_timeout_shortest",
			edit: replace("recipe.toml", `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = \"10s\""),
		},
		{
			name: "health_timeout_longest",
			edit: replace("recipe.toml", `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = \"1h\""),
		},
		{
			name: "health_socket",
			edit: replace("recipe.toml", testHealth, "socket = \"{{config_dir}}/rpc.socket\"\ntimeout = \"10s\"\n"),
		},
		{
			// A file in a syntax of the app's own, written as it is.
			name: "file_of_text",
			edit: func(files map[string]string) {
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], `mode     = "seed"`, "format = \"text\"\nmode = \"seed\"", 1)
				files["templates/config.toml"] = "network.scgi.open_local = (cat,(session.path),/rpc.socket)\n"
			},
		},
		{
			name: "path_with_an_input",
			edit: replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/{{inputs.api_key}}/logs"`),
		},
		{
			name: "bin_in_a_directory",
			edit: replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, `bins = ["bin/autobrr", "tools/autobrrctl"]`),
		},
		{
			name: "no_homepage",
			edit: replace("recipe.toml", `homepage    = "https://autobrr.com"`, ``),
		},
		{
			// There is no one rule for how such versions sort, so the order
			// check leaves them alone.
			name: "version_that_is_more_than_numbers",
			edit: replace("versions.lock", `version = "1.91.0"`, `version = "1.93.0-rc1"`),
		},
		{
			name: "tgz",
			edit: replace("versions.lock", `autobrr_1.92.0_linux_arm64.tar.gz`, `autobrr_1.92.0_linux_arm64.tgz`),
		},
		{
			name: "tar_gz_with_a_query",
			edit: replace("versions.lock", `autobrr_1.92.0_linux_arm64.tar.gz`, `autobrr_1.92.0_linux_arm64.tar.gz?raw=1`),
		},
		{
			name: "format_tar_gz_named",
			edit: replace("recipe.toml", `bins = ["autobrr", "autobrrctl"]`, "format = \"tar.gz\"\nbins = [\"autobrr\", \"autobrrctl\"]"),
		},
		{
			name: "version_with_more_numbers",
			edit: replace("versions.lock", `version = "1.91.0"`, `version = "1.91.0.1"`),
		},
		{
			// Each holds a plain value only.
			name: "plain_values_outside_quotes",
			edit: replace("templates/config.toml", "port = {{inputs.port}}", "port = {{inputs.port}}\nversion = {{version}}\ninstance = {{instance}}"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newTestFS()
			before := files["recipe.toml"] + files["versions.lock"] + files["templates/config.toml"]
			tt.edit(files)
			require.NotEqual(t, before, files["recipe.toml"]+files["versions.lock"]+files["templates/config.toml"], "the test recipe changed and this case no longer edits it")

			_, err := Parse(toFS(files))
			assert.NoError(t, err)
		})
	}
}

// A recipe with two faults has to report the same one on every run, or a
// recipe author chases a message that keeps changing.
func TestParse_Errors_SameOnEveryRun(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.NewReplacer(
		`[inputs.host]`, `[inputs.Zeta]`,
		`[inputs.api_key]`, `[inputs.Alpha]`,
	).Replace(testRecipe)

	for range 50 {
		_, err := Parse(toFS(files))
		require.ErrorContains(t, err, "invalid input name 'Alpha'")
	}

	files = newTestFS()
	files["versions.lock"] = strings.Replace(testLock, `arch   = "amd64"`, "arch     = \"amd64\"\nvariants = { zeta = \"1\", alpha = \"1\" }", 1)

	for range 50 {
		_, err := Parse(toFS(files))
		require.ErrorContains(t, err, "names variant 'alpha'")
	}
}

// A password in a URL must not end up in an error, which ends up in a log.
func TestParse_LockURLKeepsThePassword(t *testing.T) {
	files := newTestFS()
	files["versions.lock"] = strings.Replace(testLock, `https://example.com/`, `https://bot:hunter2@example.com/`, 1)

	_, err := Parse(toFS(files))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "hunter2")
}

// The error for an unknown key has to show a recipe author where it is.
func TestParse_UnknownKeyShowsTheLine(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(testRecipe, `homepage    =`, `homepge =`, 1)

	_, err := Parse(toFS(files))
	assert.ErrorContains(t, err, `homepge = "https://autobrr.com"`)
}

func TestLock_Newest(t *testing.T) {
	r, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)

	// 1.92.0 has both arches and 1.91.0 only amd64.
	got, ok := r.Lock.Newest(SourcePrebuilt, "amd64", nil)
	assert.True(t, ok)
	assert.Equal(t, "1.92.0", got.Version)

	r.Lock.Versions[0].Prebuilt = r.Lock.Versions[0].Prebuilt[1:]

	got, ok = r.Lock.Newest(SourcePrebuilt, "amd64", nil)
	assert.True(t, ok)
	assert.Equal(t, "1.91.0", got.Version, "the newest version has no amd64 build")

	_, ok = r.Lock.Newest(SourcePrebuilt, "amd64", map[string]string{"libtorrent": "2.1"})
	assert.False(t, ok, "no artifact has variants")
}

func TestLock_Find(t *testing.T) {
	r, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)

	got, ok := r.Lock.Find("1.91.0")
	assert.True(t, ok)
	assert.Equal(t, "1.91.0", got.Version)

	_, ok = r.Lock.Find("1.90.0")
	assert.False(t, ok)
}

// brrito init asks for an input marked ask, with its description as the help.
func TestParse_Ask(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(testRecipe, `default     = "127.0.0.1"`, "default     = \"127.0.0.1\"\nask         = true", 1)

	got, err := Parse(toFS(files))
	require.NoError(t, err)

	assert.True(t, got.Inputs["host"].Ask)
	assert.False(t, got.Inputs["port"].Ask)

	for _, description := range []string{``, `description = "  "`, `description = "Address\nof the web UI"`} {
		files["recipe.toml"] = strings.NewReplacer(
			`description = "Address the web UI listens on"`, description,
			`default     = "127.0.0.1"`, "default     = \"127.0.0.1\"\nask         = true",
		).Replace(testRecipe)

		_, err := Parse(toFS(files))
		assert.ErrorContains(t, err, "input host: ask needs a description of one line", description)
	}
}

func TestInput_DefaultString(t *testing.T) {
	tests := []struct {
		name   string
		input  Input
		want   string
		wantOK bool
	}{
		{name: "string", input: Input{Default: "127.0.0.1"}, want: "127.0.0.1", wantOK: true},
		{name: "empty_string", input: Input{Default: ""}, wantOK: true},
		{name: "number", input: Input{Default: int64(7474)}, want: "7474", wantOK: true},
		{name: "none", input: Input{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := tt.input.DefaultString()
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantOK, ok)
		})
	}
}

func TestPerm_Or(t *testing.T) {
	tests := []struct {
		name string
		text string
		want fs.FileMode
	}{
		{name: "not_set", want: 0o755},
		{name: "set", text: "0700", want: 0o700},
		{name: "highest", text: "0777", want: 0o777},
		// No access at all is a permission, and not the lack of one.
		{name: "set_to_nothing", text: "0000", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var perm Perm
			if tt.text != "" {
				require.NoError(t, perm.UnmarshalText([]byte(tt.text)))
			}

			assert.Equal(t, tt.want, perm.Or(0o755))
		})
	}
}

func TestParse_HealthTimeout(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], `port = "{{inputs.port}}"`, "port = \"{{inputs.port}}\"\ntimeout = \"1m30s\"", 1)

	got, err := Parse(toFS(files))
	require.NoError(t, err)

	assert.Equal(t, 90*time.Second, got.Health.Timeout.Or(time.Minute))
}

func TestDuration_Or(t *testing.T) {
	tests := []struct {
		name string
		text string
		want time.Duration
	}{
		{name: "not_set", want: time.Minute},
		{name: "set", text: "5m", want: 5 * time.Minute},
		{name: "shorter_than_the_fallback", text: "10s", want: 10 * time.Second},
		// Zero is a duration, and not the lack of one. The parser refuses it
		// as a health timeout.
		{name: "set_to_zero", text: "0s", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var d Duration
			if tt.text != "" {
				require.NoError(t, d.UnmarshalText([]byte(tt.text)))
			}

			assert.Equal(t, tt.want, d.Or(time.Minute))
		})
	}
}

// withSecret is the test recipe with a secret, which its config holds.
func withSecret() map[string]string {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[source]\n", `[secrets.password]
description = "Password of the web UI"

[secrets.session]
form = "qbittorrent-pbkdf2"

[source]
`, 1)
	files["templates/config.toml"] += "password = \"{{secrets.password}}\"\n"

	return files
}

func TestParse_Secrets(t *testing.T) {
	got, err := Parse(toFS(withSecret()))
	require.NoError(t, err)

	// A secret whose recipe names no form gets the value itself.
	assert.Equal(t, map[string]Secret{
		"password": {Description: "Password of the web UI", Form: secret.FormPlain},
		"session":  {Form: secret.FormQBittorrentPBKDF2},
	}, got.Secrets)

	// A secret whose recipe names no length gets the default.
	assert.Len(t, got.Secrets["password"].Generate(), secret.DefaultLength)

	assert.Equal(t, []string{
		"instance", "owner", "home", "config_dir", "bin", "files", "version",
		"inputs.api_key", "inputs.host", "inputs.port",
		"secrets.password", "secrets.session",
	}, got.Variables())
}

func TestParse_Secrets_Length(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		want   int
	}{
		{name: "plain", secret: "length = 64", want: 64},
		{name: "default", secret: "length = 26", want: secret.DefaultLength},
		{name: "most", secret: "length = 128", want: secret.MaxLength},
		{name: "bcrypt_at_its_most", secret: "form = \"bcrypt\"\nlength = 72", want: secret.MaxBcryptLength},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := withSecret()
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[secrets.password]\n", "[secrets.password]\n"+tt.secret+"\n", 1)

			got, err := Parse(toFS(files))
			require.NoError(t, err)

			require.NotNil(t, got.Secrets["password"].Length)
			assert.Equal(t, tt.want, *got.Secrets["password"].Length)
			assert.Regexp(t, `^[A-Z2-7]+$`, got.Secrets["password"].Generate())
			assert.Len(t, got.Secrets["password"].Generate(), tt.want)
		})
	}
}

func TestParse_Secrets_Errors(t *testing.T) {
	replace := func(file, from, to string) func(t *testing.T, files map[string]string) {
		return func(t *testing.T, files map[string]string) {
			t.Helper()

			require.Contains(t, files[file], from, "the test recipe changed and this case no longer breaks it")

			files[file] = strings.Replace(files[file], from, to, 1)
		}
	}

	tests := []struct {
		name    string
		edit    func(t *testing.T, files map[string]string)
		wantErr string
	}{
		{
			name:    "invalid_name",
			edit:    replace("recipe.toml", "[secrets.password]", "[secrets.Password]"),
			wantErr: "invalid secret name 'Password': must be lowercase letters, digits and underscores",
		},
		{
			name:    "description_of_two_lines",
			edit:    replace("recipe.toml", `description = "Password of the web UI"`, `description = "Password\nof the web UI"`),
			wantErr: "secret password: description must be one line",
		},
		{
			name:    "unknown_form",
			edit:    replace("recipe.toml", `form = "qbittorrent-pbkdf2"`, `form = "md5"`),
			wantErr: "secret session: unknown form 'md5': must be plain, qbittorrent-pbkdf2, bcrypt or deluge-sha1",
		},
		{
			// An unset length gets the default, and zero is no length.
			name:    "length_zero",
			edit:    replace("recipe.toml", "[secrets.password]\n", "[secrets.password]\nlength = 0\n"),
			wantErr: "secret password: length 0 must be from 26 to 128",
		},
		{
			name:    "length_below_the_default",
			edit:    replace("recipe.toml", "[secrets.password]\n", "[secrets.password]\nlength = 25\n"),
			wantErr: "secret password: length 25 must be from 26 to 128",
		},
		{
			name:    "length_negative",
			edit:    replace("recipe.toml", "[secrets.password]\n", "[secrets.password]\nlength = -1\n"),
			wantErr: "secret password: length -1 must be from 26 to 128",
		},
		{
			name:    "length_past_the_most",
			edit:    replace("recipe.toml", "[secrets.password]\n", "[secrets.password]\nlength = 129\n"),
			wantErr: "secret password: length 129 must be from 26 to 128",
		},
		{
			name:    "length_past_bcrypt",
			edit:    replace("recipe.toml", "[secrets.password]\n", "[secrets.password]\nform = \"bcrypt\"\nlength = 73\n"),
			wantErr: "secret password: length 73 is more than the 72 characters a bcrypt hash takes",
		},
		{
			name:    "length_past_bcrypt_and_the_most",
			edit:    replace("recipe.toml", "[secrets.password]\n", "[secrets.password]\nform = \"bcrypt\"\nlength = 200\n"),
			wantErr: "secret password: length 200 is more than the 72 characters a bcrypt hash takes",
		},
		{
			name:    "length_in_quotes",
			edit:    replace("recipe.toml", "[secrets.password]\n", "[secrets.password]\nlength = \"64\"\n"),
			wantErr: "could not parse recipe.toml",
		},
		{
			name:    "length_a_float",
			edit:    replace("recipe.toml", "[secrets.password]\n", "[secrets.password]\nlength = 64.0\n"),
			wantErr: "could not parse recipe.toml",
		},
		{
			name:    "unknown_secret",
			edit:    replace("templates/config.toml", "{{secrets.password}}", "{{secrets.api_key}}"),
			wantErr: "template templates/config.toml: unknown variable 'secrets.api_key'",
		},
		{
			// The unit file is for every user to read, and the command
			// line shows in ps.
			name:    "in_exec",
			edit:    replace("recipe.toml", `exec = "{{bin}}/autobrr --config={{config_dir}}"`, `exec = "{{bin}}/autobrr --password={{secrets.password}}"`),
			wantErr: "service exec: variable 'secrets.password' is a secret, which only the template of a file can hold",
		},
		{
			name:    "in_env",
			edit:    replace("recipe.toml", `AUTOBRR__HOST = "{{inputs.host}}"`, `AUTOBRR__PASSWORD = "{{secrets.password}}"`),
			wantErr: "service env AUTOBRR__PASSWORD: variable 'secrets.password' is a secret",
		},
		{
			name:    "in_path",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}/{{secrets.password}}"`),
			wantErr: "dir '{{config_dir}}/{{secrets.password}}': variable 'secrets.password' is a secret",
		},
		{
			name:    "in_health_port",
			edit:    replace("recipe.toml", `port = "{{inputs.port}}"`, `port = "{{secrets.password}}"`),
			wantErr: "health port: variable 'secrets.password' is a secret",
		},
		{
			// A file gets 0644 when its recipe names no perm.
			name:    "file_without_a_perm",
			edit:    replace("recipe.toml", "mode     = \"seed\"\nperm     = \"0600\"", `mode     = "seed"`),
			wantErr: "file '{{config_dir}}/config.toml' holds a secret, so it needs a perm that keeps all but its owner out, such as \"0600\"",
		},
		{
			// The owner's group can be one that other users are in.
			name:    "file_readable_by_the_group",
			edit:    replace("recipe.toml", `perm     = "0600"`, `perm     = "0640"`),
			wantErr: "file '{{config_dir}}/config.toml' holds a secret, so it needs a perm that keeps all but its owner out",
		},
		{
			name:    "file_writable_by_others",
			edit:    replace("recipe.toml", `perm     = "0600"`, `perm     = "0602"`),
			wantErr: "file '{{config_dir}}/config.toml' holds a secret",
		},
		{
			// A secret can hold any text, as a string input can.
			name:    "outside_quotes",
			edit:    replace("templates/config.toml", `"{{secrets.password}}"`, `{{secrets.password}}`),
			wantErr: "template templates/config.toml: line 3: {{secrets.password}} can hold any text, so it has to stand between double quotes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := withSecret()
			tt.edit(t, files)

			got, err := Parse(toFS(files))
			assert.Nil(t, got)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

const testHookScript = `#!/bin/bash
set -euo pipefail
echo "$USERNAME"
`

func withHook() map[string]string {
	files := withSecret()
	files["recipe.toml"] += `
[hooks.post_install]
script = "hooks/set-login.sh"
packages = ["curl", "jq"]

[hooks.post_install.env]
PORT     = "{{inputs.port}}"
USERNAME = "{{owner}}"
PASSWORD = "{{secrets.password}}"
`
	files["hooks/set-login.sh"] = testHookScript

	return files
}

func TestParse_Hooks(t *testing.T) {
	got, err := Parse(toFS(withHook()))
	require.NoError(t, err)

	// A hook's env can hold a secret, which no other text outside a
	// template can.
	assert.Equal(t, map[string]*Hook{
		HookPostInstall: {
			Script: "hooks/set-login.sh",
			Env: map[string]string{
				"PORT":     "{{inputs.port}}",
				"USERNAME": "{{owner}}",
				"PASSWORD": "{{secrets.password}}",
			},
			Packages: []string{"curl", "jq"},
		},
	}, got.Hooks.Each())
	assert.Equal(t, []string{"curl", "jq"}, got.Hooks.Packages())
	assert.Equal(t, map[string]string{"hooks/set-login.sh": testHookScript}, got.Scripts)
}

func TestParse_Hooks_None(t *testing.T) {
	got, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)

	assert.Empty(t, got.Hooks.Each())
	assert.Empty(t, got.Scripts)
}

func TestParse_Hooks_Errors(t *testing.T) {
	replace := func(file, from, to string) func(t *testing.T, files map[string]string) {
		return func(t *testing.T, files map[string]string) {
			t.Helper()

			require.Contains(t, files[file], from, "the test recipe changed and this case no longer breaks it")

			files[file] = strings.Replace(files[file], from, to, 1)
		}
	}

	tests := []struct {
		name    string
		edit    func(t *testing.T, files map[string]string)
		wantErr string
	}{
		{
			name:    "no_script",
			edit:    replace("recipe.toml", `script = "hooks/set-login.sh"`+"\n", ""),
			wantErr: "invalid recipe autobrr: hook post_install has no script",
		},
		{
			name:    "script_missing",
			edit:    replace("recipe.toml", `script = "hooks/set-login.sh"`, `script = "hooks/missing.sh"`),
			wantErr: "invalid recipe autobrr: could not read script of hook post_install",
		},
		{
			// fs.FS keeps a script inside the recipe, as it does a template.
			name:    "script_outside_the_recipe",
			edit:    replace("recipe.toml", `script = "hooks/set-login.sh"`, `script = "../hooks/set-login.sh"`),
			wantErr: "invalid recipe autobrr: could not read script of hook post_install",
		},
		{
			name: "script_outside_hooks",
			edit: func(t *testing.T, files map[string]string) {
				t.Helper()

				files["templates/set-login.sh"] = files["hooks/set-login.sh"]
				replace("recipe.toml", `script = "hooks/set-login.sh"`, `script = "templates/set-login.sh"`)(t, files)
			},
			wantErr: "hook post_install: script templates/set-login.sh must be in hooks/",
		},
		{
			name:    "script_not_bash",
			edit:    replace("hooks/set-login.sh", "#!/bin/bash\n", "#!/bin/sh\n"),
			wantErr: "hook post_install: script hooks/set-login.sh must start with #!/bin/bash, since brrito runs it with bash",
		},
		{
			name: "no_health",
			edit: func(t *testing.T, files map[string]string) {
				t.Helper()

				replace("recipe.toml", "[health]\nhttp = \"/api/healthz/liveness\"\nport = \"{{inputs.port}}\"\n", "")(t, files)
			},
			wantErr: "hook post_install needs a health check, to run once the app answers",
		},
		{
			name:    "package_no_name_of_one",
			edit:    replace("recipe.toml", `packages = ["curl", "jq"]`, `packages = ["curl", "--yes"]`),
			wantErr: "hook post_install packages: invalid package name '--yes'",
		},
		{
			name:    "package_twice",
			edit:    replace("recipe.toml", `packages = ["curl", "jq"]`, `packages = ["curl", "curl"]`),
			wantErr: "hook post_install packages: package 'curl' is listed twice",
		},
		{
			name:    "package_of_the_program_too",
			edit:    replace("recipe.toml", "[hooks.post_install]", "[apt]\npackages = [\"ca-certificates\", \"jq\"]\n\n[hooks.post_install]"),
			wantErr: "hook post_install packages: package 'jq' is listed under apt too",
		},
		{
			name:    "package_of_the_program_on_one_release_too",
			edit:    replace("recipe.toml", "[hooks.post_install]", "[apt]\npackages = [\"ca-certificates\"]\n\n[apt.release]\ndebian-12 = [\"aa\"]\ndebian-13 = [\"jq\"]\n\"ubuntu-22.04\" = [\"aa\"]\n\"ubuntu-24.04\" = [\"aa\"]\n\"ubuntu-26.04\" = [\"aa\"]\n\n[hooks.post_install]"),
			wantErr: "hook post_install packages: package 'jq' is listed under apt too",
		},
		{
			name:    "invalid_env_name",
			edit:    replace("recipe.toml", "PORT     = ", "PO-RT = "),
			wantErr: "invalid hook post_install env name 'PO-RT': must be letters, digits and underscores",
		},
		{
			name:    "env_path",
			edit:    replace("recipe.toml", "PORT     = ", "PATH = "),
			wantErr: "hook post_install env PATH is one brrito sets",
		},
		{
			name:    "env_home",
			edit:    replace("recipe.toml", "PORT     = ", "HOME = "),
			wantErr: "hook post_install env HOME is one brrito sets",
		},
		{
			// A locale of the recipe's would bring back the octal trace that
			// hides a secret from redaction.
			name:    "env_locale",
			edit:    replace("recipe.toml", "PORT     = ", "LC_ALL = "),
			wantErr: "hook post_install env LC_ALL is one brrito sets",
		},
		{
			name:    "env_of_two_lines",
			edit:    replace("recipe.toml", `USERNAME = "{{owner}}"`, `USERNAME = "{{owner}}\nx"`),
			wantErr: "hook post_install env USERNAME must be one line",
		},
		{
			name:    "env_unknown_variable",
			edit:    replace("recipe.toml", `USERNAME = "{{owner}}"`, `USERNAME = "{{inputs.user}}"`),
			wantErr: "hook post_install env USERNAME: unknown variable 'inputs.user'",
		},
		{
			name:    "unknown_hook",
			edit:    replace("recipe.toml", "[hooks.post_install]\n", "[hooks.pre_install]\n"),
			wantErr: "could not parse recipe.toml: unknown key",
		},
		{
			name:    "unknown_key",
			edit:    replace("recipe.toml", `script = "hooks/set-login.sh"`, `script = "hooks/set-login.sh"`+"\nuser = \"root\""),
			wantErr: "could not parse recipe.toml: unknown key",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := withHook()
			tt.edit(t, files)

			got, err := Parse(toFS(files))
			assert.Nil(t, got)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
