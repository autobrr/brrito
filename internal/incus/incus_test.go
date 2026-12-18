package incus

import (
	"context"
	"io/fs"
	"testing"
	"testing/synctest"
	"time"

	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeIncus stands in for the incus CLI. It records every call and answers
// with results in order, repeating the last one.
type fakeIncus struct {
	calls   [][]string
	results []Result
	err     error
}

func (f *fakeIncus) run(_ context.Context, args ...string) (Result, error) {
	f.calls = append(f.calls, args)

	if f.err != nil {
		return Result{}, f.err
	}

	if len(f.results) == 0 {
		return Result{}, nil
	}

	res := f.results[min(len(f.calls), len(f.results))-1]

	return res, nil
}

func newTestInstance(fake *fakeIncus) *Instance {
	return &Instance{
		Name:   "box",
		client: &Client{run: fake.run},
	}
}

func TestClient_Launch(t *testing.T) {
	type args struct {
		opts LaunchOptions
	}
	tests := []struct {
		name      string
		args      args
		results   []Result
		wantCalls [][]string
		wantErr   bool
	}{
		{
			name:      "container",
			args:      args{opts: LaunchOptions{Image: "images:debian/13", Name: "box"}},
			wantCalls: [][]string{{"launch", "images:debian/13", "box"}},
		},
		{
			name:      "vm",
			args:      args{opts: LaunchOptions{Image: "images:debian/13", Name: "box", VM: true}},
			wantCalls: [][]string{{"launch", "images:debian/13", "box", "--vm"}},
		},
		{
			name:      "nesting",
			args:      args{opts: LaunchOptions{Image: "images:debian/13", Name: "box", Nesting: true}},
			wantCalls: [][]string{{"launch", "images:debian/13", "box", "--config", "security.nesting=true"}},
		},
		{
			// The option is a container's. A VM has a kernel of its own.
			name:      "nesting_vm",
			args:      args{opts: LaunchOptions{Image: "images:debian/13", Name: "box", VM: true, Nesting: true}},
			wantCalls: [][]string{{"launch", "images:debian/13", "box", "--vm"}},
		},
		{
			name:      "sized_vm",
			args:      args{opts: LaunchOptions{Image: "images:debian/13", Name: "box", VM: true, CPUs: 4, Memory: "12GiB"}},
			wantCalls: [][]string{{"launch", "images:debian/13", "box", "--vm", "--config", "limits.cpu=4", "--config", "limits.memory=12GiB"}},
		},
		{
			// A container has its host's CPUs and memory.
			name:      "sized_container",
			args:      args{opts: LaunchOptions{Image: "images:debian/13", Name: "box", Nesting: true, CPUs: 4, Memory: "12GiB"}},
			wantCalls: [][]string{{"launch", "images:debian/13", "box", "--config", "security.nesting=true"}},
		},
		{
			name:      "launch_fails",
			args:      args{opts: LaunchOptions{Image: "images:nope", Name: "box"}},
			results:   []Result{{ExitCode: 1, Stderr: "Error: Image not found\n"}},
			wantCalls: [][]string{{"launch", "images:nope", "box"}},
			wantErr:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeIncus{results: tt.results}
			c := &Client{run: fake.run}

			got, err := c.Launch(t.Context(), tt.args.opts)
			assert.Equal(t, tt.wantCalls, fake.calls)

			if tt.wantErr {
				assert.ErrorContains(t, err, "Image not found")
				assert.Nil(t, got)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.args.opts.Name, got.Name)
		})
	}
}

func TestInstance_Exec(t *testing.T) {
	type args struct {
		command []string
	}
	tests := []struct {
		name      string
		args      args
		results   []Result
		runErr    error
		want      Result
		wantCalls [][]string
		wantErr   bool
	}{
		{
			name:      "ok",
			args:      args{command: []string{"brrito", "version"}},
			results:   []Result{{Stdout: "Version: dev\n"}},
			want:      Result{Stdout: "Version: dev\n"},
			wantCalls: [][]string{{"exec", "box", "--", "brrito", "version"}},
		},
		{
			name:      "non_zero_exit_keeps_result",
			args:      args{command: []string{"brrito", "version", "--output=yaml"}},
			results:   []Result{{ExitCode: 1, Stderr: "Error: unsupported output\n"}},
			want:      Result{ExitCode: 1, Stderr: "Error: unsupported output\n"},
			wantCalls: [][]string{{"exec", "box", "--", "brrito", "version", "--output=yaml"}},
			wantErr:   true,
		},
		{
			name:      "incus_does_not_run",
			args:      args{command: []string{"true"}},
			runErr:    errors.New("executable file not found"),
			wantCalls: [][]string{{"exec", "box", "--", "true"}},
			wantErr:   true,
		},
		{
			name:    "no_command",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeIncus{results: tt.results, err: tt.runErr}
			i := newTestInstance(fake)

			got, err := i.Exec(t.Context(), tt.args.command...)
			assert.Equal(t, tt.wantErr, err != nil)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantCalls, fake.calls)
		})
	}
}

