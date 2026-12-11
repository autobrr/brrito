package cli

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCommandVersion(t *testing.T) {
	type args struct {
		args []string
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		{
			name: "text",
			args: args{args: []string{"version"}},
			want: "Version: dev\nCommit: \nBuild date: \n",
		},
		{
			name: "output_text",
			args: args{args: []string{"version", "--output=text"}},
			want: "Version: dev\nCommit: \nBuild date: \n",
		},
		{
			name: "output_json",
			args: args{args: []string{"version", "--output=json"}},
			want: `{"version":"dev","commit":"","date":""}` + "\n",
		},
		{
			name: "output_json_short",
			args: args{args: []string{"version", "-o", "json"}},
			want: `{"version":"dev","commit":"","date":""}` + "\n",
		},
		{
			name:    "output_unsupported",
			args:    args{args: []string{"version", "--output=yaml"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			command := newRootCommand(newApp())
			command.SetOut(&out)
			command.SetErr(io.Discard)
			command.SetArgs(tt.args.args)

			err := execute(t.Context(), command)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Empty(t, out.String())

				return
			}

			assert.NoError(t, err)
			assert.Equal(t, tt.want, out.String())
		})
	}
}
