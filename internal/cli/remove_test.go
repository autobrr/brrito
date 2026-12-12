package cli

import (
	"testing"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemove(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
		// wantConfig is whether the app's config is still there after.
		wantConfig bool
	}{
		{
			name: "keeps_config",
			args: []string{"remove", "demo"},
			want: `delete unit brrito-demo.service
delete file /home/ze0s/.config/demo/managed.conf
keep file /home/ze0s/.config/demo/config.toml
keep dir /home/ze0s/.config/demo
delete artifact /var/lib/brrito/instances/ze0s/demo/current
keep package ca-certificates
ze0s/demo is removed
`,
			wantConfig: true,
		},
		{
			name: "purge",
			args: []string{"remove", "demo", "--purge"},
			want: `delete unit brrito-demo.service
delete file /home/ze0s/.config/demo/managed.conf
delete file /home/ze0s/.config/demo/config.toml
delete dir /home/ze0s/.config/demo
delete artifact /var/lib/brrito/instances/ze0s/demo/current
keep package ca-certificates
ze0s/demo is removed
`,
		},
		{
			name: "json",
			args: []string{"remove", "demo", "--purge", "--output=json"},
			want: `{"type":"step","owner":"ze0s","name":"demo","action":"delete","kind":"unit","id":"brrito-demo.service"}
{"type":"step_done","owner":"ze0s","name":"demo","action":"delete","kind":"unit","id":"brrito-demo.service"}
{"type":"step","owner":"ze0s","name":"demo","action":"delete","kind":"file","id":"/home/ze0s/.config/demo/managed.conf"}
{"type":"step_done","owner":"ze0s","name":"demo","action":"delete","kind":"file","id":"/home/ze0s/.config/demo/managed.conf"}
{"type":"step","owner":"ze0s","name":"demo","action":"delete","kind":"file","id":"/home/ze0s/.config/demo/config.toml"}
{"type":"step_done","owner":"ze0s","name":"demo","action":"delete","kind":"file","id":"/home/ze0s/.config/demo/config.toml"}
{"type":"step","owner":"ze0s","name":"demo","action":"delete","kind":"dir","id":"/home/ze0s/.config/demo"}
{"type":"step_done","owner":"ze0s","name":"demo","action":"delete","kind":"dir","id":"/home/ze0s/.config/demo"}
{"type":"step","owner":"ze0s","name":"demo","action":"delete","kind":"artifact","id":"/var/lib/brrito/instances/ze0s/demo/current"}
{"type":"step_done","owner":"ze0s","name":"demo","action":"delete","kind":"artifact","id":"/var/lib/brrito/instances/ze0s/demo/current"}
{"type":"step","owner":"ze0s","name":"demo","action":"keep","kind":"package","id":"ca-certificates"}
{"type":"step_done","owner":"ze0s","name":"demo","action":"keep","kind":"package","id":"ca-certificates"}
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, f := newTestApp(t)

			mustRun(t, a, "install", "demo", "--owner=ze0s")

			assert.Equal(t, tt.want, mustRun(t, a, tt.args...))

			assert.Equal(t, host.UnitInactive, f.Unit(testUnit).Active)
			assert.Equal(t, "NAME  OWNER  RECIPE  VERSION  STATE\n", mustRun(t, a, "list"))

			_, err := f.Stat(testConfig + "/config.toml")
			if tt.wantConfig {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