func TestInstance_PushFile(t *testing.T) {
	type args struct {
		src  string
		dst  string
		mode fs.FileMode
	}
	tests := []struct {
		name      string
		args      args
		results   []Result
		wantCalls [][]string
		wantErr   bool
	}{
		{
			name: "executable",
			args: args{src: "bin/brrito", dst: "/usr/local/bin/brrito", mode: 0o755},
			wantCalls: [][]string{
				{"file", "push", "--create-dirs", "--uid=0", "--gid=0", "--mode=0755", "bin/brrito", "box/usr/local/bin/brrito"},
			},
		},
		{
			name: "config",
			args: args{src: "brrito.toml", dst: "/etc/brrito/brrito.toml", mode: 0o600},
			wantCalls: [][]string{
				{"file", "push", "--create-dirs", "--uid=0", "--gid=0", "--mode=0600", "brrito.toml", "box/etc/brrito/brrito.toml"},
			},
		},
		{
			name:    "relative_destination",
			args:    args{src: "bin/brrito", dst: "usr/local/bin/brrito", mode: 0o755},
			wantErr: true,
		},
		{
			name:    "push_fails",
			args:    args{src: "bin/brrito", dst: "/usr/local/bin/brrito", mode: 0o755},
			results: []Result{{ExitCode: 1, Stderr: "Error: Instance is not running\n"}},
			wantCalls: [][]string{
				{"file", "push", "--create-dirs", "--uid=0", "--gid=0", "--mode=0755", "bin/brrito", "box/usr/local/bin/brrito"},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeIncus{results: tt.results}
			i := newTestInstance(fake)

			err := i.PushFile(t.Context(), tt.args.src, tt.args.dst, tt.args.mode)
			assert.Equal(t, tt.wantErr, err != nil)
			assert.Equal(t, tt.wantCalls, fake.calls)
		})
	}
}

func TestInstance_Delete(t *testing.T) {
	tests := []struct {
		name    string
		results []Result
		wantErr bool
	}{
		{
			name: "ok",
		},
		{
			name:    "delete_fails",
			results: []Result{{ExitCode: 1, Stderr: "Error: Instance not found\n"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeIncus{results: tt.results}
			i := newTestInstance(fake)

			err := i.Delete(t.Context())
			assert.Equal(t, tt.wantErr, err != nil)
			assert.Equal(t, [][]string{{"delete", "--force", "box"}}, fake.calls)
		})
	}
}

func TestInstance_WaitReady(t *testing.T) {
	tests := []struct {
		name      string
		results   []Result
		runErr    error
		wantCalls int
		wantErr   string
	}{
		{
			name:      "running",
			results:   []Result{{Stdout: "running\n"}},
			wantCalls: 1,
		},
		{
			name:      "degraded_counts_as_booted",
			results:   []Result{{ExitCode: 1, Stdout: "degraded\n"}},
			wantCalls: 1,
		},
		{
			name: "retries_until_booted",
			results: []Result{
				{ExitCode: 1, Stderr: "Error: VM agent isn't currently running\n"},
				{ExitCode: 1, Stdout: "offline\n"},
				{Stdout: "running\n"},
			},
			wantCalls: 3,
		},
		{
			name:    "never_boots",
			results: []Result{{ExitCode: 1, Stdout: "maintenance\n"}},
			// One probe at 0s, then one per second until the deadline just short of 5s.
			wantCalls: 5,
			wantErr:   "last state: 'maintenance'",
		},
		{
			name:      "incus_does_not_run",
			runErr:    errors.New("executable file not found"),
			wantCalls: 1,
			wantErr:   "executable file not found",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The bubble's fake clock makes the poll interval and the deadline instant.
			synctest.Test(t, func(t *testing.T) {
				fake := &fakeIncus{results: tt.results, err: tt.runErr}
				i := newTestInstance(fake)

				ctx, cancel := context.WithTimeout(t.Context(), 5*pollInterval-time.Millisecond)
				defer cancel()

				err := i.WaitReady(ctx)
				assert.Len(t, fake.calls, tt.wantCalls)

				for _, call := range fake.calls {
					assert.Equal(t, []string{"exec", "box", "--", "systemctl", "is-system-running", "--wait"}, call)
				}

				if tt.wantErr != "" {
					assert.ErrorContains(t, err, tt.wantErr)

					return
				}

				assert.NoError(t, err)
			})
		})
	}
}
