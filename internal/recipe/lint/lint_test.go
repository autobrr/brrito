package lint

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRecipe = `schema      = 1
name        = "app"
description = "An app for tests"
homepage    = "https://example.com"

[inputs.port]
type    = "port"
default = 8080

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["app"]

[source.image]
image  = "{{registry}}/example/app"
config = "/config"
owner  = "user"

[service]
exec = "{{bin}}/app --port={{inputs.port}}"

[health]
http = "/health"
port = "{{inputs.port}}"

[hooks.post_install]
script = "hooks/setup.sh"
`

const testScript = `#!/bin/bash
# Sets the app up.

set -euo pipefail

echo one
  # an indented comment
echo two
`

// testLock is in its canonical form, with two versions of each kind and
// both architectures of each.
const testLock = `schema = 1

[[version]]
version = "1.1.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://{{host}}/ok/app-1.1.0-amd64.tar.gz"
sha256 = "1111111111111111111111111111111111111111111111111111111111111111"

[[version.prebuilt]]
arch   = "arm64"
url    = "https://{{host}}/nohead/app-1.1.0-arm64.tar.gz"
sha256 = "2222222222222222222222222222222222222222222222222222222222222222"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "{{registry}}/example/app:1.1.0"
digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://{{host}}/gone/app-1.0.0-amd64.tar.gz"
sha256 = "3333333333333333333333333333333333333333333333333333333333333333"

[[version.prebuilt]]
arch   = "arm64"
url    = "https://{{host}}/gone/app-1.0.0-arm64.tar.gz"
sha256 = "4444444444444444444444444444444444444444444444444444444444444444"

[[version.image]]
arch   = ["amd64", "arm64"]
image  = "{{registry}}/example/app:1.0.0"
digest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
`

const testUpstream = `schema = 1

[[track]]
from  = "github-release"
repo  = "example/app"
match = '^v(\d+\.\d+\.\d+)$'

[prebuilt]
amd64    = "https://{{host}}/ok/app-{{version}}-amd64.tar.gz"
arm64    = "https://{{host}}/ok/app-{{version}}-arm64.tar.gz"
checksum = ["download"]
verify   = "none"

[image]
tag    = "{{version}}"
verify = "none"
`

// newFiles returns the test recipe, with its URLs on host and its images
// on registry.
func newFiles(server string) map[string]string {
	fill := strings.NewReplacer("{{host}}", server, "{{registry}}", server)

	return map[string]string{
		"recipe.toml":    fill.Replace(testRecipe),
		"versions.lock":  fill.Replace(testLock),
		"upstream.toml":  fill.Replace(testUpstream),
		"hooks/setup.sh": testScript,
	}
}

func toFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, data := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(data), Mode: 0o644}
	}

	return fsys
}

func lintFiles(t *testing.T, l *Linter, files map[string]string) Report {
	t.Helper()

	report, err := l.Lint(context.Background(), Target{Name: "app", FS: toFS(files)})
	require.NoError(t, err)

	return report
}

func codes(report Report) []string {
	out := make([]string, 0, len(report.Findings))
	for _, f := range report.Findings {
		out = append(out, string(f.Severity)+" "+f.Code)
	}

	return out
}

func TestLint_Clean(t *testing.T) {
	report := lintFiles(t, NewLinter(host.NewFake()), newFiles("example.com"))

	assert.Equal(t, "app", report.Recipe)
	assert.Empty(t, report.Findings)
	// Blank lines and comments, the shebang among them, are not counted.
	assert.Equal(t, []Hook{{Name: "post_install", Script: "hooks/setup.sh", Lines: 3}}, report.Hooks)
}

func TestLint_Parse(t *testing.T) {
	t.Run("unknown_key", func(t *testing.T) {
		files := newFiles("example.com")
		files["recipe.toml"] = strings.Replace(files["recipe.toml"], "[health]\n", "[health]\npath = \"/typo\"\n", 1)

		report := lintFiles(t, NewLinter(host.NewFake()), files)
		require.Len(t, report.Findings, 1)

		f := report.Findings[0]
		assert.Equal(t, SeverityError, f.Severity)
		assert.Equal(t, CodeParse, f.Code)
		assert.Equal(t, "recipe.toml", f.File)
		before, _, _ := strings.Cut(testRecipe, "[health]")
		assert.Equal(t, strings.Count(before, "\n")+2, f.Line)
		assert.Contains(t, f.Message, "could not parse recipe.toml: unknown key")
		assert.Empty(t, report.Hooks, "a recipe that does not parse is checked no further")
	})

	t.Run("lock", func(t *testing.T) {
		files := newFiles("example.com")
		files["versions.lock"] = strings.Replace(files["versions.lock"], `arch   = "arm64"`, `arch   = "riscv64"`, 1)

		report := lintFiles(t, NewLinter(host.NewFake()), files)
		require.Len(t, report.Findings, 1)
		assert.Equal(t, "versions.lock", report.Findings[0].File)
		assert.Zero(t, report.Findings[0].Line)
		assert.Contains(t, report.Findings[0].Message, "unknown architecture 'riscv64'")
	})

	// The catalog refuses a recipe whose name is not its directory's.
	t.Run("name", func(t *testing.T) {
		report, err := NewLinter(host.NewFake()).Lint(context.Background(), Target{Name: "other", FS: toFS(newFiles("example.com"))})
		require.NoError(t, err)
		require.Len(t, report.Findings, 1)
		assert.Equal(t, "error parse", codes(report)[0])
		assert.Equal(t, "its name is 'app', which must match the directory, other", report.Findings[0].Message)
	})
}

