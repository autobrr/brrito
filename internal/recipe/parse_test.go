package recipe

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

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

[health]
http = "/api/healthz/liveness"
port = "{{inputs.port}}"
`

const testLock = `schema = 1

[[version]]
version = "1.92.0"

[version.prebuilt.amd64]
url    = "https://example.com/autobrr_1.92.0_linux_x86_64.tar.gz"
sha256 = "ca210f9516cd4232766b4f5526505faad123dc2e52510cbf83a884039b6a9420"

[version.prebuilt.arm64]
url    = "https://example.com/autobrr_1.92.0_linux_arm64.tar.gz"
sha256 = "fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481"

[[version]]
version = "1.91.0"

[version.prebuilt.amd64]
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

	assert.Equal(t, Source{Default: "prebuilt", Prebuilt: &Prebuilt{Bins: []string{"autobrr", "autobrrctl"}}}, got.Source)
	assert.Equal(t, []Dir{{Path: "{{config_dir}}", Perm: 0o700}, {Path: "{{config_dir}}/logs"}}, got.Dirs)
	assert.Equal(t, []File{{Path: "{{config_dir}}/config.toml", Template: "templates/config.toml", Mode: FileModeSeed, Perm: 0o600}}, got.Files)
	assert.Equal(t, &Service{Exec: "{{bin}}/autobrr --config={{config_dir}}"}, got.Service)
	assert.Equal(t, &Health{HTTP: "/api/healthz/liveness", Port: "{{inputs.port}}"}, got.Health)
	assert.Equal(t, map[string]string{"templates/config.toml": testTemplate}, got.Templates)

	require.Len(t, got.Lock.Versions, 2)
	assert.Equal(t, "1.92.0", got.Lock.Latest().Version)
	assert.Equal(t, Artifact{
		URL:    "https://example.com/autobrr_1.92.0_linux_arm64.tar.gz",
		SHA256: "fed99e4d4c6d6f9c8f20efa25c6249c666fa7a9567e06366f15e2f3d47d3a481",
	}, got.Lock.Latest().Prebuilt["arm64"])

	assert.Equal(t, []string{
		"instance", "owner", "home", "config_dir", "bin", "version",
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
			wantErr: "schema is 2, and this bale reads 1",
		},
		{
			name:    "no_schema",
			edit:    replace("recipe.toml", `schema      = 1`, ``),
			wantErr: "schema is 0, and this bale reads 1",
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
			name:    "invalid_input_name",
			edit:    replace("recipe.toml", `[inputs.api_key]`, `[inputs.API-key]`),
			wantErr: "invalid input name 'API-key'",
		},
		{
			name:    "unknown_input_type",
			edit:    replace("recipe.toml", "[inputs.api_key]\ntype = \"string\"", "[inputs.api_key]\ntype = \"password\""),
			wantErr: "input api_key: unknown type 'password': must be string or port",
		},
		{
			name:    "port_default_out_of_range",
			edit:    replace("recipe.toml", `default     = 7474`, `default = 70000`),
			wantErr: "input port: default '70000' is not a port between 1 and 65535",
		},
		{
			name:    "port_default_not_a_number",
			edit:    replace("recipe.toml", `default     = 7474`, `default = "auto"`),
			wantErr: "input port: default 'auto' is not a port",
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
			name:    "dir_declared_twice",
			edit:    replace("recipe.toml", `path = "{{config_dir}}/logs"`, `path = "{{config_dir}}"`),
			wantErr: "dir '{{config_dir}}' is declared twice",
		},
		{
			name:    "invalid_perm",
			edit:    replace("recipe.toml", `perm = "0700"`, `perm = "700"`),
			wantErr: "invalid permission '700': must be four octal digits such as 0640",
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
			name:    "health_without_service",
			edit:    replace("recipe.toml", "[service]\nexec = \"{{bin}}/autobrr --config={{config_dir}}\"", ``),
			wantErr: "health needs a service to check",
		},
		{
			name:    "health_http_is_a_url",
			edit:    replace("recipe.toml", `http = "/api/healthz/liveness"`, `http = "http://localhost/health"`),
			wantErr: "health http 'http://localhost/health' must be a path that starts with /",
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
			name:    "lock_unknown_key",
			edit:    replace("versions.lock", `version = "1.91.0"`, "version = \"1.91.0\"\nchannel = \"stable\""),
			wantErr: "could not parse versions.lock: unknown key",
		},
		{
			name:    "lock_wrong_schema",
			edit:    replace("versions.lock", `schema = 1`, `schema = 3`),
			wantErr: "versions.lock: schema is 3, and this bale reads 1",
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
			name:    "lock_unknown_arch",
			edit:    replace("versions.lock", `[version.prebuilt.arm64]`, `[version.prebuilt.riscv64]`),
			wantErr: "version 1.92.0: unknown architecture 'riscv64'",
		},
		{
			name:    "lock_http_url",
			edit:    replace("versions.lock", `https://example.com/autobrr_1.92.0_linux_arm64.tar.gz`, `http://example.com/autobrr.tar.gz`),
			wantErr: "version 1.92.0: arm64 url 'http://example.com/autobrr.tar.gz' is not an https url",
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

// The error for an unknown key has to show a recipe author where it is.
func TestParse_UnknownKeyShowsTheLine(t *testing.T) {
	files := newTestFS()
	files["recipe.toml"] = strings.Replace(testRecipe, `homepage    =`, `homepge =`, 1)

	_, err := Parse(toFS(files))
	assert.ErrorContains(t, err, `homepge = "https://autobrr.com"`)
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
	assert.Equal(t, fs.FileMode(0o755), Perm(0).Or(0o755))
	assert.Equal(t, fs.FileMode(0o700), Perm(0o700).Or(0o755))
}
