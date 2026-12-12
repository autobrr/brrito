package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeSecret writes a file for --secret-file and returns its path.
func writeSecret(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func TestInstall_Secrets(t *testing.T) {
	a, _ := newTestApp(t)

	// The install names the command, and never a value.
	out := mustRun(t, a, "install", "keeper", "--owner=ze0s")
	assert.True(t, strings.HasSuffix(out, "ze0s/keeper 2.0.0 is installed\nbrrito secret keeper prints its password and token\n"), out)

	got := lines(mustRun(t, a, "secret", "keeper"))
	require.Len(t, got, 2)
	assert.Regexp(t, `^password = [A-Z2-7]{26}$`, got[0])
	assert.Regexp(t, `^token = [A-Z2-7]{26}$`, got[1])

	token := strings.TrimPrefix(got[1], "token = ")
	assert.NotContains(t, out, token)

	// One secret alone is its value, for a script to read.
	assert.Equal(t, token+"\n", mustRun(t, a, "secret", "keeper", "token"))
	assert.Equal(t, token+"\n", mustRun(t, a, "secret", "ze0s/keeper", "token"))

	assert.JSONEq(t, `{"owner": "ze0s", "name": "keeper", "secrets": {"token": "`+token+`"}}`,
		mustRun(t, a, "secret", "keeper", "token", "--output=json"))
	assert.Contains(t, mustRun(t, a, "secret", "keeper", "-o", "json"), `"token":"`+token+`"`)

	// A rerun says the same.
	assert.Equal(t, "ze0s/keeper 2.0.0 is up to date\nbrrito secret keeper prints its password and token\n",
		mustRun(t, a, "install", "keeper", "--owner=ze0s"))

	_, err := run(t, a, "secret", "keeper", "api_key")
	require.EqualError(t, err, "instance ze0s/keeper keeps no secret 'api_key': it keeps password, token")
}

func TestSecret_None(t *testing.T) {
	a, _ := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s")

	assert.Equal(t, "ze0s/demo keeps no secrets\n", mustRun(t, a, "secret", "demo"))
	assert.JSONEq(t, `{"owner": "ze0s", "name": "demo", "secrets": {}}`, mustRun(t, a, "secret", "demo", "--output=json"))

	_, err := run(t, a, "secret", "demo", "password")
	require.EqualError(t, err, "instance ze0s/demo keeps no secret 'password', and none at all")

	_, err = run(t, a, "secret", "nope")
	require.ErrorContains(t, err, "could not find instance: nope")

	_, err = run(t, a, "secret")
	require.EqualError(t, err, "accepts between 1 and 2 arg(s), received 0")
}

func TestInstall_SecretFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{name: "line", content: "hunter2\n", want: "hunter2"},
		{name: "no_line_break", content: "hunter2", want: "hunter2"},
		{name: "windows_line_break", content: "hunter2\r\n", want: "hunter2"},
		{name: "spaces_are_part_of_it", content: " hunter 2 \n", want: " hunter 2 "},
		{name: "equals_sign", content: "a=b\n", want: "a=b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := newTestApp(t)

			mustRun(t, a, "install", "keeper", "--owner=ze0s", "--secret-file", "token="+writeSecret(t, tt.content))

			assert.Equal(t, tt.want+"\n", mustRun(t, a, "secret", "keeper", "token"))
		})
	}
}

func TestInstall_SecretFile_Errors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")

	tests := []struct {
		name    string
		flags   []string
		wantErr string
	}{
		{
			name:    "no_path",
			flags:   []string{"--secret-file", "token"},
			wantErr: "invalid --secret-file 'token': must be name=path",
		},
		{
			name:    "empty_path",
			flags:   []string{"--secret-file", "token="},
			wantErr: "invalid --secret-file 'token=': must be name=path",
		},
		{
			name:    "no_name",
			flags:   []string{"--secret-file", "=/root/token"},
			wantErr: "invalid --secret-file '=/root/token': must be name=path",
		},
		{
			name:    "twice",
			flags:   []string{"--secret-file", "token=" + writeSecret(t, "a"), "--secret-file", "token=" + writeSecret(t, "b")},
			wantErr: "'token' is given twice",
		},
		{
			name:    "missing_file",
			flags:   []string{"--secret-file", "token=" + missing},
			wantErr: "could not read secret 'token': could not open secret file: open " + missing + ": no such file or directory",
		},
		{
			name:    "too_large",
			flags:   []string{"--secret-file", "token=" + writeSecret(t, strings.Repeat("x", maxSecretSize+1))},
			wantErr: "could not read secret 'token': secret file ",
		},
		{
			name:    "unknown_secret",
			flags:   []string{"--secret-file", "api_key=" + writeSecret(t, "a")},
			wantErr: "recipe keeper has no secret 'api_key'",
		},
		{
			// The error says where, and not what the file holds.
			name:    "two_lines",
			flags:   []string{"--secret-file", "token=" + writeSecret(t, "hunter2\nhunter3\n")},
			wantErr: "invalid value for secret 'token': value has a control character, such as a line break or a tab, at byte 7",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := newTestApp(t)

			_, err := run(t, a, append([]string{"install", "keeper", "--owner=ze0s"}, tt.flags...)...)
			require.ErrorContains(t, err, tt.wantErr)
			assert.NotContains(t, err.Error(), "hunter")
		})
	}

	// A secret file of the most a secret may hold is read whole.
	a, _ := newTestApp(t)
	mustRun(t, a, "install", "keeper", "--owner=ze0s", "--secret-file", "token="+writeSecret(t, strings.Repeat("x", maxSecretSize)))
	assert.Equal(t, strings.Repeat("x", maxSecretSize)+"\n", mustRun(t, a, "secret", "keeper", "token"))
}

func TestInstall_SecretEnv(t *testing.T) {
	a, _ := newTestApp(t)
	a.environ = []string{
		"HOME=/root",
		"BRRITO_SECRET_TOKEN=from-env",
		"BRRITO_SECRET_PASSWORD=from-env-too",
		// Only capitals name a secret, so these set nothing.
		"BRRITO_SECRET_password=lower",
		"BRRITO_SECRET_=nameless",
		// For another app's secret, which this one does not have.
		"BRRITO_SECRET_API_KEY=x",
	}

	mustRun(t, a, "install", "keeper", "--owner=ze0s", "--secret-file", "password="+writeSecret(t, "from-file\n"))

	assert.Equal(t, "password = from-file\ntoken = from-env\n", mustRun(t, a, "secret", "keeper"))
}

func TestSecretEnv(t *testing.T) {
	assert.Equal(t, map[string]string{
		"token":    "a=b",
		"api_key":  "",
		"password": "c",
	}, secretEnv([]string{
		"BRRITO_SECRET_TOKEN=a=b",
		"BRRITO_SECRET_API_KEY=",
		"BRRITO_SECRET_PASSWORD=c",
		"BRRITO_SECRET_Token=d",
		"BRRITO_SECRET_=e",
		"BRRITO_SECRETS_X=f",
		"brrito_secret_x=g",
		"PATH=/usr/bin",
	}))
}