func TestLint_Warnings(t *testing.T) {
	codeScript := "#!/bin/bash\n" + strings.Repeat("echo line\n", 51)

	tests := []struct {
		name     string
		edit     func(files map[string]string)
		want     []string
		wantFile string
		wantLine int
		wantMsg  string
	}{
		{
			name: "description_too_long",
			edit: func(files map[string]string) {
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], "An app for tests", strings.Repeat("ä", 73), 1)
			},
			want:     []string{"warning description"},
			wantFile: "recipe.toml",
			wantMsg:  "description has 73 characters, past 72",
		},
		{
			name: "description_of_72",
			edit: func(files map[string]string) {
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], "An app for tests", strings.Repeat("a", 72), 1)
			},
		},
		{
			name: "description_full_stop",
			edit: func(files map[string]string) {
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], "An app for tests", "An app for tests.", 1)
			},
			want:    []string{"warning description"},
			wantMsg: "description ends in a full stop",
		},
		{
			name: "homepage_http",
			edit: func(files map[string]string) {
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], "https://example.com", "http://example.com", 1)
			},
			want:    []string{"warning description"},
			wantMsg: "homepage 'http://example.com' is not https",
		},
		{
			name: "homepage_missing",
			edit: func(files map[string]string) {
				files["recipe.toml"] = strings.Replace(files["recipe.toml"], "homepage    = \"https://example.com\"\n", "", 1)
			},
			want:    []string{"warning description"},
			wantMsg: "no homepage",
		},
		{
			name: "health",
			edit: func(files map[string]string) {
				// A hook runs once the app answers, so it goes too.
				recipe, _, _ := strings.Cut(files["recipe.toml"], "[health]\n")
				files["recipe.toml"] = recipe
			},
			want:     []string{"warning health"},
			wantFile: "recipe.toml",
		},
		{
			name: "hook_size",
			edit: func(files map[string]string) {
				files["hooks/setup.sh"] = codeScript
			},
			want:     []string{"warning hook-size"},
			wantFile: "hooks/setup.sh",
			wantMsg:  "hook post_install has 51 lines, past 50",
		},
		{
			name: "hook_size_comments_not_counted",
			edit: func(files map[string]string) {
				files["hooks/setup.sh"] = "#!/bin/bash\n" + strings.Repeat("# why\n\n", 60) + strings.Repeat("echo line\n", 50)
			},
		},
		{
			name: "lock_form_comment",
			edit: func(files map[string]string) {
				files["versions.lock"] = strings.Replace(files["versions.lock"], "schema = 1\n\n", "schema = 1\n\n# A comment.\n\n", 1)
			},
			want:     []string{"warning lock-form"},
			wantFile: "versions.lock",
			wantLine: 3,
		},
		{
			name: "lock_form_order",
			edit: func(files map[string]string) {
				arm := "[[version.prebuilt]]\narch   = \"arm64\"\nurl    = \"https://example.com/nohead/app-1.1.0-arm64.tar.gz\"\nsha256 = \"2222222222222222222222222222222222222222222222222222222222222222\"\n\n"
				lock := strings.Replace(files["versions.lock"], arm, "", 1)
				files["versions.lock"] = strings.Replace(lock, "[[version.prebuilt]]\narch   = \"amd64\"", strings.TrimSuffix(arm, "\n")+"\n\n[[version.prebuilt]]\narch   = \"amd64\"", 1)
			},
			want:     []string{"warning lock-form"},
			wantLine: 7,
		},
		{
			name: "lock_pins",
			edit: func(files map[string]string) {
				files["versions.lock"], _, _ = strings.Cut(files["versions.lock"], "\n[[version]]\nversion = \"1.0.0\"")
			},
			want:     []string{"warning lock-pins", "warning lock-pins"},
			wantFile: "versions.lock",
			wantMsg:  "image has one version, 1.1.0, so an upgrade has nothing to move from",
		},
		{
			name: "lock_arch",
			edit: func(files map[string]string) {
				files["versions.lock"] = strings.Replace(files["versions.lock"], "[[version.prebuilt]]\narch   = \"arm64\"\nurl    = \"https://example.com/gone/app-1.0.0-arm64.tar.gz\"\nsha256 = \"4444444444444444444444444444444444444444444444444444444444444444\"\n\n", "", 1)
				files["versions.lock"] = strings.Replace(files["versions.lock"], "arch   = [\"amd64\", \"arm64\"]\nimage  = \"example.com/example/app:1.0.0\"", "arch   = [\"arm64\"]\nimage  = \"example.com/example/app:1.0.0\"", 1)
			},
			want:    []string{"warning lock-arch", "warning lock-arch"},
			wantMsg: "version 1.0.0 has a image for arm64 and none for amd64",
		},
		{
			name: "upstream_missing",
			edit: func(files map[string]string) {
				delete(files, "upstream.toml")
			},
			want:    []string{"warning upstream"},
			wantMsg: "no upstream.toml, so the bot cannot bump the lock",
		},
		{
			name: "upstream_unknown_key",
			edit: func(files map[string]string) {
				files["upstream.toml"] = strings.Replace(files["upstream.toml"], "[image]\n", "[image]\ndigest = \"sha256:aa\"\n", 1)
			},
			want:     []string{"warning upstream"},
			wantFile: "upstream.toml",
			wantLine: strings.Count(strings.Split(testUpstream, "[image]")[0], "\n") + 2,
		},
		{
			// The file parses, and is held to the recipe: the recipe
			// has an image, so a new version's tag has to be named.
			name: "upstream_no_image",
			edit: func(files map[string]string) {
				files["upstream.toml"], _, _ = strings.Cut(files["upstream.toml"], "[image]")
			},
			want:     []string{"warning upstream"},
			wantFile: "upstream.toml",
			wantMsg:  "invalid upstream.toml: track 1: no [image], and the recipe has an image: say how a new version's image is tagged",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := newFiles("example.com")
			tt.edit(files)

			report := lintFiles(t, NewLinter(host.NewFake()), files)
			if len(tt.want) == 0 {
				assert.Empty(t, report.Findings)

				return
			}

			require.Equal(t, tt.want, codes(report))

			last := report.Findings[len(report.Findings)-1]
			if tt.wantFile != "" {
				assert.Equal(t, tt.wantFile, last.File)
			}

			assert.Equal(t, tt.wantLine, report.Findings[0].Line)

			if tt.wantMsg != "" {
				assert.Equal(t, tt.wantMsg, last.Message)
			}
		})
	}
}

