package recipe

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestVariables(t *testing.T) {
	type args struct {
		text string
	}
	tests := []struct {
		name    string
		args    args
		want    []string
		wantErr string
	}{
		{
			name: "none",
			args: args{text: "logLevel = \"INFO\"\n"},
		},
		{
			name: "engine_and_input",
			args: args{text: "{{bin}}/autobrr --config={{config_dir}} --port={{inputs.port}}"},
			want: []string{"bin", "config_dir", "inputs.port"},
		},
		{
			name: "each_name_once",
			args: args{text: "{{config_dir}}/a {{config_dir}}/b"},
			want: []string{"config_dir"},
		},
		{
			name: "spaces_inside_braces",
			args: args{text: "{{ config_dir }}/config.toml"},
			want: []string{"config_dir"},
		},
		{
			name: "single_braces_are_text",
			args: args{text: `{"host": {"port": 1}}`},
		},
		{
			name: "braces_around_an_expression",
			args: args{text: `{"port": {{{inputs.port}}}, "dir": {{{config_dir}}{`},
			want: []string{"inputs.port", "config_dir"},
		},
		{
			name: "closing_braces_alone_are_text",
			args: args{text: "a }} b"},
		},
		{
			name:    "condition",
			args:    args{text: "{{ if inputs.tls }}https{{ end }}"},
			wantErr: "unsupported template expression '{{ if inputs.tls }}'",
		},
		{
			name:    "go_template_field",
			args:    args{text: "{{ .ConfigDir }}"},
			wantErr: "unsupported template expression",
		},
		{
			name:    "uppercase",
			args:    args{text: "{{ConfigDir}}"},
			wantErr: "unsupported template expression",
		},
		{
			name:    "three_levels",
			args:    args{text: "{{inputs.port.number}}"},
			wantErr: "unsupported template expression",
		},
		{
			name:    "empty",
			args:    args{text: "{{}}"},
			wantErr: "unsupported template expression",
		},
		{
			name:    "unclosed",
			args:    args{text: "{{config_dir}/config.toml"},
			wantErr: "unclosed template expression",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Variables(tt.args.text)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, got)

				return
			}

			assert.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRender(t *testing.T) {
	values := map[string]string{
		"bin":         "/var/lib/brrito/instances/ze0s/autobrr/current/bin",
		"config_dir":  "/home/ze0s/.config/autobrr",
		"inputs.port": "7474",
		"inputs.host": "",
	}

	type args struct {
		text string
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr string
	}{
		{
			name: "no_variables",
			args: args{text: "logLevel = \"INFO\"\n"},
			want: "logLevel = \"INFO\"\n",
		},
		{
			name: "several",
			args: args{text: "{{bin}}/autobrr --config={{ config_dir }}"},
			want: "/var/lib/brrito/instances/ze0s/autobrr/current/bin/autobrr --config=/home/ze0s/.config/autobrr",
		},
		{
			name: "repeated",
			args: args{text: "{{inputs.port}}:{{inputs.port}}"},
			want: "7474:7474",
		},
		{
			name: "empty_value_is_a_value",
			args: args{text: "host = \"{{inputs.host}}\""},
			want: "host = \"\"",
		},
		{
			name: "value_is_not_rendered_again",
			args: args{text: "{{inputs.port}}"},
			want: "7474",
		},
		{
			name: "braces_around_an_expression",
			args: args{text: "{{{inputs.port}}}"},
			want: "{7474}",
		},
		{
			name:    "unknown_variable",
			args:    args{text: "{{data_dir}}/downloads"},
			wantErr: "unknown template variable 'data_dir'",
		},
		{
			name:    "unsupported_expression",
			args:    args{text: "{{ range inputs }}"},
			wantErr: "unsupported template expression",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Render(tt.args.text, values)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				assert.Empty(t, got)

				return
			}

			assert.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A value that looks like a template must come out as it went in.
func TestRender_ValueWithBraces(t *testing.T) {
	got, err := Render("{{inputs.name}}", map[string]string{"inputs.name": "{{owner}}"})
	assert.NoError(t, err)
	assert.Equal(t, "{{owner}}", got)
}
