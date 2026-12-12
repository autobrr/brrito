package cli

import (
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A script tells input it has to fix from a failure on the machine by the
// exit status.
func TestExitCode(t *testing.T) {
	// failHooks makes every hook exit 1. The tests name the hooked app demo,
	// which newTestApp's health answers for.
	failHooks := func(t *testing.T, _ *app, f *host.Fake) {
		t.Helper()

		f.OnRun(func(cmd host.Command) (host.Result, error) {
			if cmd.Name == "/bin/bash" {
				return host.Result{Stderr: "refused\n", ExitCode: 1}, nil
			}

			return host.Result{}, nil
		})
	}

	// homeMoved installs demo, then moves its owner's home to /, as a
	// usermod -d / would.
	homeMoved := func(t *testing.T, a *app, f *host.Fake) {
		t.Helper()

		mustRun(t, a, "install", "demo", "--owner=ze0s")
		f.AddUser(host.User{Name: "ze0s", UID: 1000, GID: 1000, Home: "/"})
	}

	tests := []struct {
		name  string
		setup func(t *testing.T, a *app, f *host.Fake)
		args  []string
		want  int
		// wantErr is part of the error, so that a case fails for its reason.
		wantErr string
	}{
		{name: "done", args: []string{"install", "demo", "--owner=ze0s"}, want: 0},
		{name: "unknown_command", args: []string{"nope"}, want: exitInvalid, wantErr: `unknown command "nope"`},
		{name: "unknown_flag", args: []string{"install", "demo", "--nope"}, want: exitInvalid, wantErr: "unknown flag: --nope"},
		{name: "missing_argument", args: []string{"install"}, want: exitInvalid, wantErr: "accepts 1 arg(s), received 0"},
		{name: "bad_output", args: []string{"list", "--output=yaml"}, want: exitInvalid, wantErr: "unsupported output 'yaml'"},
		{name: "bad_set", args: []string{"install", "demo", "--owner=ze0s", "--set=port"}, want: exitInvalid, wantErr: "invalid --set 'port'"},
		{name: "no_owner", args: []string{"install", "demo"}, want: exitInvalid, wantErr: "no owner"},
		{name: "unknown_owner", args: []string{"install", "demo", "--owner=nobody"}, want: exitInvalid, wantErr: "user not found"},
		{name: "unknown_recipe", args: []string{"install", "nope", "--owner=ze0s"}, want: exitInvalid, wantErr: "recipe not found"},
		{name: "unknown_version", args: []string{"install", "demo", "--owner=ze0s", "--version=9.9.9"}, want: exitInvalid, wantErr: "recipe demo has no version 9.9.9"},
		{name: "unknown_input", args: []string{"install", "demo", "--owner=ze0s", "--set=nope=1"}, want: exitInvalid, wantErr: "recipe demo has no input or variant 'nope'"},
		{name: "bad_sha256", args: []string{"install", "demo", "--owner=ze0s", "--url=https://example.com/demo.tar.gz", "--sha256=zz"}, want: exitInvalid, wantErr: "sha256 must be 64 lowercase hex characters"},
		{name: "version_extra_argument", args: []string{"version", "extra"}, want: exitInvalid, wantErr: `unknown command "extra"`},
		{name: "completion_extra_argument", args: []string{"completion", "bash", "extra"}, want: exitInvalid, wantErr: `unknown command "extra"`},
		{
			name: "missing_secret_file",
			args: []string{"install", "keeper", "--owner=ze0s", "--secret-file=password=/nonexistent/brrito-secret"},
			want: exitInvalid, wantErr: "no such file or directory",
		},
		{
			name: "secret_file_is_a_directory",
			args: []string{"install", "keeper", "--owner=ze0s", "--secret-file=password=/"},
			want: exitInvalid, wantErr: "secret file / is a directory",
		},
		{name: "unknown_instance", args: []string{"remove", "nope"}, want: exitInvalid, wantErr: "instance not found"},
		{
			name: "name_taken",
			setup: func(t *testing.T, a *app, f *host.Fake) {
				t.Helper()

				f.AddUser(host.User{Name: "bob", UID: 1001, GID: 1001, Home: "/home/bob"})
				mustRun(t, a, "install", "demo", "--owner=ze0s")
			},
			args:    []string{"install", "demo", "--owner=bob"},
			want:    exitInvalid,
			wantErr: "instance name 'demo' is taken by ze0s/demo",
		},
		{
			name: "broken_file",
			setup: func(t *testing.T, _ *app, f *host.Fake) {
				t.Helper()

				writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\n")
			},
			args:    []string{"apply"},
			want:    exitInvalid,
			wantErr: "invalid instance 1: no owner",
		},
		{name: "missing_config", args: []string{"apply", "--config=/root/nope.toml"}, want: exitInvalid, wantErr: "no such file or directory"},
		{
			name: "apply_refuses_one",
			setup: func(t *testing.T, _ *app, f *host.Fake) {
				t.Helper()

				writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n\n[[instance]]\nrecipe = \"nope\"\nowner = \"ze0s\"\n")
			},
			args:    []string{"apply"},
			want:    exitInvalid,
			wantErr: "recipe not found",
		},
		{
			name: "apply_refuses_one_with_removes_held",
			setup: func(t *testing.T, a *app, f *host.Fake) {
				t.Helper()

				mustRun(t, a, "install", "demo", "--owner=ze0s")
				writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"nope\"\nowner = \"ze0s\"\n")
			},
			args:    []string{"apply"},
			want:    exitInvalid,
			wantErr: "removed none of ze0s/demo",
		},
		{
			name: "locked",
			setup: func(t *testing.T, _ *app, f *host.Fake) {
				t.Helper()

				require.NoError(t, f.MkdirAll(stateDir, 0o755))

				_, err := f.Lock(desiredLock)
				require.NoError(t, err)
			},
			args:    []string{"install", "demo", "--owner=ze0s"},
			want:    exitFailed,
			wantErr: "locked",
		},
		{
			// The request of a repair or a status is state's, so what the
			// machine changed under it is no input the user gave.
			name:    "repair_home_moved",
			setup:   homeMoved,
			args:    []string{"repair", "demo"},
			want:    exitFailed,
			wantErr: "owner ze0s has the home directory '/'",
		},
		{name: "status_home_moved", setup: homeMoved, args: []string{"status", "demo"}, want: exitFailed, wantErr: "owner ze0s has the home directory '/'"},
		{name: "failed_hook", setup: failHooks, args: []string{"install", "hooked", "--owner=ze0s", "--name=demo"}, want: exitFailed, wantErr: "hook post_install exited 1"},
		{
			name: "apply_fails_one_and_refuses_one",
			setup: func(t *testing.T, a *app, f *host.Fake) {
				t.Helper()

				failHooks(t, a, f)
				writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"hooked\"\nowner = \"ze0s\"\nname = \"demo\"\n\n[[instance]]\nrecipe = \"nope\"\nowner = \"ze0s\"\n")
			},
			args:    []string{"apply"},
			want:    exitFailed,
			wantErr: "hook post_install exited 1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, f := newTestApp(t)

			if tt.setup != nil {
				tt.setup(t, a, f)
			}

			_, err := run(t, a, tt.args...)
			assert.Equal(t, tt.want, exitCode(err), "%v", err)

			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

// The shell commands of completion write to the output the caller set, as
// every other command does.
func TestCompletion(t *testing.T) {
	a, _ := newTestApp(t)

	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		out := mustRun(t, a, "completion", shell)
		assert.Contains(t, out, "completion", shell)
	}

	assert.True(t, strings.HasPrefix(mustRun(t, a, "completion", "bash"), "# bash completion V2 for brrito"))
}
