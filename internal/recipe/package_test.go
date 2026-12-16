package recipe

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPackageRecipe = `schema      = 1
name        = "nginx"
description = "Web server and reverse proxy"
homepage    = "https://nginx.org"

[source]
default = "package"

[source.package]
name = "nginx"

[service]
unit = "nginx.service"

[health]
http = "/"
port = "80"
`

// newPackageFS returns a valid recipe directory of an app from a package. A
// test breaks one thing in it.
func newPackageFS() map[string]string {
	return map[string]string{"recipe.toml": testPackageRecipe}
}

func TestParse_Package(t *testing.T) {
	got, err := Parse(toFS(newPackageFS()))
	require.NoError(t, err)

	assert.True(t, got.Machine())
	assert.Equal(t, Source{Default: SourcePackage, Package: &Package{Name: "nginx"}}, got.Source)
	assert.Equal(t, &Service{Unit: "nginx.service"}, got.Service)
	assert.Equal(t, &Health{HTTP: "/", Port: "80"}, got.Health)

	// The lock is there and lists nothing, so a reader of it finds no build.
	assert.Equal(t, &Lock{Schema: LockSchemaVersion}, got.Lock)

	_, ok := got.Lock.Newest(SourcePrebuilt, "amd64", nil)
	assert.False(t, ok)

	assert.Equal(t, []string{"instance"}, got.Variables())
}

func TestParse_Package_Prebuilt(t *testing.T) {
	got, err := Parse(toFS(newTestFS()))
	require.NoError(t, err)

	assert.False(t, got.Machine())
}

func TestParse_Package_Accepts(t *testing.T) {
	replace := func(from, to string) func(files map[string]string) {
		return func(files map[string]string) {
			files["recipe.toml"] = strings.Replace(files["recipe.toml"], from, to, 1)
		}
	}

	tests := []struct {
		name string
		edit func(files map[string]string)
	}{
		{
			name: "no_service",
			edit: replace("[service]\nunit = \"nginx.service\"\n\n[health]\nhttp = \"/\"\nport = \"80\"\n", ""),
		},
		{
			name: "no_health",
			edit: replace("[health]\nhttp = \"/\"\nport = \"80\"\n", ""),
		},
		{
			name: "lowest_port",
			edit: replace(`port = "80"`, `port = "1"`),
		},
		{
			name: "apt_packages_beside_it",
			edit: replace("[service]", "[apt]\npackages = [\"nginx-extras\"]\n\n[service]"),
		},
		{
			// systemd takes a unit name of up to 255 characters.
			name: "unit_at_the_longest",
			edit: replace(`unit = "nginx.service"`, `unit = "`+strings.Repeat("n", 241)+`.service"`),
		},
		{
			name: "unit_with_marks",
			edit: replace(`unit = "nginx.service"`, `unit = "php8.3-fpm_1.service"`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newPackageFS()
			tt.edit(files)
			require.NotEqual(t, testPackageRecipe, files["recipe.toml"], "the test recipe changed and this case no longer edits it")

			_, err := Parse(toFS(files))
			assert.NoError(t, err)
		})
	}
}