// A recipe the binary has packaged gets no lock checks: it has no lock.
func TestLint_Packaged(t *testing.T) {
	report := lintFiles(t, NewLinter(host.NewFake()), map[string]string{
		"recipe.toml": "schema      = 1\nname        = \"app\"\ndescription = \"Web server\"\nhomepage    = \"https://example.com\"\n\n[source]\ndefault = \"package\"\n\n[source.package]\nname = \"app\"\n",
	})
	assert.Empty(t, report.Findings)

	// It has no version to follow, so an upstream.toml is a mistake.
	report = lintFiles(t, NewLinter(host.NewFake()), map[string]string{
		"recipe.toml":   "schema      = 1\nname        = \"app\"\ndescription = \"Web server\"\nhomepage    = \"https://example.com\"\n\n[source]\ndefault = \"package\"\n\n[source.package]\nname = \"app\"\n",
		"upstream.toml": testUpstream,
	})
	assert.Equal(t, []string{"warning upstream"}, codes(report))
	assert.Equal(t, "upstream.toml", report.Findings[0].File)
}

func TestFinding_Fails(t *testing.T) {
	warning := Finding{Severity: SeverityWarning, Code: CodeDocs}
	pins := Finding{Severity: SeverityWarning, Code: CodeLockPins}
	failure := Finding{Severity: SeverityError, Code: CodeParse}
	fixed := Finding{Severity: SeverityWarning, Code: CodeLockForm, Fixed: true}

	assert.False(t, warning.Fails(false))
	assert.True(t, warning.Fails(true))
	assert.False(t, pins.Fails(true), "every new recipe has one version")
	assert.True(t, failure.Fails(false))
	assert.False(t, fixed.Fails(true))
}

// The docs check is for a recipe in a checkout: recipes/<name> beside a
// docs directory.
func TestLint_Docs(t *testing.T) {
	tests := []struct {
		name  string
		dir   string
		files []string
		dirs  []string
		want  []string
	}{
		{
			name: "missing",
			dir:  "/src/brrito/recipes/app",
			dirs: []string{"/src/brrito/docs"},
			want: []string{"warning docs"},
		},
		{
			name:  "there",
			dir:   "/src/brrito/recipes/app",
			dirs:  []string{"/src/brrito/docs"},
			files: []string{"/src/brrito/docs/app.md"},
		},
		{
			name: "no_docs_directory",
			dir:  "/src/brrito/recipes/app",
		},
		{
			name: "not_in_recipes",
			dir:  "/home/ze0s/app",
			dirs: []string{"/home/docs"},
		},
		{
			name: "of_the_binary",
			dirs: []string{"/src/brrito/docs"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := host.NewFake()
			for _, dir := range tt.dirs {
				require.NoError(t, f.MkdirAll(dir, 0o755))
			}

			for _, file := range tt.files {
				require.NoError(t, f.WriteFile(file, []byte("# app\n"), 0o644))
			}

			report, err := NewLinter(f).Lint(context.Background(), Target{Name: "app", FS: toFS(newFiles("example.com")), Dir: tt.dir})
			require.NoError(t, err)

			if len(tt.want) == 0 {
				assert.Empty(t, report.Findings)

				return
			}

			assert.Equal(t, tt.want, codes(report))
			assert.Equal(t, "no docs/app.md", report.Findings[0].Message)
		})
	}
}

func TestLint_Fix(t *testing.T) {
	files := newFiles("example.com")
	canonical := files["versions.lock"]
	files["versions.lock"] = strings.Replace(canonical, "schema = 1\n\n", "schema = 1\n\n# A comment.\n\n", 1)

	const dir = "/src/brrito/recipes/app"

	t.Run("on_disk", func(t *testing.T) {
		f := host.NewFake()
		require.NoError(t, f.MkdirAll(dir, 0o755))
		require.NoError(t, f.WriteFile(dir+"/versions.lock", []byte(files["versions.lock"]), 0o640))

		l := NewLinter(f)
		l.SetFix(true)

		report, err := l.Lint(context.Background(), Target{Name: "app", FS: toFS(files), Dir: dir})
		require.NoError(t, err)
		require.Equal(t, []string{"warning lock-form"}, codes(report))
		assert.True(t, report.Findings[0].Fixed)
		assert.False(t, report.Findings[0].Fails(true))

		data, err := f.ReadFile(dir + "/versions.lock")
		require.NoError(t, err)
		assert.Equal(t, canonical, string(data))

		info, err := f.Stat(dir + "/versions.lock")
		require.NoError(t, err)
		assert.Equal(t, "-rw-r-----", info.Mode.Perm().String(), "the lock keeps its mode")
	})

	// A recipe of the binary has no file to write.
	t.Run("of_the_binary", func(t *testing.T) {
		l := NewLinter(host.NewFake())
		l.SetFix(true)

		report := lintFiles(t, l, files)
		require.Equal(t, []string{"warning lock-form"}, codes(report))
		assert.False(t, report.Findings[0].Fixed)
	})

	// A new file renamed over a link would replace the link and leave the
	// file it points to as it was.
	t.Run("symlink", func(t *testing.T) {
		f := host.NewFake()
		require.NoError(t, f.MkdirAll(dir, 0o755))
		require.NoError(t, f.WriteFile("/src/app.lock", []byte(files["versions.lock"]), 0o644))
		require.NoError(t, f.Symlink("/src/app.lock", dir+"/versions.lock"))

		l := NewLinter(f)
		l.SetFix(true)

		report, err := l.Lint(context.Background(), Target{Name: "app", FS: toFS(files), Dir: dir})
		require.NoError(t, err)
		require.Equal(t, []string{"warning lock-form"}, codes(report))
		assert.False(t, report.Findings[0].Fixed)
		assert.Contains(t, report.Findings[0].Message, "a symlink, which --fix leaves alone")

		info, err := f.Lstat(dir + "/versions.lock")
		require.NoError(t, err)
		assert.True(t, info.IsSymlink())
	})

	t.Run("write_fails", func(t *testing.T) {
		l := NewLinter(host.NewFake())
		l.SetFix(true)

		_, err := l.Lint(context.Background(), Target{Name: "app", FS: toFS(files), Dir: dir})
		assert.ErrorContains(t, err, fmt.Sprintf("could not fix %s/versions.lock", dir))
	})
}