func TestParse_Package_Errors(t *testing.T) {
	replace := func(from, to string) func(t *testing.T, files map[string]string) {
		return func(t *testing.T, files map[string]string) {
			t.Helper()

			require.Contains(t, files["recipe.toml"], from, "the test recipe changed and this case no longer breaks it")

			files["recipe.toml"] = strings.Replace(files["recipe.toml"], from, to, 1)
		}
	}

	tests := []struct {
		name    string
		edit    func(t *testing.T, files map[string]string)
		wantErr string
		// whole holds the error to wantErr and nothing after it.
		whole bool
	}{
		{
			name:    "lock_file",
			edit:    func(_ *testing.T, files map[string]string) { files["versions.lock"] = testLock },
			wantErr: "invalid recipe nginx: versions.lock pins downloads, and source.package takes the version the release ships",
		},
		{
			name:    "default_is_another_kind",
			edit:    replace(`default = "package"`, `default = "prebuilt"`),
			wantErr: "source default 'prebuilt' is not a kind this recipe declares",
		},
		{
			name:    "two_kinds",
			edit:    replace("[service]", "[source.prebuilt]\nbins = [\"nginx\"]\n\n[service]"),
			wantErr: "source declares prebuilt and package, and an app from a package has that one source",
		},
		{
			name:    "no_name",
			edit:    replace(`name = "nginx"`+"\n\n[service]", "\n[service]"),
			wantErr: "source.package has no name",
		},
		{
			name:    "name_apt_reads_as_a_removal",
			edit:    replace(`name = "nginx"`+"\n\n[service]", "name = \"nginx-\"\n\n[service]"),
			wantErr: "source.package: invalid package name 'nginx-'",
		},
		{
			name:    "name_with_a_version",
			edit:    replace(`name = "nginx"`+"\n\n[service]", "name = \"nginx=1.22\"\n\n[service]"),
			wantErr: "source.package: invalid package name 'nginx=1.22'",
		},
		{
			name:    "unknown_key",
			edit:    replace(`name = "nginx"`+"\n\n[service]", "name = \"nginx\"\nversion = \"1.22\"\n\n[service]"),
			wantErr: "unknown key",
		},
		{
			name:    "apt_lists_the_app",
			edit:    replace("[service]", "[apt]\npackages = [\"nginx\"]\n\n[service]"),
			wantErr: "apt lists 'nginx', which source.package installs as the app",
		},
		{
			name: "apt_lists_the_app_for_a_release",
			edit: replace("[service]", `[apt]
packages = ["curl"]

[apt.release]
debian-12      = []
debian-13      = []
"ubuntu-22.04" = ["nginx"]
"ubuntu-24.04" = []
"ubuntu-26.04" = []

[service]`),
			wantErr: "apt lists 'nginx', which source.package installs as the app",
		},
		{
			name:    "inputs",
			edit:    replace("[source]", "[inputs.port]\ntype = \"port\"\n\n[source]"),
			wantErr: "source.package does not go with inputs: the app has no owner, and its package sets it up",
		},
		{
			name:    "variants",
			edit:    replace("[source]", "[variants.flavor]\nvalues = [\"full\"]\ndefault = \"full\"\n\n[source]"),
			wantErr: "source.package does not go with variants",
		},
		{
			name:    "secrets",
			edit:    replace("[source]", "[secrets.password]\n\n[source]"),
			wantErr: "source.package does not go with secrets",
		},
		{
			name:    "dir",
			edit:    replace("[service]", "[[dir]]\npath = \"{{config_dir}}\"\n\n[service]"),
			wantErr: "source.package does not go with a dir",
		},
		{
			name: "file",
			edit: func(_ *testing.T, files map[string]string) {
				files["recipe.toml"] += "\n[[file]]\npath = \"{{config_dir}}/nginx.toml\"\ntemplate = \"templates/config.toml\"\nmode = \"managed\"\n"
				files["templates/config.toml"] = "port = 80\n"
			},
			wantErr: "source.package does not go with a file",
		},
		{
			name: "hook",
			edit: func(_ *testing.T, files map[string]string) {
				files["recipe.toml"] += "\n[hooks.post_install]\nscript = \"hooks/post_install.sh\"\n"
				files["hooks/post_install.sh"] = "#!/bin/bash\n"
			},
			wantErr: "source.package does not go with hooks",
		},
		{
			name:    "exec",
			edit:    replace(`unit = "nginx.service"`, `exec = "/usr/sbin/nginx"`),
			wantErr: "service exec, env, reload, notify and capabilities go into a unit brrito writes, and source.package brings its own: name it with unit",
		},
		{
			name:    "exec_and_unit",
			edit:    replace(`unit = "nginx.service"`, "unit = \"nginx.service\"\nexec = \"/usr/sbin/nginx\""),
			wantErr: "service exec, env, reload, notify and capabilities go into a unit brrito writes",
		},
		{
			name:    "env",
			edit:    replace(`unit = "nginx.service"`, "unit = \"nginx.service\"\n\n[service.env]\nTZ = \"UTC\""),
			wantErr: "service exec, env, reload, notify and capabilities go into a unit brrito writes",
		},
		{
			name:    "no_unit",
			edit:    replace(`unit = "nginx.service"`, ``),
			wantErr: "service has no unit",
		},
		{
			name:    "unit_without_its_suffix",
			edit:    replace(`unit = "nginx.service"`, `unit = "nginx"`),
			wantErr: "invalid service unit 'nginx': must be a .service unit of letters, digits and . _ -, such as nginx.service",
		},
		{
			name:    "unit_of_another_type",
			edit:    replace(`unit = "nginx.service"`, `unit = "nginx.socket"`),
			wantErr: "invalid service unit 'nginx.socket'",
		},
		{
			name:    "unit_that_is_a_path",
			edit:    replace(`unit = "nginx.service"`, `unit = "../nginx.service"`),
			wantErr: "invalid service unit '../nginx.service'",
		},
		{
			name:    "unit_that_is_an_option",
			edit:    replace(`unit = "nginx.service"`, `unit = "--now.service"`),
			wantErr: "invalid service unit '--now.service'",
		},
		{
			name:    "unit_with_a_tail",
			edit:    replace(`unit = "nginx.service"`, `unit = "nginx.service x"`),
			wantErr: "invalid service unit 'nginx.service x'",
		},
		{
			name:    "unit_too_long",
			edit:    replace(`unit = "nginx.service"`, `unit = "`+strings.Repeat("n", 242)+`.service"`),
			wantErr: "invalid service unit 'nnn",
		},
		{
			name:    "unit_that_is_an_instance",
			edit:    replace(`unit = "nginx.service"`, `unit = "postgresql@16-main.service"`),
			wantErr: "invalid service unit 'postgresql@16-main.service'",
		},
		{
			name:    "unit_that_is_a_template",
			edit:    replace(`unit = "nginx.service"`, `unit = "php@.service"`),
			wantErr: "invalid service unit 'php@.service'",
		},
		{
			name:    "unit_with_a_variable",
			edit:    replace(`unit = "nginx.service"`, `unit = "{{instance}}.service"`),
			wantErr: "invalid service unit '{{instance}}.service'",
		},
		{
			name:    "unit_of_brrito",
			edit:    replace(`unit = "nginx.service"`, `unit = "brrito-autobrr.service"`),
			wantErr: "service unit 'brrito-autobrr.service' starts with brrito-, which names the units brrito writes",
		},
		{
			name:    "health_port_zero",
			edit:    replace(`port = "80"`, `port = "0"`),
			wantErr: "invalid recipe nginx: health port '0' must be a port between 1 and 65535",
			whole:   true,
		},
		{
			name:    "health_port_too_high",
			edit:    replace(`port = "80"`, `port = "65536"`),
			wantErr: "invalid recipe nginx: health port '65536' must be a port between 1 and 65535",
			whole:   true,
		},
		{
			name:    "health_without_a_service",
			edit:    replace("[service]\nunit = \"nginx.service\"\n", ""),
			wantErr: "health needs a service to check",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newPackageFS()
			tt.edit(t, files)

			_, err := Parse(toFS(files))
			if tt.whole {
				assert.EqualError(t, err, tt.wantErr)

				return
			}

			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// What a recipe with a download may not take from one with a package.
func TestParse_Package_PrebuiltErrors(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
	}{
		{
			name:    "unit",
			from:    `exec = "{{bin}}/autobrr --config={{config_dir}}"`,
			to:      `unit = "autobrr.service"`,
			wantErr: "service unit names the unit a package ships, and this recipe has no source.package: give exec",
		},
		{
			name:    "unit_and_exec",
			from:    `exec = "{{bin}}/autobrr --config={{config_dir}}"`,
			to:      "exec = \"{{bin}}/autobrr\"\nunit = \"autobrr.service\"",
			wantErr: "service unit names the unit a package ships",
		},
		{
			name:    "low_health_port",
			from:    `port = "{{inputs.port}}"`,
			to:      `port = "80"`,
			wantErr: "health port '80' must be a port between 1024 and 65535",
		},
		{
			name:    "no_kind",
			from:    "[source.prebuilt]\nbins = [\"autobrr\", \"autobrrctl\"]\n",
			to:      "",
			wantErr: "source has no kind: declare [source.prebuilt], [source.image], [source.build] or [source.package]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newTestFS()
			require.Contains(t, files["recipe.toml"], tt.from, "the test recipe changed and this case no longer breaks it")

			files["recipe.toml"] = strings.Replace(files["recipe.toml"], tt.from, tt.to, 1)

			_, err := Parse(toFS(files))
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
